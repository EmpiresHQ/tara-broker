import Foundation

public enum UnlockPhase: Equatable, Sendable {
    case idle
    case submitting
    case wrongPassword
    case wait(seconds: Int)
    case noPassword
    case recoveryNeeded
    case unlocked
    case failed(String)

    public var message: String? {
        switch self {
        case .idle, .submitting, .unlocked:
            return nil
        case .wrongPassword:
            return "Wrong password"
        case let .wait(seconds):
            if seconds == 1 {
                return "Too many failed attempts. Wait 1 second and try again."
            }
            return "Too many failed attempts. Wait \(seconds) seconds and try again."
        case .noPassword:
            return "No password is set yet. Opening the dashboard."
        case .recoveryNeeded:
            return "The broker needs recovery. Opening the dashboard."
        case let .failed(message):
            return message
        }
    }
}

public final class UnlockFormController: @unchecked Sendable {
    private let client: any BrokerStatusClient
    private let lock = NSLock()
    private var _password = ""
    private var _phase: UnlockPhase = .idle
    private var _onChange: (@Sendable (UnlockPhase) -> Void)?
    private var _onUnlocked: (@Sendable () -> Void)?
    private var _onOpenDashboard: (@Sendable () -> Void)?
    private var generation = 0
    private var submitting = false

    public init(client: any BrokerStatusClient) {
        self.client = client
    }

    public var password: String {
        get { withLock { _password } }
        set {
            withLock {
                _password = newValue
            }
        }
    }

    public var phase: UnlockPhase {
        withLock { _phase }
    }

    public var canSubmit: Bool {
        withLock { !submitting }
    }

    public func setOnChange(_ handler: (@Sendable (UnlockPhase) -> Void)?) {
        withLock {
            _onChange = handler
        }
    }

    public func setOnUnlocked(_ handler: (@Sendable () -> Void)?) {
        withLock {
            _onUnlocked = handler
        }
    }

    public func setOnOpenDashboard(_ handler: (@Sendable () -> Void)?) {
        withLock {
            _onOpenDashboard = handler
        }
    }

    public func reset() {
        let changed = withLock { () -> Bool in
            generation += 1
            submitting = false
            _password = ""
            let changed = _phase != .idle
            _phase = .idle
            return changed
        }
        if changed {
            notify(.idle)
        }
    }

    public func submit() {
        let (attempt, gen) = withLock { () -> (String, Int) in
            let value = _password
            _password = ""
            generation += 1
            submitting = true
            _phase = .submitting
            return (value, generation)
        }
        notify(.submitting)

        let client = self.client
        Task { [weak self] in
            let phase: UnlockPhase
            do {
                let status = try await client.unlock(password: attempt)
                switch status {
                case .unlocked:
                    phase = .unlocked
                case .wrongPassword:
                    phase = .wrongPassword
                case let .wait(seconds):
                    phase = .wait(seconds: seconds)
                case .noPassword:
                    phase = .noPassword
                case .recoveryNeeded:
                    phase = .recoveryNeeded
                }
            } catch {
                phase = .failed(Self.message(for: error))
            }
            guard let self else {
                return
            }
            let applied = self.withLock { () -> Bool in
                guard self.generation == gen else {
                    return false
                }
                self.submitting = false
                self._password = ""
                self._phase = phase
                return true
            }
            guard applied else {
                return
            }
            self.notify(phase)
            if phase == .unlocked {
                let handler = self.withLock { self._onUnlocked }
                handler?()
            }
            if phase == .noPassword || phase == .recoveryNeeded {
                let handler = self.withLock { self._onOpenDashboard }
                handler?()
            }
        }
    }

    private func notify(_ phase: UnlockPhase) {
        let handler = withLock { _onChange }
        handler?(phase)
    }

    private func withLock<T>(_ body: () -> T) -> T {
        lock.lock()
        defer {
            lock.unlock()
        }
        return body()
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
        return text.isEmpty ? "The broker did not respond." : text
    }
}
