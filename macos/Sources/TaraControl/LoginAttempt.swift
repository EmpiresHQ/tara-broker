import Foundation

public enum LoginPrompt: Equatable, Sendable {
    case qrLink(String)
    case qrPNG(String)
    case compare(String)
    case openDashboard
}

public enum LoginAttemptPhase: Equatable, Sendable {
    case idle
    case starting
    case pending
    case done
    case failed(String)
    case ended
}

public struct LoginAttemptSnapshot: Equatable, Sendable {
    public var service: String?
    public var attemptID: String?
    public var phase: LoginAttemptPhase
    public var prompt: LoginPrompt?

    public init(
        service: String? = nil,
        attemptID: String? = nil,
        phase: LoginAttemptPhase = .idle,
        prompt: LoginPrompt? = nil
    ) {
        self.service = service
        self.attemptID = attemptID
        self.phase = phase
        self.prompt = prompt
    }

    public static let idle = LoginAttemptSnapshot()
}

public protocol LoginClient: Sendable {
    func beginLogin(service: String, method: String?, binding: String?) async throws -> String
    func events(service: String, attemptID: String?) -> AsyncThrowingStream<LoginEvent, Error>
    func cancelLogin(service: String, attemptID: String) async throws
}

extension ControlSocketClient: LoginClient {}

public final class LoginAttemptController: @unchecked Sendable {
    private enum ApplyResult {
        case ignored
        case updated
        case terminal
        case stale
    }

    private let client: any LoginClient
    private let now: @Sendable () -> Date
    private let lock = NSLock()
    private var generation = 0
    private var snapshot = LoginAttemptSnapshot.idle
    private var activeGeneration: Int?
    private var currentAttemptID: String?
    private var currentService: String?
    private var streamTask: Task<Void, Never>?
    private var expiryTask: Task<Void, Never>?
    private var promptExpiresAt: Date?
    private var pendingTasks: [Int: Task<Void, Never>] = [:]
    private var nextTaskID = 0
    private var onChange: (@Sendable (LoginAttemptSnapshot) -> Void)?
    private var onCancelFinished: (@Sendable () -> Void)?

    public init(
        client: any LoginClient,
        now: @escaping @Sendable () -> Date = { Date() },
        onChange: (@Sendable (LoginAttemptSnapshot) -> Void)? = nil
    ) {
        self.client = client
        self.now = now
        self.onChange = onChange
    }

    public func setOnChange(_ handler: (@Sendable (LoginAttemptSnapshot) -> Void)?) {
        lock.lock()
        onChange = handler
        lock.unlock()
    }

    public func setOnCancelFinished(_ handler: (@Sendable () -> Void)?) {
        lock.lock()
        onCancelFinished = handler
        lock.unlock()
    }

    public var hasPendingWork: Bool {
        lock.lock()
        defer {
            lock.unlock()
        }
        return !pendingTasks.isEmpty
    }

    public var current: LoginAttemptSnapshot {
        lock.lock()
        let date = now()
        if let expires = promptExpiresAt, date >= expires {
            let oldExpiry = expiryTask
            snapshot.prompt = nil
            promptExpiresAt = nil
            expiryTask = nil
            let result = snapshot
            lock.unlock()
            oldExpiry?.cancel()
            notify(result)
            return result
        }
        let result = snapshot
        lock.unlock()
        return result
    }

    public func start(service: String, offer: LoginOffer) {
        start(service: service, method: offer.method, binding: offer.binding)
    }

    public func start(service: String, method: String, binding: String) {
        lock.lock()
        generation += 1
        let gen = generation
        let oldAttemptID = currentAttemptID
        let oldService = currentService
        let oldStream = streamTask
        let oldExpiry = expiryTask
        streamTask = nil
        expiryTask = nil
        promptExpiresAt = nil
        currentAttemptID = nil
        currentService = service
        activeGeneration = gen
        let newSnapshot = LoginAttemptSnapshot(
            service: service,
            attemptID: nil,
            phase: .starting,
            prompt: nil
        )
        snapshot = newSnapshot
        lock.unlock()

        oldExpiry?.cancel()
        oldStream?.cancel()
        if let oldAttemptID, let oldService {
            sendCancel(service: oldService, attemptID: oldAttemptID)
        }
        notify(newSnapshot)

        track { [weak self] in
            guard let self else {
                return
            }
            do {
                let attemptID = try await self.client.beginLogin(
                    service: service,
                    method: method,
                    binding: binding
                )
                if self.postReturned(gen: gen, service: service, attemptID: attemptID) {
                    self.startStream(gen: gen, service: service, attemptID: attemptID)
                } else {
                    await self.cancelAttempt(service: service, attemptID: attemptID)
                }
            } catch {
                self.postFailed(gen: gen, error: error)
            }
        }
    }

    public func cancel() {
        lock.lock()
        generation += 1
        let oldAttemptID = currentAttemptID
        let oldService = currentService
        let oldStream = streamTask
        let oldExpiry = expiryTask
        activeGeneration = nil
        currentAttemptID = nil
        currentService = nil
        streamTask = nil
        expiryTask = nil
        promptExpiresAt = nil
        snapshot = .idle
        lock.unlock()

        oldExpiry?.cancel()
        oldStream?.cancel()
        if let oldAttemptID, let oldService {
            sendCancel(service: oldService, attemptID: oldAttemptID)
        }
        notify(.idle)
    }

    public func close() {
        cancel()
    }

    public func expirePromptIfNeeded(now explicitNow: Date? = nil) {
        let date = explicitNow ?? now()
        lock.lock()
        guard let expires = promptExpiresAt, date >= expires else {
            lock.unlock()
            return
        }
        snapshot.prompt = nil
        promptExpiresAt = nil
        let oldExpiry = expiryTask
        expiryTask = nil
        let result = snapshot
        lock.unlock()
        oldExpiry?.cancel()
        notify(result)
    }

    private func postReturned(gen: Int, service: String, attemptID: String) -> Bool {
        lock.lock()
        guard gen == generation, activeGeneration == gen else {
            lock.unlock()
            return false
        }
        currentAttemptID = attemptID
        currentService = service
        snapshot.attemptID = attemptID
        snapshot.phase = .pending
        snapshot.prompt = nil
        promptExpiresAt = nil
        let result = snapshot
        lock.unlock()
        notify(result)
        return true
    }

    private func postFailed(gen: Int, error: Error) {
        lock.lock()
        guard gen == generation, activeGeneration == gen else {
            lock.unlock()
            return
        }
        activeGeneration = nil
        currentAttemptID = nil
        currentService = nil
        streamTask = nil
        let oldExpiry = expiryTask
        expiryTask = nil
        promptExpiresAt = nil
        snapshot.attemptID = nil
        snapshot.phase = .failed(Self.message(for: error))
        snapshot.prompt = nil
        let result = snapshot
        lock.unlock()
        oldExpiry?.cancel()
        notify(result)
    }

    private func startStream(gen: Int, service: String, attemptID: String) {
        lock.lock()
        guard gen == generation, activeGeneration == gen, currentAttemptID == attemptID else {
            lock.unlock()
            return
        }
        lock.unlock()

        let client = self.client
        let task = Task { [weak self] in
            do {
                for try await event in client.events(service: service, attemptID: attemptID) {
                    if Task.isCancelled {
                        return
                    }
                    guard let self else {
                        return
                    }
                    let result = self.applyEvent(
                        event,
                        gen: gen,
                        attemptID: attemptID
                    )
                    switch result {
                    case .ignored, .updated:
                        continue
                    case .terminal, .stale:
                        return
                    }
                }
            } catch {
                // An unexpected end clears the prompt below.
            }
            guard let self else {
                return
            }
            self.streamEnded(gen: gen, attemptID: attemptID)
        }

        lock.lock()
        if gen == generation, activeGeneration == gen, currentAttemptID == attemptID {
            streamTask = task
            lock.unlock()
        } else {
            lock.unlock()
            task.cancel()
        }
    }

    private func streamEnded(gen: Int, attemptID: String) {
        lock.lock()
        guard gen == generation, activeGeneration == gen, currentAttemptID == attemptID else {
            lock.unlock()
            return
        }
        let service = currentService ?? snapshot.service ?? ""
        activeGeneration = nil
        currentAttemptID = nil
        currentService = nil
        streamTask = nil
        let oldExpiry = expiryTask
        expiryTask = nil
        promptExpiresAt = nil
        snapshot.attemptID = nil
        snapshot.phase = .ended
        snapshot.prompt = nil
        let result = snapshot
        lock.unlock()
        oldExpiry?.cancel()
        notify(result)
        if !service.isEmpty {
            sendCancel(service: service, attemptID: attemptID)
        }
    }

    private func applyEvent(
        _ event: LoginEvent,
        gen: Int,
        attemptID: String
    ) -> ApplyResult {
        lock.lock()
        guard gen == generation, activeGeneration == gen, currentAttemptID == attemptID else {
            lock.unlock()
            return .stale
        }
        if let reported = event.attemptID, !reported.isEmpty, reported != attemptID {
            lock.unlock()
            return .ignored
        }

        let eventNow = now()
        switch event.state {
        case "done":
            activeGeneration = nil
            currentAttemptID = nil
            currentService = nil
            streamTask = nil
            let oldExpiry = expiryTask
            expiryTask = nil
            promptExpiresAt = nil
            if let reported = event.attemptID, !reported.isEmpty {
                snapshot.attemptID = reported
            } else {
                snapshot.attemptID = attemptID
            }
            snapshot.phase = .done
            snapshot.prompt = nil
            let result = snapshot
            lock.unlock()
            oldExpiry?.cancel()
            notify(result)
            return .terminal
        case "failed":
            activeGeneration = nil
            currentAttemptID = nil
            currentService = nil
            streamTask = nil
            let oldExpiry = expiryTask
            expiryTask = nil
            promptExpiresAt = nil
            if let reported = event.attemptID, !reported.isEmpty {
                snapshot.attemptID = reported
            } else {
                snapshot.attemptID = attemptID
            }
            let message = nonEmpty(event.error) ?? "Login failed"
            snapshot.phase = .failed(message)
            snapshot.prompt = nil
            let result = snapshot
            lock.unlock()
            oldExpiry?.cancel()
            notify(result)
            return .terminal
        case "":
            activeGeneration = nil
            currentAttemptID = nil
            currentService = nil
            streamTask = nil
            let oldExpiry = expiryTask
            expiryTask = nil
            promptExpiresAt = nil
            snapshot.attemptID = nil
            snapshot.phase = .ended
            snapshot.prompt = nil
            let result = snapshot
            lock.unlock()
            oldExpiry?.cancel()
            notify(result)
            return .terminal
        default:
            let expiry = promptExpiry(for: event)
            let expired = expiry.map { eventNow >= $0 } ?? false
            let newPrompt = expired ? nil : prompt(for: event)
            snapshot.phase = .pending
            snapshot.prompt = newPrompt

            let oldExpiry = expiryTask
            if let expiry, !expired, newPrompt != nil {
                promptExpiresAt = expiry
                let nanoseconds = Self.nanoseconds(until: expiry, from: eventNow)
                expiryTask = Task { [weak self] in
                    try? await Task.sleep(nanoseconds: nanoseconds)
                    if Task.isCancelled {
                        return
                    }
                    self?.expirePromptIfNeeded(now: expiry)
                }
            } else {
                promptExpiresAt = nil
                expiryTask = nil
            }
            let result = snapshot
            lock.unlock()
            oldExpiry?.cancel()
            notify(result)
            return .updated
        }
    }

    private func prompt(for event: LoginEvent) -> LoginPrompt? {
        if event.browserRequired == true {
            return .openDashboard
        }
        switch event.surface ?? "" {
        case "qr-link":
            if let link = nonEmpty(event.deviceLink) {
                return .qrLink(link)
            }
            return nil
        case "qr-png":
            if let picture = nonEmpty(event.qrPNG) {
                return .qrPNG(picture)
            }
            return nil
        case "compare":
            if let code = nonEmpty(event.controlCode) {
                return .compare(code)
            }
            return nil
        case "":
            if let link = nonEmpty(event.deviceLink) {
                return .qrLink(link)
            }
            if let picture = nonEmpty(event.qrPNG) {
                return .qrPNG(picture)
            }
            if let code = nonEmpty(event.controlCode) {
                return .compare(code)
            }
            return nil
        default:
            return .openDashboard
        }
    }

    private func promptExpiry(for event: LoginEvent) -> Date? {
        let deadline = event.deadline.flatMap { TaraTime.parse($0) }
        let frame = event.frameUntil.flatMap { TaraTime.parse($0) }
        switch (deadline, frame) {
        case let (deadline?, frame?):
            return min(deadline, frame)
        case let (deadline?, nil):
            return deadline
        case let (nil, frame?):
            return frame
        default:
            return nil
        }
    }

    private func nonEmpty(_ value: String?) -> String? {
        guard let value, !value.isEmpty else {
            return nil
        }
        return value
    }

    private func sendCancel(service: String, attemptID: String) {
        track { [weak self] in
            guard let self else {
                return
            }
            await self.cancelAttempt(service: service, attemptID: attemptID)
        }
    }

    private func cancelAttempt(service: String, attemptID: String) async {
        do {
            try await client.cancelLogin(service: service, attemptID: attemptID)
        } catch {
        }
        let handler = withLock { onCancelFinished }
        handler?()
    }

    private func track(_ operation: @escaping @Sendable () async -> Void) {
        lock.lock()
        nextTaskID += 1
        let id = nextTaskID
        let task: Task<Void, Never> = Task { [weak self] in
            await operation()
            self?.taskFinished(id)
        }
        pendingTasks[id] = task
        lock.unlock()
    }

    private func taskFinished(_ id: Int) {
        lock.lock()
        pendingTasks[id] = nil
        lock.unlock()
    }

    private func withLock<T>(_ body: () -> T) -> T {
        lock.lock()
        defer {
            lock.unlock()
        }
        return body()
    }

    private func notify(_ snapshot: LoginAttemptSnapshot) {
        let handler = withLock { onChange }
        handler?(snapshot)
    }

    public func waitForPendingWork(timeout: TimeInterval) async {
        let tasks = withLock { Array(pendingTasks.values) }
        guard !tasks.isEmpty else {
            return
        }
        let gate = WaitGate()
        let waiter: Task<Void, Never> = Task {
            for task in tasks {
                await task.value
            }
            gate.finish()
        }
        let timeoutTask: Task<Void, Never> = Task {
            do {
                try await Task.sleep(nanoseconds: Self.sleepNanoseconds(timeout))
            } catch {
            }
            gate.finish()
        }
        _ = waiter
        await gate.wait()
        timeoutTask.cancel()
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

    private static func message(for error: Error) -> String {
        if let control = error as? ControlError {
            if case .timedOut = control {
                return "The broker did not respond. The login may have started."
            }
            if case .invalidResponse = control {
                return "The broker did not respond. The login may have started."
            }
            if case let .refused(_, message) = control, !message.isEmpty {
                return message
            }
        }
        let text = error.localizedDescription
        return text.isEmpty ? "Login failed" : text
    }

    private static func nanoseconds(until date: Date, from base: Date) -> UInt64 {
        let seconds = date.timeIntervalSince(base)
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

private final class WaitGate: @unchecked Sendable {
    private let lock = NSLock()
    private var done = false
    private var continuation: CheckedContinuation<Void, Never>?

    func finish() {
        lock.lock()
        if done {
            lock.unlock()
            return
        }
        done = true
        let waiter = continuation
        continuation = nil
        lock.unlock()
        waiter?.resume()
    }

    func wait() async {
        await withCheckedContinuation { continuation in
            lock.lock()
            if done {
                lock.unlock()
                continuation.resume()
            } else {
                self.continuation = continuation
                lock.unlock()
            }
        }
    }
}
