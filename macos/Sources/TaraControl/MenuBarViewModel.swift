import Foundation

public protocol BrokerStatusClient: LoginClient {
    func services() async throws -> [ServiceStatus]
    func about() async throws -> About?
    func unlock(password: String) async throws -> UnlockStatus
}

extension BrokerStatusClient {
    public func unlock(password: String) async throws -> UnlockStatus {
        throw ControlError.refused(status: 404, message: "unlock is not available")
    }
}

extension ControlSocketClient: BrokerStatusClient {}

public final class MenuBarViewModel: @unchecked Sendable {
    public static let defaultPollInterval: TimeInterval = 30

    private let client: any BrokerStatusClient
    private let opener: any URLOpener
    private let processRunner: any ProcessRunning
    private let stateDirectory: URL
    private let pollInterval: TimeInterval
    private let fileExists: @Sendable (String) -> Bool
    private let loginController: LoginAttemptController
    public let unlockForm: UnlockFormController
    private let notificationCenter: (any NotificationCenterClient)?
    private let notificationModel: NotificationModel?
    private let updateController: UpdateController
    private let lock = NSLock()

    private var _rows: [ServiceRow] = []
    private var _brokerRunning = false
    private var _brokerLocked = false
    private var _statusMessage: String?
    private var _dashboardBaseURL: URL?
    private var _brokerVersion: String?
    private var _availableVersion: String?
    private var _notificationsAllowed: Bool?
    private var _restartError: String?
    private var _onChange: (@Sendable () -> Void)?
    private var _onOpenWindow: (@Sendable () -> Void)?
    private var _onOpenUnlock: (@Sendable () -> Void)?
    private var _authorizationRequest: Task<Bool, Never>?
    private var _authorizationCompleted = false
    private var _pollTask: Task<Void, Never>?
    private var _nextRefreshSequence = 0
    private var _lastAppliedRefreshSequence = 0

    public init(
        client: any BrokerStatusClient,
        opener: any URLOpener,
        processRunner: any ProcessRunning,
        stateDirectory: URL = ControlSocketClient.defaultStateDirectory,
        pollInterval: TimeInterval = MenuBarViewModel.defaultPollInterval,
        fileExists: @escaping @Sendable (String) -> Bool = {
            FileManager.default.fileExists(atPath: $0)
        },
        notificationCenter: (any NotificationCenterClient)? = nil,
        notifiedStore: (any NotifiedStateStore)? = nil,
        updateStore: (any UpdateStateStore)? = nil,
        instanceLock: SingleInstanceLock? = nil,
        updateWait: (@Sendable (TimeInterval) async -> Void)? = nil,
        updateProbeTimeout: TimeInterval = 2,
        environment: [String: String] = ProcessInfo.processInfo.environment
    ) {
        self.client = client
        self.opener = opener
        self.processRunner = processRunner
        self.stateDirectory = stateDirectory
        self.pollInterval = pollInterval
        self.fileExists = fileExists
        self.notificationCenter = notificationCenter
        if notificationCenter != nil {
            self.notificationModel = NotificationModel(
                store: notifiedStore ?? UserDefaultsNotifiedStateStore()
            )
        } else {
            self.notificationModel = nil
        }
        let controller = LoginAttemptController(client: client)
        self.loginController = controller
        let unlockForm = UnlockFormController(client: client)
        self.unlockForm = unlockForm
        let probeTimeout = updateProbeTimeout
        self.updateController = UpdateController(
            processRunner: processRunner,
            fileExists: fileExists,
            store: updateStore ?? UserDefaultsUpdateStateStore(),
            instanceLock: instanceLock,
            wait: updateWait ?? { seconds in
                await UpdateController.systemWait(seconds: seconds)
            },
            environment: environment
        )
        controller.setOnChange { [weak self] snapshot in
            self?.loginChanged(snapshot)
        }
        controller.setOnCancelFinished { [weak self] in
            self?.cancelFinished()
        }
        unlockForm.setOnUnlocked { [weak self] in
            self?.unlockFinished()
        }
        unlockForm.setOnOpenDashboard { [weak self] in
            self?.openDashboard()
        }
        notificationCenter?.setOnClick { [weak self] _ in
            self?.notificationClicked()
        }
        updateController.setOnChange { [weak self] in
            self?.notifyChange()
        }
        updateController.setProbeBroker { [weak self] in
            guard let self else {
                return .notRunning
            }
            return await self.probeBroker(timeout: probeTimeout)
        }
    }

    public func setOnChange(_ handler: (@Sendable () -> Void)?) {
        withLock {
            _onChange = handler
        }
    }

    public func setOnOpenWindow(_ handler: (@Sendable () -> Void)?) {
        withLock {
            _onOpenWindow = handler
        }
    }

    public func setOnOpenUnlock(_ handler: (@Sendable () -> Void)?) {
        withLock {
            _onOpenUnlock = handler
        }
    }

    public var rows: [ServiceRow] {
        withLock { _rows }
    }

    public var brokerRunning: Bool {
        withLock { _brokerRunning }
    }

    public var brokerLocked: Bool {
        withLock { _brokerLocked }
    }

    public var statusMessage: String? {
        withLock { _statusMessage }
    }

    public var restartError: String? {
        withLock { _restartError }
    }

    public var availableVersion: String? {
        withLock { _availableVersion }
    }

    public var updatePhase: UpdatePhase {
        updateController.phase
    }

    public var updateRecord: UpdateRecord? {
        updateController.pendingRecord
    }

    public var updateNote: String? {
        updateController.note
    }

    public var isUpdating: Bool {
        updateController.isRunning
    }

    public var hasUnfinishedUpdate: Bool {
        updateController.hasUnfinishedUpdate
    }

    public var updateFailure: UpdateFailure? {
        switch updateController.phase {
        case let .failed(failure, _):
            return failure
        case .idle, .running, .waitingForFormula, .finished:
            return nil
        }
    }

    public var updateInstalledVersion: String? {
        switch updateController.phase {
        case let .running(_, installed):
            return installed
        case let .failed(_, installed):
            return installed
        case let .waitingForFormula(installed):
            return installed
        case let .finished(installed, _):
            return installed.isEmpty ? nil : installed
        case .idle:
            return nil
        }
    }

    public func setOnQuitAfterRelaunch(_ handler: (@Sendable () -> Void)?) {
        updateController.setOnQuitAfterRelaunch(handler)
    }

    public var notificationsAllowed: Bool? {
        withLock { _notificationsAllowed }
    }

    public var notificationsMessage: String? {
        withLock { () -> String? in
            _notificationsAllowed == false ? NotificationGuidance.message : nil
        }
    }

    @discardableResult
    public func requestNotificationPermission() async -> Bool {
        await ensureNotificationPermission()
    }

    public func refreshNotificationPermission() async {
        guard let center = self.notificationCenter else {
            return
        }
        let inFlight = withLock { () -> Task<Bool, Never>? in
            guard let request = _authorizationRequest, !_authorizationCompleted else {
                return nil
            }
            return request
        }
        if let inFlight {
            _ = await inFlight.value
            return
        }
        let allowed = await center.currentAuthorization()
        setNotificationsAllowed(allowed)
    }

    public var iconState: IconState {
        IconRules.state(brokerRunning: brokerRunning, rows: rows, brokerLocked: brokerLocked)
    }

    public var login: LoginAttemptSnapshot {
        loginController.current
    }

    public var loginDetailsURL: URL? {
        guard let base = resolvedDashboardBaseURL() else {
            return nil
        }
        return Self.appendPath("login-details", to: base)
    }

    public var hasActiveLogin: Bool {
        switch loginController.current.phase {
        case .starting, .pending:
            return true
        case .idle, .done, .failed, .ended:
            return false
        }
    }

    public func refreshStatus() async {
        let sequence = nextRefreshSequence()
        do {
            let statuses = try await client.services()
            let rows = ServiceRows.make(from: statuses)
            let locked = statuses.contains { $0.locked }
            var aboutBase: URL?
            var about: About?
            do {
                about = try await client.about()
                if let about,
                   !about.dashboardURL.isEmpty,
                   let url = URL(string: about.dashboardURL) {
                    aboutBase = url
                }
            } catch {
                // An older broker has no about route; the addresses file is the fallback.
            }
            let result = withLock { () -> (applied: Bool, alerts: [PendingAlert]) in
                guard sequence > _lastAppliedRefreshSequence else {
                    return (false, [])
                }
                _lastAppliedRefreshSequence = sequence
                _brokerRunning = true
                _brokerLocked = locked
                _rows = rows
                _statusMessage = nil
                _dashboardBaseURL = aboutBase
                _brokerVersion = about?.version
                _availableVersion = Self.availableVersion(from: about)
                guard let model = self.notificationModel else {
                    return (true, [])
                }
                model.observe(services: statuses, about: about, locked: locked)
                return (true, model.takePendingAlerts())
            }
            guard result.applied else {
                return
            }
            notifyChange()
            guard !result.alerts.isEmpty else {
                return
            }
            let allowed = await ensureNotificationPermission()
            guard allowed else {
                withLock {
                    for alert in result.alerts {
                        notificationModel?.release(alert)
                    }
                }
                return
            }
            let alerts = withLock { () -> [PendingAlert] in
                guard let model = self.notificationModel else {
                    return []
                }
                return result.alerts.compactMap { model.revalidate($0) }
            }
            guard let center = self.notificationCenter else {
                return
            }
            for alert in alerts {
                do {
                    try await center.deliver(alert.notification)
                    withLock {
                        notificationModel?.accept(alert)
                    }
                } catch {
                    withLock {
                        notificationModel?.release(alert)
                    }
                }
            }
        } catch {
            let applied = withLock { () -> Bool in
                guard sequence > _lastAppliedRefreshSequence else {
                    return false
                }
                _lastAppliedRefreshSequence = sequence
                _brokerRunning = false
                _brokerLocked = false
                _rows = []
                _statusMessage = Self.message(for: error)
                return true
            }
            if applied {
                notifyChange()
            }
        }
    }

    public func windowDidOpen() {
        Task { [weak self] in
            await self?.refreshNotificationPermission()
            await self?.refreshStatus()
        }
    }

    public func systemDidWake() {
        Task { [weak self] in
            await self?.refreshStatus()
        }
    }

    public func startPolling() {
        let interval = pollInterval
        withLock {
            guard _pollTask == nil else {
                return
            }
            let task = Task { [weak self] in
                guard let self else {
                    return
                }
                await self.refreshStatus()
                while !Task.isCancelled {
                    do {
                        try await Task.sleep(nanoseconds: Self.sleepNanoseconds(interval))
                    } catch {
                        break
                    }
                    if Task.isCancelled {
                        break
                    }
                    await self.refreshStatus()
                }
            }
            _pollTask = task
        }
    }

    public func stopPolling() {
        let task = withLock { () -> Task<Void, Never>? in
            let current = _pollTask
            _pollTask = nil
            return current
        }
        task?.cancel()
    }

    public func startLogin(service: String, method: String, binding: String) {
        loginController.start(service: service, method: method, binding: binding)
    }

    public func startLogin(_ row: ServiceRow) {
        if case let .login(method, binding) = row.action {
            startLogin(service: row.service, method: method, binding: binding)
        }
    }

    public func cancelLogin() {
        loginController.cancel()
    }

    public func closePanel() {
        loginController.cancel()
    }

    public func requestUnlock() {
        let handler = withLock { _onOpenUnlock }
        handler?()
    }

    public func openDashboard() {
        guard let url = resolvedDashboardBaseURL() else {
            setStatusMessageIfRunning("The dashboard address could not be read.")
            return
        }
        opener.open(url)
    }

    public func openNotificationSettings() {
        opener.open(NotificationGuidance.settingsURL)
    }

    public func openLoginDetails() {
        guard let url = loginDetailsURL else {
            setStatusMessageIfRunning("The dashboard address could not be read.")
            return
        }
        opener.open(url)
    }

    public func startUpdate() async {
        guard let target = availableVersion else {
            return
        }
        let starting = withLock { _brokerVersion } ?? ""
        await updateController.start(startingVersion: starting, targetVersion: target)
    }

    public func retryUpdate() async {
        await updateController.retry()
    }

    public func restartBroker() async {
        let candidates = ["/opt/homebrew/bin/brew", "/usr/local/bin/brew"]
        guard let brew = candidates.first(where: { fileExists($0) }) else {
            setRestartError("Homebrew was not found, so the broker could not be restarted.")
            return
        }
        let folder = URL(fileURLWithPath: brew).deletingLastPathComponent().path
        let result = await processRunner.run(
            executable: brew,
            arguments: ["services", "restart", "tara-broker"],
            environment: ["PATH": "\(folder):/usr/bin:/bin"]
        )
        if result.exitCode == 0 {
            setRestartError(nil)
            await refreshStatus()
            return
        }
        let errorText = result.errorOutput.trimmingCharacters(in: .whitespacesAndNewlines)
        let outputText = result.output.trimmingCharacters(in: .whitespacesAndNewlines)
        let detail = errorText.isEmpty ? outputText : errorText
        if detail.isEmpty {
            setRestartError("Could not restart the broker (exit code \(result.exitCode)).")
        } else {
            setRestartError("Could not restart the broker: \(detail)")
        }
    }

    @discardableResult
    public func beginQuit() -> Bool {
        stopPolling()
        let active = hasActiveLogin
        loginController.cancel()
        return active || loginController.hasPendingWork
    }

    public func finishQuit(timeout: TimeInterval = 3) async {
        await loginController.waitForPendingWork(timeout: timeout)
    }

    private func loginChanged(_ snapshot: LoginAttemptSnapshot) {
        notifyChange()
        switch snapshot.phase {
        case .done, .failed, .ended:
            requestRefresh()
        case .idle, .starting, .pending:
            break
        }
    }

    private func cancelFinished() {
        requestRefresh()
    }

    private func unlockFinished() {
        notifyChange()
        requestRefresh()
    }

    private func requestRefresh() {
        Task { [weak self] in
            await self?.refreshStatus()
        }
    }

    private enum BrokerProbeCall: Sendable {
        case running([ServiceStatus])
        case timedOut
        case failure(String)
    }

    private static func locked(_ statuses: [ServiceStatus]) -> Bool {
        statuses.contains { $0.locked }
    }

    private func nextRefreshSequence() -> Int {
        withLock {
            _nextRefreshSequence += 1
            return _nextRefreshSequence
        }
    }

    private func probeBroker(timeout: TimeInterval) async -> BrokerProbeResult {
        let sequence = nextRefreshSequence()
        let client = self.client
        let result: BrokerProbeCall? = await raceWithTimeout(seconds: timeout) {
            do {
                let statuses = try await client.services()
                return .running(statuses)
            } catch {
                if let control = error as? ControlError, control == .timedOut {
                    return .timedOut
                }
                return .failure(MenuBarViewModel.message(for: error))
            }
        }
        guard let result else {
            applyBrokerProbeState(
                sequence: sequence,
                running: false,
                locked: false,
                rows: [],
                status: "The broker did not respond."
            )
            return .timedOut
        }
        switch result {
        case let .running(statuses):
            applyBrokerProbeState(
                sequence: sequence,
                running: true,
                locked: Self.locked(statuses),
                rows: ServiceRows.make(from: statuses),
                status: nil
            )
            return .running
        case .timedOut:
            applyBrokerProbeState(
                sequence: sequence,
                running: false,
                locked: false,
                rows: [],
                status: "The broker did not respond."
            )
            return .timedOut
        case let .failure(message):
            applyBrokerProbeState(
                sequence: sequence,
                running: false,
                locked: false,
                rows: [],
                status: message
            )
            return .notRunning
        }
    }

    private func applyBrokerProbeState(
        sequence: Int,
        running: Bool,
        locked: Bool,
        rows: [ServiceRow],
        status: String?
    ) {
        let applied = withLock { () -> Bool in
            guard sequence > _lastAppliedRefreshSequence else {
                return false
            }
            _lastAppliedRefreshSequence = sequence
            _brokerRunning = running
            _brokerLocked = locked
            _rows = rows
            _statusMessage = status
            return true
        }
        if applied {
            notifyChange()
        }
    }

    private func resolvedDashboardBaseURL() -> URL? {
        let (cached, running) = withLock { (_dashboardBaseURL, _brokerRunning) }
        if running, let cached {
            return cached
        }
        if let fromFile = addressesDashboardURL() {
            return fromFile
        }
        return cached
    }

    private func addressesDashboardURL() -> URL? {
        let file = stateDirectory.appendingPathComponent("addresses.json")
        guard let data = try? Data(contentsOf: file),
              let addresses = try? JSONDecoder().decode(StoredAddresses.self, from: data),
              !addresses.dashboardAddr.isEmpty else {
            return nil
        }
        return URL(string: "http://\(addresses.dashboardAddr)/")
    }

    private func setRestartError(_ message: String?) {
        withLock {
            _restartError = message
        }
        notifyChange()
    }

    private func setStatusMessageIfRunning(_ message: String) {
        let changed = withLock { () -> Bool in
            guard _brokerRunning else {
                return false
            }
            _statusMessage = message
            return true
        }
        if changed {
            notifyChange()
        }
    }

    private func notificationClicked() {
        let handler = withLock { _onOpenWindow }
        handler?()
    }

    private func ensureNotificationPermission() async -> Bool {
        guard let center = self.notificationCenter else {
            return false
        }
        let existing = withLock { () -> (task: Task<Bool, Never>?, allowed: Bool) in
            if let task = _authorizationRequest, !_authorizationCompleted {
                return (task, false)
            }
            if _authorizationCompleted, let allowed = _notificationsAllowed {
                return (nil, allowed)
            }
            let created = Task { [weak self] in
                let allowed = await center.requestAuthorization()
                self?.finishAuthorizationRequest(allowed)
                return allowed
            }
            _authorizationRequest = created
            return (created, false)
        }
        if let task = existing.task {
            return await task.value
        }
        return existing.allowed
    }

    private func finishAuthorizationRequest(_ allowed: Bool) {
        let changed = withLock { () -> Bool in
            let previous = _notificationsAllowed
            _notificationsAllowed = allowed
            _authorizationCompleted = true
            return previous != allowed
        }
        if changed {
            notifyChange()
        }
    }

    private func setNotificationsAllowed(_ allowed: Bool) {
        let changed = withLock { () -> Bool in
            let previous = _notificationsAllowed
            _notificationsAllowed = allowed
            return previous != allowed
        }
        if changed {
            notifyChange()
        }
    }

    private func notifyChange() {
        let handler = withLock { _onChange }
        handler?()
    }

    private static func availableVersion(from about: About?) -> String? {
        guard let about, about.newer, !about.latest.isEmpty else {
            return nil
        }
        return about.latest
    }

    private func withLock<T>(_ body: () -> T) -> T {
        lock.lock()
        defer {
            lock.unlock()
        }
        return body()
    }

    private static func appendPath(_ path: String, to base: URL) -> URL? {
        var text = base.absoluteString
        while text.hasSuffix("/") {
            text.removeLast()
        }
        return URL(string: text + "/" + path)
    }

    private static func message(for error: Error) -> String {
        if let control = error as? ControlError {
            switch control {
            case .brokerNotRunning:
                return "The broker is not running."
            case .timedOut:
                return "The broker did not respond."
            case let .refused(_, message):
                return message.isEmpty ? control.localizedDescription : message
            case .socketPathTooLong, .invalidResponse:
                return control.localizedDescription
            }
        }
        let text = error.localizedDescription
        return text.isEmpty ? "The broker is not running." : text
    }

    private static func sleepNanoseconds(_ seconds: TimeInterval) -> UInt64 {
        if seconds <= 0 {
            return 0
        }
        let value = seconds * 1_000_000_000
        if value >= Double(UInt64.max) {
            return UInt64.max
        }
        return UInt64(value)
    }
}

private struct StoredAddresses: Decodable {
    let dashboardAddr: String

    enum CodingKeys: String, CodingKey {
        case dashboardAddr = "dashboard_addr"
    }
}
