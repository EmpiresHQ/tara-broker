import Foundation
import Testing
@testable import TaraControl

@Suite("Control socket client")
struct ControlSocketClientTests {
    @Test func servicesRoute() async throws {
        let body = #"[{"service":"health","title":"Terviseportaal","state":"connected","expires_at":"2026-12-15T12:00:00Z","last_error":"","reason":"expired","offers":[{"binding":"govsso","provider":"govsso","method":"smartid-qr","input":"none","surface":"qr-link","stored_push":true},{"binding":"govsso","provider":"govsso","method":"mobile-id","input":"phone-and-code","surface":"compare"}]}]"#
        let broker = try FakeBroker { _, connection in
            connection.sendJSON(status: 200, body: body)
        }
        defer { broker.stop() }

        let client = ControlSocketClient(socketPath: broker.socketPath)
        let services = try await client.services()

        #expect(services.count == 1)
        guard let service = services.first else {
            Issue.record("missing service")
            return
        }
        #expect(service.service == "health")
        #expect(service.title == "Terviseportaal")
        #expect(service.state == "connected")
        #expect(service.expiresAt == "2026-12-15T12:00:00Z")
        #expect(service.lastError == "")
        #expect(service.reason == "expired")
        #expect(service.offers.count == 2)
        guard service.offers.count == 2 else {
            return
        }
        #expect(service.offers[0].binding == "govsso")
        #expect(service.offers[0].method == "smartid-qr")
        #expect(service.offers[0].surface == "qr-link")
        #expect(service.offers[0].storedPush == true)
        #expect(service.offers[1].input == "phone-and-code")
        #expect(service.offers[1].storedPush == false)

        let requests = broker.requests()
        #expect(requests.count == 1)
        guard let request = requests.first else {
            Issue.record("missing request")
            return
        }
        #expect(request.method == "GET")
        #expect(request.target == "/v1/services")
    }

    @Test func olderBrokerServicesAcceptMissingReasonAndUnknownFields() async throws {
        let body = #"[{"service":"health","title":"Terviseportaal","state":"connected","expires_at":"","last_error":"","future_field":123,"offers":[]}]"#
        let broker = try FakeBroker { _, connection in
            connection.sendJSON(status: 200, body: body)
        }
        defer { broker.stop() }

        let client = ControlSocketClient(socketPath: broker.socketPath)
        let services = try await client.services()

        #expect(services.count == 1)
        guard let service = services.first else {
            Issue.record("missing service")
            return
        }
        #expect(service.reason == "")
        #expect(service.offers.isEmpty)
        #expect(service.locked == false)
        #expect(service.lockedMessage == "")
    }

    @Test func servicesDecodeLockedFields() async throws {
        let body = #"[{"service":"health","title":"Terviseportaal","state":"not_connected","expires_at":"","last_error":"","reason":"","offers":[],"locked":true,"locked_message":"the broker is locked, the owner must enter the password"}]"#
        let broker = try FakeBroker { _, connection in
            connection.sendJSON(status: 200, body: body)
        }
        defer { broker.stop() }

        let client = ControlSocketClient(socketPath: broker.socketPath)
        let services = try await client.services()

        #expect(services.count == 1)
        guard let service = services.first else {
            Issue.record("missing service")
            return
        }
        #expect(service.locked == true)
        #expect(service.lockedMessage == "the broker is locked, the owner must enter the password")
    }

    @Test func unlockRouteSendsPasswordAndDecodesFixedAnswers() async throws {
        let cases: [(Int, String, UnlockStatus)] = [
            (200, #"{"status":"unlocked"}"#, .unlocked),
            (401, #"{"status":"wrong_password"}"#, .wrongPassword),
            (429, #"{"status":"wait","wait_seconds":42}"#, .wait(seconds: 42)),
            (409, #"{"status":"no_password"}"#, .noPassword),
            (409, #"{"status":"recovery_needed"}"#, .recoveryNeeded),
        ]
        for item in cases {
            let broker = try FakeBroker { _, connection in
                connection.sendJSON(status: item.0, reason: "Fixed", body: item.1)
            }
            defer { broker.stop() }
            let client = ControlSocketClient(socketPath: broker.socketPath)
            let answer = try await client.unlock(password: "synthetic password")
            #expect(answer == item.2)
            guard let request = broker.requests().first else {
                Issue.record("missing unlock request")
                continue
            }
            #expect(request.method == "POST")
            #expect(request.target == "/v1/unlock")
            #expect(request.headers["content-type"] == "application/json")
            let fields = try JSONSerialization.jsonObject(with: request.body) as? [String: String]
            #expect(fields == ["password": "synthetic password"])
        }
    }

    @Test func olderBrokerWithoutUnlockRouteIsRefused() async throws {
        let broker = try FakeBroker { _, connection in
            connection.sendJSON(status: 404, reason: "Not Found", body: #"{"error":"not found"}"#)
        }
        defer { broker.stop() }

        let client = ControlSocketClient(socketPath: broker.socketPath)
        do {
            _ = try await client.unlock(password: "synthetic password")
            Issue.record("an older broker without /v1/unlock answered an unlock")
        } catch let error as ControlError {
            guard case let .refused(status, _) = error else {
                Issue.record("unexpected unlock error: \(error)")
                return
            }
            #expect(status == 404)
        }
    }

    @Test func beginLoginRoute() async throws {
        let broker = try FakeBroker { _, connection in
            connection.sendJSON(status: 202, reason: "Accepted", body: #"{"attempt_id":"attempt-1"}"#)
        }
        defer { broker.stop() }

        let client = ControlSocketClient(socketPath: broker.socketPath)
        let attemptID = try await client.beginLogin(
            service: "health",
            method: "smartid-code",
            binding: "native"
        )

        #expect(attemptID == "attempt-1")
        let requests = broker.requests()
        #expect(requests.count == 1)
        guard let request = requests.first else {
            Issue.record("missing request")
            return
        }
        #expect(request.method == "POST")
        #expect(request.target == "/v1/login/health")
        #expect(request.headers["content-type"] == "application/json")
        guard let fields = try JSONSerialization.jsonObject(with: request.body) as? [String: String] else {
            Issue.record("login body is not a string object")
            return
        }
        #expect(fields["method"] == "smartid-code")
        #expect(fields["binding"] == "native")
        #expect(fields.count == 2)
    }

    @Test func beginLoginWithoutSelectorSendsEmptyObject() async throws {
        let broker = try FakeBroker { _, connection in
            connection.sendJSON(status: 202, reason: "Accepted", body: #"{"attempt_id":"attempt-2"}"#)
        }
        defer { broker.stop() }

        let client = ControlSocketClient(socketPath: broker.socketPath)
        let attemptID = try await client.beginLogin(service: "health")
        #expect(attemptID == "attempt-2")
        guard let request = broker.requests().first else {
            Issue.record("missing request")
            return
        }
        guard let fields = try JSONSerialization.jsonObject(with: request.body) as? [String: String] else {
            Issue.record("login body is not an object")
            return
        }
        #expect(fields.isEmpty)
    }

    @Test func eventsChunkedAndSplitLines() async throws {
        let gate = Gate()
        let broker = try FakeBroker { _, connection in
            connection.startChunked()
            connection.sendChunk("{\"attempt_id\":\"attempt-1\",\"state\":\"pending\",\"device_link\":\"smart-id://example.invalid/link\"}\n")
            _ = gate.wait(timeout: 10.0)
            connection.sendChunk("{\"attempt_id\":\"attempt-1\",\"state\":\"pending\",\"qr_png\":\"AA")
            connection.sendChunk("ABBB\"}\n{\"attempt_id\":\"attempt-1\",\"state\":\"done\"}\n")
            connection.endChunks()
        }
        defer {
            gate.signal()
            broker.stop()
        }

        let client = ControlSocketClient(socketPath: broker.socketPath)
        var events: [LoginEvent] = []
        for try await event in client.events(service: "health", attemptID: "attempt-1") {
            events.append(event)
            if events.count == 1 {
                gate.signal()
            }
        }

        #expect(!gate.timedOut)
        #expect(events.count == 3)
        guard events.count == 3 else {
            return
        }
        #expect(events[0].attemptID == "attempt-1")
        #expect(events[0].state == "pending")
        #expect(events[0].deviceLink == "smart-id://example.invalid/link")
        #expect(events[1].qrPNG == "AAABBB")
        #expect(events[2].state == "done")

        guard let request = broker.requests().first else {
            Issue.record("missing request")
            return
        }
        #expect(request.method == "GET")
        #expect(request.target == "/v1/login/health/events?attempt_id=attempt-1")
    }

    @Test func eventsEndWithEmptyState() async throws {
        let broker = try FakeBroker { _, connection in
            connection.startChunked()
            connection.sendChunk("{\"state\":\"\"}\n")
            connection.endChunks()
        }
        defer { broker.stop() }

        let client = ControlSocketClient(socketPath: broker.socketPath)
        var events: [LoginEvent] = []
        for try await event in client.events(service: "health", attemptID: "missing") {
            events.append(event)
        }

        #expect(events.count == 1)
        #expect(events.first?.state == "")
        #expect(events.first?.attemptID == nil)
    }

    @Test func eventsAcceptLineAt256KiBIncludingNewline() async throws {
        let fixture = qrEventLine(jsonBytes: 256 * 1024 - 1)
        #expect(fixture.line.count == 256 * 1024)
        let lineData = fixture.line
        let expectedPNG = fixture.padding
        let broker = try FakeBroker { _, connection in
            connection.startChunked()
            var offset = 0
            while offset < lineData.count {
                let end = Swift.min(offset + 32 * 1024, lineData.count)
                connection.sendChunk(Data(lineData[offset..<end]))
                offset = end
            }
            connection.sendChunk("{\"attempt_id\":\"attempt-1\",\"state\":\"done\"}\n")
            connection.endChunks()
        }
        defer { broker.stop() }

        let client = ControlSocketClient(socketPath: broker.socketPath)
        var events: [LoginEvent] = []
        for try await event in client.events(service: "health", attemptID: "attempt-1") {
            events.append(event)
        }

        #expect(events.count == 2)
        guard events.count == 2 else {
            return
        }
        #expect(events[0].state == "pending")
        #expect(events[0].qrPNG == expectedPNG)
        #expect(events[1].state == "done")
    }

    @Test func eventsRejectLineLargerThan256KiB() async throws {
        let fixture = qrEventLine(jsonBytes: 256 * 1024 + 1)
        #expect(fixture.line.count == 256 * 1024 + 2)
        let lineData = fixture.line
        let broker = try FakeBroker { _, connection in
            connection.startChunked()
            var offset = 0
            while offset < lineData.count {
                let end = Swift.min(offset + 32 * 1024, lineData.count)
                connection.sendChunk(Data(lineData[offset..<end]))
                offset = end
            }
            connection.endChunks()
        }
        defer { broker.stop() }

        let client = ControlSocketClient(socketPath: broker.socketPath)
        var events: [LoginEvent] = []
        do {
            for try await event in client.events(service: "health", attemptID: "attempt-1") {
                events.append(event)
            }
            Issue.record("expected oversized event error")
        } catch let error as ControlError {
            #expect(error == .invalidResponse("event line too long"))
        } catch {
            Issue.record("unexpected error")
        }
        #expect(events.isEmpty)
    }

    @Test func eventsRefusalIsReported() async throws {
        let broker = try FakeBroker { _, connection in
            connection.sendJSON(status: 400, reason: "Bad Request", body: #"{"error":"bad request query"}"#)
        }
        defer { broker.stop() }

        let client = ControlSocketClient(socketPath: broker.socketPath)
        do {
            for try await event in client.events(service: "health", attemptID: "attempt-1") {
                _ = event
                Issue.record("unexpected event")
            }
            Issue.record("expected refusal")
        } catch let error as ControlError {
            #expect(error == .refused(status: 400, message: "bad request query"))
        } catch {
            Issue.record("unexpected error")
        }
    }

    @Test func cancelLoginRoute() async throws {
        let broker = try FakeBroker { _, connection in
            connection.sendEmpty(status: 204)
        }
        defer { broker.stop() }

        let client = ControlSocketClient(socketPath: broker.socketPath)
        try await client.cancelLogin(service: "health", attemptID: "attempt-1")

        guard let request = broker.requests().first else {
            Issue.record("missing request")
            return
        }
        #expect(request.method == "DELETE")
        #expect(request.target == "/v1/login/health?attempt_id=attempt-1")
    }

    @Test func refusalCarriesStatusAndMessage() async throws {
        let broker = try FakeBroker { _, connection in
            connection.sendJSON(
                status: 409,
                reason: "Conflict",
                body: #"{"error":"the service is already connected"}"#
            )
        }
        defer { broker.stop() }

        let client = ControlSocketClient(socketPath: broker.socketPath)
        do {
            _ = try await client.beginLogin(service: "health", method: "smartid-qr")
            Issue.record("expected refusal")
        } catch let error as ControlError {
            #expect(error == .refused(status: 409, message: "the service is already connected"))
        } catch {
            Issue.record("unexpected error")
        }
    }

    @Test func brokerDownIsDistinctError() async throws {
        let path = "/tmp/tara-missing-\(UUID().uuidString.prefix(8))/control.sock"
        let client = ControlSocketClient(socketPath: path)
        do {
            _ = try await client.services()
            Issue.record("expected broker down")
        } catch let error as ControlError {
            #expect(error == .brokerNotRunning)
        } catch {
            Issue.record("unexpected error")
        }
    }

    @Test func aboutRoute() async throws {
        let body = #"{"version":"v1.2.3","latest":"v1.2.4","newer":true,"dashboard_url":"http://127.0.0.1:8788/","future":true}"#
        let broker = try FakeBroker { _, connection in
            connection.sendJSON(status: 200, body: body)
        }
        defer { broker.stop() }

        let client = ControlSocketClient(socketPath: broker.socketPath)
        guard let about = try await client.about() else {
            Issue.record("missing about answer")
            return
        }
        #expect(about.version == "v1.2.3")
        #expect(about.latest == "v1.2.4")
        #expect(about.newer == true)
        #expect(about.dashboardURL == "http://127.0.0.1:8788/")

        guard let request = broker.requests().first else {
            Issue.record("missing request")
            return
        }
        #expect(request.method == "GET")
        #expect(request.target == "/v1/about")
    }

    @Test func olderBrokerAboutIsNotAvailable() async throws {
        let broker = try FakeBroker { _, connection in
            connection.sendJSON(status: 404, reason: "Not Found", body: "404 page not found")
        }
        defer { broker.stop() }

        let client = ControlSocketClient(socketPath: broker.socketPath)
        let about = try await client.about()
        #expect(about == nil)
    }

    @Test func stalledServicesDeadlineTimesOutAndClosesSocket() async throws {
        let closed = TestFlag()
        let broker = try FakeBroker { _, connection in
            if connection.waitForPeerClose(timeout: 10.0) {
                closed.set()
            }
        }
        defer { broker.stop() }

        let client = ControlSocketClient(
            socketPath: broker.socketPath,
            requestTimeout: 0.1,
            loginTimeout: 1.0
        )
        do {
            _ = try await client.services()
            Issue.record("expected timeout")
        } catch let error as ControlError {
            #expect(error == .timedOut)
            #expect(error.localizedDescription == "The broker did not respond.")
        } catch {
            Issue.record("unexpected error")
        }

        let socketClosed = await waitFor { closed.isSet }
        #expect(socketClosed)
    }

    @Test func cancelLoginTimeoutUsesRequestDeadlineAndClosesSocket() async throws {
        let closed = TestFlag()
        let broker = try FakeBroker { _, connection in
            if connection.waitForPeerClose(timeout: 10.0) {
                closed.set()
            }
        }
        defer { broker.stop() }

        let client = ControlSocketClient(
            socketPath: broker.socketPath,
            requestTimeout: 0.1,
            loginTimeout: 1.0
        )
        do {
            try await client.cancelLogin(service: "health", attemptID: "attempt-1")
            Issue.record("expected timeout")
        } catch let error as ControlError {
            #expect(error == .timedOut)
        } catch {
            Issue.record("unexpected error")
        }

        let socketClosed = await waitFor { closed.isSet }
        #expect(socketClosed)
    }

    @Test func oversizedLoginPostTimesOutWhilePeerDoesNotRead() async throws {
        let peer = try SilentPeer()
        defer { peer.stop() }
        let client = ControlSocketClient(
            socketPath: peer.socketPath,
            requestTimeout: 0.2,
            loginTimeout: 0.2
        )
        let largeMethod = String(repeating: "a", count: 2 * 1024 * 1024)
        let outcome = await raceWithTimeout(seconds: 4.0) { () -> String in
            do {
                _ = try await client.beginLogin(
                    service: "health",
                    method: largeMethod,
                    binding: "govsso"
                )
                return "unexpected"
            } catch let error as ControlError {
                return error == .timedOut ? "timedOut" : "other"
            } catch {
                return "other"
            }
        }
        #expect(outcome == "timedOut")
        let accepted = await peer.waitForAccept()
        #expect(accepted)
        let closed = await peer.waitForPeerClose()
        #expect(closed)
    }

    @Test func refusedConnectionIsNotTimeout() async throws {
        let path = "/tmp/tara-refuse-\(UUID().uuidString.prefix(8))/control.sock"
        let refusing = try RefusingSocket(path: path)
        defer { refusing.stop() }

        let client = ControlSocketClient(
            socketPath: refusing.socketPath,
            requestTimeout: 0.2,
            loginTimeout: 1.0
        )
        do {
            _ = try await client.services()
            Issue.record("expected refused connection")
        } catch let error as ControlError {
            #expect(error == .brokerNotRunning)
        } catch {
            Issue.record("unexpected error")
        }
    }

    @Test func eventsOutliveRequestDeadline() async throws {
        let gate = Gate()
        let broker = try FakeBroker { _, connection in
            connection.startChunked()
            connection.sendChunk("{\"attempt_id\":\"attempt-1\",\"state\":\"pending\"}\n")
            _ = gate.wait(timeout: 10.0)
            connection.sendChunk("{\"attempt_id\":\"attempt-1\",\"state\":\"done\"}\n")
            connection.endChunks()
        }
        defer {
            gate.signal()
            broker.stop()
        }

        let client = ControlSocketClient(
            socketPath: broker.socketPath,
            requestTimeout: 0.05,
            loginTimeout: 0.05
        )
        var events: [LoginEvent] = []
        for try await event in client.events(service: "health", attemptID: "attempt-1") {
            events.append(event)
            if events.count == 1 {
                try? await Task.sleep(nanoseconds: 120_000_000)
                gate.signal()
            }
        }

        #expect(events.map(\.state) == ["pending", "done"])
    }

    @Test func eventsCancellationClosesSocket() async throws {
        let firstSeen = TestFlag()
        let closed = TestFlag()
        let broker = try FakeBroker { _, connection in
            connection.startChunked()
            connection.sendChunk("{\"attempt_id\":\"attempt-1\",\"state\":\"pending\"}\n")
            if connection.waitForPeerClose(timeout: 10.0) {
                closed.set()
            }
        }
        defer { broker.stop() }

        let client = ControlSocketClient(socketPath: broker.socketPath)
        let consuming = Task {
            do {
                for try await event in client.events(service: "health", attemptID: "attempt-1") {
                    if event.state == "pending" {
                        firstSeen.set()
                    }
                }
            } catch {
            }
        }

        let seen = await waitFor { firstSeen.isSet }
        #expect(seen)
        consuming.cancel()
        let socketClosed = await waitFor { closed.isSet }
        #expect(socketClosed)
        await consuming.value
    }
}

private func qrEventLine(jsonBytes: Int) -> (line: Data, padding: String) {
    let head = "{\"attempt_id\":\"attempt-1\",\"state\":\"pending\",\"surface\":\"qr-png\",\"qr_png\":\""
    let tail = "\"}"
    let paddingCount = jsonBytes - head.utf8.count - tail.utf8.count
    let padding = String(repeating: "A", count: paddingCount)
    let json = head + padding + tail
    let line = Data((json + "\n").utf8)
    return (line, padding)
}
