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
final class AppDelegate: NSObject, NSApplicationDelegate, NSPopoverDelegate {
    private let testNotification: Bool
    private let model: MenuBarViewModel
    private let store: ModelStore
    private let popover = NSPopover()
    private var statusItem: NSStatusItem?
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
        super.init()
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
