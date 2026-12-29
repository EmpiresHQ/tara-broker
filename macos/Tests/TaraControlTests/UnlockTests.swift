import Foundation
import Testing
@testable import TaraControl

private final class UnlockCounter: @unchecked Sendable {
    private let lock = NSLock()
    private var value = 0

    var current: Int {
        lock.lock()
        defer {
            lock.unlock()
        }
        return value
    }

    func increment() {
        lock.lock()
        value += 1
        lock.unlock()
    }
}

private final class UnlockStubClient: BrokerStatusClient, @unchecked Sendable {
    private let lock = NSLock()
    private var _unlockCalls = 0
    private let handler: @Sendable (String) async throws -> UnlockStatus

    init(handler: @escaping @Sendable (String) async throws -> UnlockStatus = { _ in .unlocked }) {
        self.handler = handler
    }

    var unlockCalls: Int {
        lock.lock()
        defer {
            lock.unlock()
        }
        return _unlockCalls
    }

    func services() async throws -> [ServiceStatus] {
        []
    }

    func about() async throws -> About? {
        nil
    }

    func unlock(password: String) async throws -> UnlockStatus {
        lock.lock()
        _unlockCalls += 1
        lock.unlock()
        return try await handler(password)
    }

    func beginLogin(service: String, method: String?, binding: String?) async throws -> String {
        "attempt-unused"
    }

    func events(service: String, attemptID: String?) -> AsyncThrowingStream<LoginEvent, Error> {
        AsyncThrowingStream<LoginEvent, Error> { continuation in
            continuation.finish()
        }
    }

    func cancelLogin(service: String, attemptID: String) async throws {}
}

@Suite("Broker unlock form")
struct UnlockTests {
    @Test func unlockClearsPasswordFieldBeforeNetworkAndAfterTry() async {
        let gate = AsyncGate()
        let entered = TestFlag()
        defer { gate.open() }
        let client = UnlockStubClient { _ in
            entered.set()
            await gate.wait()
            return .wrongPassword
        }
        let form = UnlockFormController(client: client)
        form.password = "synthetic wrong password"

        form.submit()
        #expect(form.password == "")
        #expect(form.phase == .submitting)

        let started = await waitFor { entered.isSet && client.unlockCalls == 1 }
        #expect(started)
        #expect(form.password == "")

        gate.open()
        let done = await waitFor { form.phase == .wrongPassword }
        #expect(done)
        #expect(form.password == "")
        #expect(form.phase.message == "Wrong password")

        form.password = "synthetic second try"
        form.reset()
        #expect(form.password == "")
        #expect(form.phase == .idle)
    }

    @Test func unlockReportsEveryFixedResultAndClearsEachTry() async {
        let cases: [(UnlockStatus, UnlockPhase)] = [
            (.unlocked, .unlocked),
            (.wrongPassword, .wrongPassword),
            (.wait(seconds: 42), .wait(seconds: 42)),
            (.noPassword, .noPassword),
            (.recoveryNeeded, .recoveryNeeded),
        ]
        for item in cases {
            let client = UnlockStubClient { _ in item.0 }
            let form = UnlockFormController(client: client)
            let unlocked = UnlockCounter()
            let dashboard = UnlockCounter()
            form.setOnUnlocked { unlocked.increment() }
            form.setOnOpenDashboard { dashboard.increment() }
            let expectedUnlocked = item.0 == .unlocked ? 1 : 0
            let expectedDashboard = (item.0 == .noPassword || item.0 == .recoveryNeeded) ? 1 : 0
            form.password = "synthetic password"
            form.submit()
            #expect(form.password == "")
            let done = await waitFor {
                form.phase == item.1 &&
                    unlocked.current == expectedUnlocked &&
                    dashboard.current == expectedDashboard
            }
            #expect(done)
            #expect(form.password == "")
            #expect(client.unlockCalls == 1)
            #expect(unlocked.current == expectedUnlocked)
            #expect(dashboard.current == expectedDashboard)
            if item.0 == .wait(seconds: 42) {
                #expect(form.phase.message?.contains("42") == true)
            }
            if item.0 == .noPassword {
                #expect(form.phase.message == "No password is set yet. Opening the dashboard.")
            }
            if item.0 == .recoveryNeeded {
                #expect(form.phase.message == "The broker needs recovery. Opening the dashboard.")
            }
        }
    }

    @Test func unlockNetworkFailureClearsField() async {
        let client = UnlockStubClient { _ in
            throw ControlError.brokerNotRunning
        }
        let form = UnlockFormController(client: client)
        form.password = "synthetic password"
        form.submit()
        #expect(form.password == "")
        let done = await waitFor { form.phase == .failed("The broker is not running.") }
        #expect(done)
        #expect(form.password == "")
        #expect(form.phase.message == "The broker is not running.")
    }
}
