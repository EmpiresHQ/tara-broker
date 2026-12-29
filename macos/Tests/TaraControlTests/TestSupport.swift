import Foundation
import TaraControl

func makeOffer(
    binding: String = "govsso",
    provider: String = "govsso",
    method: String,
    input: String = "none",
    surface: String,
    storedPush: Bool = false
) -> [String: Any] {
    var offer: [String: Any] = [
        "binding": binding,
        "provider": provider,
        "method": method,
        "input": input,
        "surface": surface,
    ]
    if storedPush {
        offer["stored_push"] = true
    }
    return offer
}

func makeService(
    service: String,
    title: String,
    state: String,
    expiresAt: String = "",
    lastError: String = "",
    reason: String = "",
    offers: [[String: Any]] = [],
    locked: Bool = false,
    lockedMessage: String = ""
) -> ServiceStatus {
    var object: [String: Any] = [
        "service": service,
        "title": title,
        "state": state,
        "expires_at": expiresAt,
        "last_error": lastError,
        "reason": reason,
        "offers": offers,
    ]
    if locked {
        object["locked"] = true
        object["locked_message"] = lockedMessage.isEmpty
            ? "the broker is locked, the owner must enter the password"
            : lockedMessage
    }
    let data = try! JSONSerialization.data(withJSONObject: object)
    return try! JSONDecoder().decode(ServiceStatus.self, from: data)
}

func makeAbout(
    version: String = "v1.0.0",
    latest: String,
    newer: Bool,
    dashboardURL: String = "http://127.0.0.1:8788/"
) -> About {
    let object: [String: Any] = [
        "version": version,
        "latest": latest,
        "newer": newer,
        "dashboard_url": dashboardURL,
    ]
    let data = try! JSONSerialization.data(withJSONObject: object)
    return try! JSONDecoder().decode(About.self, from: data)
}

func makeEvent(
    attemptID: String? = nil,
    state: String,
    surface: String? = nil,
    deviceLink: String? = nil,
    qrPNG: String? = nil,
    controlCode: String? = nil,
    browserRequired: Bool? = nil,
    frameUntil: String? = nil,
    deadline: String? = nil,
    error: String? = nil
) -> LoginEvent {
    var object: [String: Any] = ["state": state]
    if let attemptID {
        object["attempt_id"] = attemptID
    }
    if let surface {
        object["surface"] = surface
    }
    if let deviceLink {
        object["device_link"] = deviceLink
    }
    if let qrPNG {
        object["qr_png"] = qrPNG
    }
    if let controlCode {
        object["control_code"] = controlCode
    }
    if let browserRequired {
        object["browser_required"] = browserRequired
    }
    if let frameUntil {
        object["frame_until"] = frameUntil
    }
    if let deadline {
        object["deadline"] = deadline
    }
    if let error {
        object["error"] = error
    }
    let data = try! JSONSerialization.data(withJSONObject: object)
    return try! JSONDecoder().decode(LoginEvent.self, from: data)
}

func rfc3339(_ date: Date) -> String {
    let formatter = ISO8601DateFormatter()
    formatter.formatOptions = [.withInternetDateTime]
    return formatter.string(from: date)
}

final class MemoryNotifiedStore: NotifiedStateStore {
    private let lock = NSLock()
    private var state: NotifiedState

    init(_ state: NotifiedState = NotifiedState()) {
        self.state = state
    }

    func load() -> NotifiedState {
        lock.lock()
        defer { lock.unlock() }
        return state
    }

    func save(_ state: NotifiedState) {
        lock.lock()
        self.state = state
        lock.unlock()
    }

    var snapshot: NotifiedState {
        load()
    }
}

final class FakeNotificationCenter: NotificationCenterClient, @unchecked Sendable {
    private let lock = NSLock()
    private var _available: Bool
    private var _authorization: Bool
    private var _currentAuthorization: Bool
    private var _authorizationCalls = 0
    private var _currentAuthorizationCalls = 0
    private var _delivered: [AppNotification] = []
    private var _deliveryFailures = 0
    private var _authorizationGate: AsyncGate?
    private var _onClick: (@Sendable (AppNotification.Kind) -> Void)?

    init(authorization: Bool = true, isAvailable: Bool = true) {
        _available = isAvailable
        _authorization = authorization
        _currentAuthorization = authorization
    }

    var isAvailable: Bool {
        lock.lock()
        defer { lock.unlock() }
        return _available
    }

    var authorizationCalls: Int {
        lock.lock()
        defer { lock.unlock() }
        return _authorizationCalls
    }

    var currentAuthorizationCalls: Int {
        lock.lock()
        defer { lock.unlock() }
        return _currentAuthorizationCalls
    }

    var delivered: [AppNotification] {
        lock.lock()
        defer { lock.unlock() }
        return _delivered
    }

    func setCurrentAuthorization(_ allowed: Bool) {
        lock.lock()
        _currentAuthorization = allowed
        lock.unlock()
    }

    func setAuthorizationGate(_ gate: AsyncGate?) {
        lock.lock()
        _authorizationGate = gate
        lock.unlock()
    }

    func failNextDeliveries(_ count: Int) {
        lock.lock()
        _deliveryFailures = count
        lock.unlock()
    }

    func requestAuthorization() async -> Bool {
        lock.lock()
        _authorizationCalls += 1
        let gate = _authorizationGate
        let allowed = _authorization
        lock.unlock()
        if let gate {
            await gate.wait()
        }
        return allowed
    }

    func currentAuthorization() async -> Bool {
        lock.lock()
        _currentAuthorizationCalls += 1
        let allowed = _currentAuthorization
        lock.unlock()
        return allowed
    }

    func deliver(_ notification: AppNotification) async throws {
        lock.lock()
        if _deliveryFailures > 0 {
            _deliveryFailures -= 1
            lock.unlock()
            throw NotificationCenterError.unavailable
        }
        _delivered.append(notification)
        lock.unlock()
    }

    func setOnClick(_ handler: (@Sendable (AppNotification.Kind) -> Void)?) {
        lock.lock()
        _onClick = handler
        lock.unlock()
    }

    func click(_ kind: AppNotification.Kind) {
        lock.lock()
        let handler = _onClick
        lock.unlock()
        handler?(kind)
    }
}

final class TestClock: @unchecked Sendable {
    private let lock = NSLock()
    private var value: Date

    init(_ date: Date) {
        self.value = date
    }

    var now: Date {
        lock.lock()
        defer { lock.unlock() }
        return value
    }

    func set(_ date: Date) {
        lock.lock()
        value = date
        lock.unlock()
    }
}

final class AsyncGate: @unchecked Sendable {
    private let lock = NSLock()
    private var opened = false
    private var waiters: [CheckedContinuation<Void, Never>] = []

    func wait() async {
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            self.lock.lock()
            if self.opened {
                self.lock.unlock()
                continuation.resume()
            } else {
                self.waiters.append(continuation)
                self.lock.unlock()
            }
        }
    }

    func open() {
        lock.lock()
        if opened {
            lock.unlock()
            return
        }
        opened = true
        let pending = waiters
        waiters.removeAll()
        lock.unlock()
        for continuation in pending {
            continuation.resume()
        }
    }
}

final class EventFeed: @unchecked Sendable {
    let stream: AsyncThrowingStream<LoginEvent, Error>
    private let lock = NSLock()
    private var continuation: AsyncThrowingStream<LoginEvent, Error>.Continuation?
    private let terminatedFlag: TestFlag

    init() {
        let flag = TestFlag()
        self.terminatedFlag = flag
        var captured: AsyncThrowingStream<LoginEvent, Error>.Continuation? = nil
        self.stream = AsyncThrowingStream<LoginEvent, Error> { continuation in
            captured = continuation
            continuation.onTermination = { _ in
                flag.set()
            }
        }
        self.continuation = captured
    }

    var isTerminated: Bool {
        terminatedFlag.isSet
    }

    @discardableResult
    func send(_ event: LoginEvent) -> Bool {
        lock.lock()
        let current = continuation
        lock.unlock()
        guard let current else {
            return false
        }
        switch current.yield(event) {
        case .enqueued(remaining: _):
            return true
        case .dropped(_):
            return false
        case .terminated:
            return false
        @unknown default:
            return false
        }
    }

    func finish() {
        lock.lock()
        let current = continuation
        continuation = nil
        lock.unlock()
        current?.finish()
    }

    func finish(throwing error: Error) {
        lock.lock()
        let current = continuation
        continuation = nil
        lock.unlock()
        current?.finish(throwing: error)
    }
}

private final class DeinitSignal: @unchecked Sendable {
    private let action: @Sendable () -> Void

    init(_ action: @escaping @Sendable () -> Void) {
        self.action = action
    }

    deinit {
        action()
    }
}

final class SignallingEventFeed: @unchecked Sendable {
    private let lock = NSLock()
    private var queue: [LoginEvent] = []
    private var pending: CheckedContinuation<LoginEvent?, Never>?
    private var finished = false
    private var delivered = 0
    private let consumerEndedFlag = TestFlag()

    var stream: AsyncThrowingStream<LoginEvent, Error> {
        let flag = consumerEndedFlag
        let signal = DeinitSignal { flag.set() }
        let produce: @Sendable () async throws -> LoginEvent? = { [weak self, signal] in
            _ = signal
            guard let self else {
                return nil
            }
            return await self.nextEvent()
        }
        return AsyncThrowingStream<LoginEvent, Error>(unfolding: produce)
    }

    var hasConsumerEnded: Bool {
        consumerEndedFlag.isSet
    }

    var deliveredCount: Int {
        lock.lock()
        defer { lock.unlock() }
        return delivered
    }

    var isWaiting: Bool {
        lock.lock()
        defer { lock.unlock() }
        return pending != nil
    }

    func send(_ event: LoginEvent) {
        lock.lock()
        if finished {
            lock.unlock()
            return
        }
        if let waiter = pending {
            pending = nil
            delivered += 1
            lock.unlock()
            waiter.resume(returning: event)
        } else {
            queue.append(event)
            lock.unlock()
        }
    }

    func finish() {
        lock.lock()
        if finished {
            lock.unlock()
            return
        }
        finished = true
        queue.removeAll()
        let waiter = pending
        pending = nil
        lock.unlock()
        waiter?.resume(returning: nil)
    }

    private func nextEvent() async -> LoginEvent? {
        await withCheckedContinuation { (continuation: CheckedContinuation<LoginEvent?, Never>) in
            lock.lock()
            if !queue.isEmpty {
                let event = queue.removeFirst()
                delivered += 1
                lock.unlock()
                continuation.resume(returning: event)
            } else if finished {
                lock.unlock()
                continuation.resume(returning: nil)
            } else {
                pending = continuation
                lock.unlock()
            }
        }
    }
}

struct BeginCall: Equatable, Sendable {
    let service: String
    let method: String?
    let binding: String?
}

struct CancelCall: Equatable, Sendable {
    let service: String
    let attemptID: String
}

struct EventCall: Equatable, Sendable {
    let service: String
    let attemptID: String?
}

final class FakeLoginClient: LoginClient, @unchecked Sendable {
    private let lock = NSLock()
    private var _begins: [BeginCall] = []
    private var _cancels: [CancelCall] = []
    private var _eventCalls: [EventCall] = []
    private let beginHandler: @Sendable (String, String?, String?) async throws -> String
    private let eventsHandler: @Sendable (String, String?) -> AsyncThrowingStream<LoginEvent, Error>
    private let cancelHandler: @Sendable (String, String) async throws -> Void

    init(
        begin: @escaping @Sendable (String, String?, String?) async throws -> String = { _, _, _ in "attempt-1" },
        events: @escaping @Sendable (String, String?) -> AsyncThrowingStream<LoginEvent, Error> = { _, _ in
            AsyncThrowingStream<LoginEvent, Error> { continuation in
                continuation.finish()
            }
        },
        cancel: @escaping @Sendable (String, String) async throws -> Void = { _, _ in }
    ) {
        self.beginHandler = begin
        self.eventsHandler = events
        self.cancelHandler = cancel
    }

    var begins: [BeginCall] {
        lock.lock()
        defer { lock.unlock() }
        return _begins
    }

    var cancels: [CancelCall] {
        lock.lock()
        defer { lock.unlock() }
        return _cancels
    }

    var eventCalls: [EventCall] {
        lock.lock()
        defer { lock.unlock() }
        return _eventCalls
    }

    func beginLogin(service: String, method: String?, binding: String?) async throws -> String {
        lock.lock()
        _begins.append(BeginCall(service: service, method: method, binding: binding))
        lock.unlock()
        return try await beginHandler(service, method, binding)
    }

    func events(service: String, attemptID: String?) -> AsyncThrowingStream<LoginEvent, Error> {
        lock.lock()
        _eventCalls.append(EventCall(service: service, attemptID: attemptID))
        lock.unlock()
        return eventsHandler(service, attemptID)
    }

    func cancelLogin(service: String, attemptID: String) async throws {
        lock.lock()
        _cancels.append(CancelCall(service: service, attemptID: attemptID))
        lock.unlock()
        try await cancelHandler(service, attemptID)
    }
}

final class TestFlag: @unchecked Sendable {
    private let lock = NSLock()
    private var value = false

    var isSet: Bool {
        lock.lock()
        defer { lock.unlock() }
        return value
    }

    func set() {
        lock.lock()
        value = true
        lock.unlock()
    }
}

final class OperationLog: @unchecked Sendable {
    private let lock = NSLock()
    private var items: [String] = []

    func record(_ event: String) {
        lock.lock()
        items.append(event)
        lock.unlock()
    }

    var snapshot: [String] {
        lock.lock()
        defer { lock.unlock() }
        return items
    }
}

@discardableResult
func waitFor(timeout: TimeInterval = 10.0, _ condition: @escaping () -> Bool) async -> Bool {
    let deadline = Date().addingTimeInterval(timeout)
    while Date() < deadline {
        if condition() {
            return true
        }
        try? await Task.sleep(nanoseconds: 5_000_000)
    }
    return condition()
}
