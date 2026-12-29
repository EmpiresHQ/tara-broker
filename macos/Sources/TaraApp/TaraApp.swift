import AppKit
import Combine
import Darwin
import SwiftUI
import TaraControl

@main
struct TaraApp {
    @MainActor
    static func main() {
        let testNotification = CommandLine.arguments.contains("--test-notification")
        guard let instanceLock = SingleInstanceLock() else {
            return
        }
        let application = NSApplication.shared
        application.setActivationPolicy(.accessory)
        let delegate = AppDelegate(testNotification: testNotification, instanceLock: instanceLock)
        application.delegate = delegate
        withExtendedLifetime(instanceLock) {
            withExtendedLifetime(delegate) {
                application.run()
            }
        }
    }
}

@MainActor
final class ModelStore: ObservableObject {
    let model: MenuBarViewModel

    init(model: MenuBarViewModel) {
        self.model = model
    }
}

@MainActor
final class UnlockStore: ObservableObject {
    let form: UnlockFormController
    @Published var password: String = ""
    @Published var phase: UnlockPhase = .idle
    var onDismiss: (@MainActor () -> Void)?

    init(form: UnlockFormController) {
        self.form = form
        self.phase = form.phase
        form.setOnChange { [weak self] phase in
            Task { @MainActor in
                guard let self else {
                    return
                }
                self.phase = phase
                switch phase {
                case .unlocked:
                    self.password = ""
                    self.onDismiss?()
                case .noPassword, .recoveryNeeded:
                    self.password = ""
                default:
                    break
                }
            }
        }
    }

    func submit() {
        let value = password
        password = ""
        form.password = value
        form.submit()
    }

    func dismiss() {
        password = ""
        form.reset()
        onDismiss?()
    }

    func reset() {
        password = ""
        phase = .idle
        form.reset()
    }
}

@MainActor
struct UnlockWindowView: View {
    @ObservedObject var store: UnlockStore

    private var needsDismissOnly: Bool {
        store.phase == .noPassword || store.phase == .recoveryNeeded
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("The broker is locked")
                .font(.headline)
            Text("Enter the owner's password to unlock the broker.")
                .font(.caption)
                .foregroundColor(.secondary)
            SecureField("Password", text: $store.password)
                .textFieldStyle(.roundedBorder)
                .disabled(store.phase == .submitting || needsDismissOnly)
                .onSubmit {
                    if !needsDismissOnly {
                        store.submit()
                    }
                }
            if let message = store.phase.message {
                Text(message)
                    .font(.caption)
                    .foregroundColor(.red)
                    .fixedSize(horizontal: false, vertical: true)
            }
            HStack {
                Spacer()
                Button(needsDismissOnly ? "Close" : "Unlock") {
                    if needsDismissOnly {
                        store.dismiss()
                    } else {
                        store.submit()
                    }
                }
                .disabled(!needsDismissOnly && (store.password.isEmpty || store.phase == .submitting))
            }
        }
        .padding(18)
        .frame(width: 340)
    }
}

final class WorkspaceURLOpener: URLOpener, @unchecked Sendable {
    func open(_ url: URL) {
        if Thread.isMainThread {
            _ = NSWorkspace.shared.open(url)
        } else {
            DispatchQueue.main.async {
                _ = NSWorkspace.shared.open(url)
            }
        }
    }
}

@MainActor
final class AppDelegate: NSObject, NSApplicationDelegate, NSPopoverDelegate, NSWindowDelegate {
    private let testNotification: Bool
    private let model: MenuBarViewModel
    private let store: ModelStore
    private let unlockStore: UnlockStore
    private let popover = NSPopover()
    private var statusItem: NSStatusItem?
    private var unlockWindow: NSWindow?
    private var wakeObserver: NSObjectProtocol?
    private var quitting = false

    init(testNotification: Bool, instanceLock: SingleInstanceLock?) {
        self.testNotification = testNotification
        let model = MenuBarViewModel(
            client: ControlSocketClient(),
            opener: WorkspaceURLOpener(),
            processRunner: SystemProcessRunner(),
            notificationCenter: SystemNotificationCenter(),
            instanceLock: instanceLock
        )
        self.model = model
        self.store = ModelStore(model: model)
        self.unlockStore = UnlockStore(form: model.unlockForm)
        super.init()
        model.setOnOpenUnlock { [weak self] in
            Task { @MainActor in
                self?.showUnlockWindow()
            }
        }
        unlockStore.onDismiss = { [weak self] in
            self?.closeUnlockWindow()
        }
    }

    func applicationDidFinishLaunching(_ notification: Notification) {
        if testNotification {
            runTestNotification()
            return
        }
        StartAtLoginManager().registerOnLaunch(bundleURL: Bundle.main.bundleURL)
        setupStatusItem()
        setupPopover()
        wireModel()
        observeWake()
        Task {
            await model.requestNotificationPermission()
        }
        model.startPolling()
    }

    func applicationWillTerminate(_ notification: Notification) {
        if let observer = wakeObserver {
            NSWorkspace.shared.notificationCenter.removeObserver(observer)
            wakeObserver = nil
        }
        model.stopPolling()
    }

    func applicationShouldTerminate(_ sender: NSApplication) -> NSApplication.TerminateReply {
        quitting = true
        let needsWait = model.beginQuit()
        if popover.isShown {
            popover.performClose(nil)
        }
        guard needsWait else {
            return .terminateNow
        }
        Task { @MainActor in
            await model.finishQuit(timeout: 3)
            sender.reply(toApplicationShouldTerminate: true)
        }
        return .terminateLater
    }

    private func runTestNotification() {
        let center = SystemNotificationCenter()
        Task { @MainActor in
            let outcome = await TestNotification.run(center: center)
            if let reason = outcome.failureReason {
                fputs("tara: \(reason)\n", stderr)
                exit(1)
            }
            try? await Task.sleep(nanoseconds: 1_500_000_000)
            NSApplication.shared.terminate(nil)
        }
    }

    private func setupStatusItem() {
        let item = NSStatusBar.system.statusItem(withLength: NSStatusItem.variableLength)
        item.button?.target = self
        item.button?.action = #selector(togglePopover(_:))
        statusItem = item
        updateStatusIcon()
    }

    private func setupPopover() {
        popover.contentViewController = NSHostingController(rootView: PanelView(store: store))
        popover.behavior = .transient
        popover.delegate = self
    }

    private func wireModel() {
        model.setOnChange { [weak self] in
            Task { @MainActor in
                guard let self else {
                    return
                }
                self.store.objectWillChange.send()
                self.updateStatusIcon()
            }
        }
        model.setOnOpenWindow { [weak self] in
            Task { @MainActor in
                self?.showPopover()
            }
        }
        model.setOnQuitAfterRelaunch {
            Task { @MainActor in
                NSApplication.shared.terminate(nil)
            }
        }
    }

    private func observeWake() {
        wakeObserver = NSWorkspace.shared.notificationCenter.addObserver(
            forName: NSWorkspace.didWakeNotification,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor in
                self?.model.systemDidWake()
            }
        }
    }

    private func updateStatusIcon() {
        let symbol: String
        let description: String
        switch model.iconState {
        case .allFine:
            symbol = "checkmark.circle.fill"
            description = "Tara: all fine"
        case .locked:
            symbol = "lock.fill"
            description = "Tara: broker locked"
        case .loginEnded:
            symbol = "exclamationmark.circle.fill"
            description = "Tara: login ended"
        case .brokerDown:
            symbol = "xmark.circle.fill"
            description = "Tara: broker not running"
        }
        guard let button = statusItem?.button else {
            return
        }
        button.image = NSImage(systemSymbolName: symbol, accessibilityDescription: description)
        button.toolTip = description
    }

    @objc private func togglePopover(_ sender: Any?) {
        if popover.isShown {
            popover.performClose(sender)
            return
        }
        showPopover()
    }

    private func showUnlockWindow() {
        if unlockWindow == nil {
            let panel = NSPanel(
                contentRect: NSRect(x: 0, y: 0, width: 340, height: 190),
                styleMask: [.titled, .closable],
                backing: .buffered,
                defer: false
            )
            panel.title = "Unlock Tara"
            panel.isReleasedWhenClosed = false
            panel.hidesOnDeactivate = false
            panel.delegate = self
            panel.contentViewController = NSHostingController(rootView: UnlockWindowView(store: unlockStore))
            panel.center()
            unlockWindow = panel
        }
        if !(unlockWindow?.isVisible ?? false) {
            unlockStore.reset()
        }
        NSApplication.shared.activate(ignoringOtherApps: true)
        unlockWindow?.center()
        unlockWindow?.makeKeyAndOrderFront(nil)
    }

    private func closeUnlockWindow() {
        unlockWindow?.close()
    }

    func windowWillClose(_ notification: Notification) {
        if let window = notification.object as? NSWindow, window === unlockWindow {
            unlockStore.reset()
        }
    }

    private func showPopover() {
        guard let button = statusItem?.button else {
            return
        }
        if !popover.isShown {
            model.windowDidOpen()
            NSApplication.shared.activate(ignoringOtherApps: true)
            popover.show(relativeTo: button.bounds, of: button, preferredEdge: .minY)
            return
        }
        NSApplication.shared.activate(ignoringOtherApps: true)
    }

    func popoverDidClose(_ notification: Notification) {
        statusItem?.button?.highlight(false)
        if !quitting {
            model.closePanel()
        }
    }
}
