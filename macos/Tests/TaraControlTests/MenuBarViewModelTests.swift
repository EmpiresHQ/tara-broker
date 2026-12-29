import Foundation
import Testing
@testable import TaraControl

@Suite("Menu bar view model")
struct MenuBarViewModelTests {
    @Test func openDashboardAndLoginDetailsUseAboutURL() async throws {
        let services = [
            makeService(
                service: "health",
                title: "Terviseportaal",
                state: "connected",
                expiresAt: "2026-12-15T18:40:00Z"
            ),
        ]
        let client = FakeAppBroker(
            services: { services },
            about: {
                makeAbout(latest: "v1.0.0", newer: false, dashboardURL: "http://127.0.0.1:8788/")
            }
        )
        let opener = FakeURLOpener()
        let model = MenuBarViewModel(
            client: client,
            opener: opener,
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false }
        )

        await model.refreshStatus()
        #expect(model.brokerRunning)
        #expect(model.iconState == .allFine)

        model.openDashboard()
        model.openLoginDetails()
        #expect(opener.opened == [
            URL(string: "http://127.0.0.1:8788/")!,
            URL(string: "http://127.0.0.1:8788/login-details")!,
        ])
    }

    @Test func openDashboardFallsBackToAddressesFile() async throws {
        let directory = makeStateDirectory()
        defer { try? FileManager.default.removeItem(at: directory) }
        writeAddresses(to: directory, dashboardAddr: "127.0.0.1:9999")

        let client = FakeAppBroker(
            services: { [] },
            about: { nil }
        )
        let opener = FakeURLOpener()
        let model = MenuBarViewModel(
            client: client,
            opener: opener,
            processRunner: FakeProcessRunner(),
            stateDirectory: directory,
            fileExists: { _ in false }
        )

        await model.refreshStatus()
        model.openDashboard()
        #expect(opener.opened == [URL(string: "http://127.0.0.1:9999/")!])
    }

    @Test func loginByQRRedrawsAndTurnsRowGreen() async throws {
        let url = "smart-id://example.invalid/one"
        let box = ServiceListBox([
            makeService(
                service: "health",
                title: "Terviseportaal",
                state: "not_connected",
                reason: "expired",
                offers: [makeOffer(method: "smartid-qr", surface: "qr-link")]
            ),
        ])
        let feed = EventFeed()
        let client = FakeAppBroker(
            services: { box.services() },
            begin: { _, _, _ in "attempt-qr" },
            events: { _, _ in feed.stream }
        )
        let model = MenuBarViewModel(
            client: client,
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false }
        )

        await model.refreshStatus()
        #expect(model.rows.first?.kind == .loginEnded)
        guard let row = model.rows.first else {
            Issue.record("missing row")
            return
        }
        model.startLogin(row)
        var ready = await waitFor {
            client.begins == [BeginCall(service: "health", method: "smartid-qr", binding: "govsso")]
        }
        #expect(ready)
        ready = await waitFor { model.login.attemptID == "attempt-qr" && model.login.phase == .pending }
        #expect(ready)

        feed.send(makeEvent(
            attemptID: "attempt-qr",
            state: "pending",
            surface: "qr-link",
            deviceLink: url
        ))
        ready = await waitFor { model.login.prompt == .qrLink(url) }
        #expect(ready)

        feed.send(makeEvent(
            attemptID: "attempt-qr",
            state: "pending",
            surface: "qr-png",
            qrPNG: "AAECAw=="
        ))
        ready = await waitFor { model.login.prompt == .qrPNG("AAECAw==") }
        #expect(ready)

        box.set([
            makeService(
                service: "health",
                title: "Terviseportaal",
                state: "connected",
                expiresAt: "2026-12-15T18:40:00Z"
            ),
        ])
        feed.send(makeEvent(attemptID: "attempt-qr", state: "done", surface: "qr-link"))
        ready = await waitFor {
            model.login.phase == .done && model.rows.first?.kind == .connected
        }
        #expect(ready)
        #expect(model.rows.first?.kind == .connected)
        #expect(model.rows.first?.text.hasPrefix("connected") == true)
        #expect(model.login.prompt == nil)
        feed.finish()
    }

    @Test func loginByCodeShowsComparisonCode() async throws {
        let feed = EventFeed()
        let client = FakeAppBroker(
            services: {
                [
                    makeService(
                        service: "perearst24",
                        title: "Perearst24",
                        state: "not_connected",
                        reason: "never",
                        offers: [
                            makeOffer(
                                binding: "native",
                                provider: "perearst24",
                                method: "smartid-code",
                                input: "code",
                                surface: "compare"
                            ),
                        ]
                    ),
                ]
            },
            begin: { _, _, _ in "attempt-code" },
            events: { _, _ in feed.stream }
        )
        let model = MenuBarViewModel(
            client: client,
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false }
        )

        await model.refreshStatus()
        guard let row = model.rows.first else {
            Issue.record("missing row")
            return
        }
        model.startLogin(row)
        var ready = await waitFor {
            client.begins == [BeginCall(service: "perearst24", method: "smartid-code", binding: "native")]
        }
        #expect(ready)
        ready = await waitFor { model.login.attemptID == "attempt-code" }
        #expect(ready)

        feed.send(makeEvent(
            attemptID: "attempt-code",
            state: "pending",
            surface: "compare",
            controlCode: "0421"
        ))
        ready = await waitFor { model.login.prompt == .compare("0421") }
        #expect(ready)
        feed.finish()
    }

    @Test func closePanelCancelsAttemptAndClearsPrompt() async throws {
        let feed = EventFeed()
        let client = FakeAppBroker(
            begin: { _, _, _ in "attempt-close" },
            events: { _, _ in feed.stream }
        )
        let model = MenuBarViewModel(
            client: client,
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false }
        )

        model.startLogin(service: "health", method: "smartid-qr", binding: "govsso")
        var ready = await waitFor { model.login.attemptID == "attempt-close" }
        #expect(ready)
        feed.send(makeEvent(
            attemptID: "attempt-close",
            state: "pending",
            surface: "qr-link",
            deviceLink: "SECRET-CLOSE"
        ))
        ready = await waitFor { model.login.prompt == .qrLink("SECRET-CLOSE") }
        #expect(ready)

        model.closePanel()
        #expect(model.login == .idle)
        ready = await waitFor {
            client.cancels == [CancelCall(service: "health", attemptID: "attempt-close")]
        }
        #expect(ready)
        feed.finish()
    }

    @Test func quitBeforePostReplyClearsViewAndDeletesAfterAttemptID() async throws {
        let postGate = Gate()
        let postHeld = TestFlag()
        let order = OperationLog()
        let broker = try FakeBroker(concurrentConnections: true) { request, connection in
            switch (request.method, request.target) {
            case ("POST", "/v1/login/health"):
                order.record("post-held")
                postHeld.set()
                _ = postGate.wait(timeout: 10.0)
                order.record("post-unblocked")
                connection.sendJSON(status: 202, reason: "Accepted", body: #"{"attempt_id":"attempt-before"}"#)
            case ("DELETE", "/v1/login/health?attempt_id=attempt-before"):
                order.record("delete-received")
                connection.sendEmpty(status: 204)
            default:
                connection.sendJSON(status: 404, reason: "Not Found", body: #"{"error":"unexpected"}"#)
            }
        }
        defer {
            postGate.signal()
            broker.stop()
        }
        let client = ControlSocketClient(
            socketPath: broker.socketPath,
            requestTimeout: 30.0,
            loginTimeout: 30.0
        )
        let model = MenuBarViewModel(
            client: client,
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false }
        )

        model.startLogin(service: "health", method: "smartid-qr", binding: "govsso")
        var ready = await waitFor {
            postHeld.isSet && broker.requests().contains {
                $0.method == "POST" && $0.target == "/v1/login/health"
            }
        }
        #expect(ready)

        let needsWait = model.beginQuit()
        #expect(needsWait)
        #expect(model.login == .idle)
        #expect(!broker.requests().contains { $0.method == "DELETE" })

        let finishStarted = TestFlag()
        let finish = Task {
            finishStarted.set()
            await model.finishQuit(timeout: 30.0)
            order.record("quit-finished")
        }
        ready = await waitFor { finishStarted.isSet }
        #expect(ready)
        await Task.yield()
        #expect(!order.snapshot.contains("quit-finished"))
        #expect(!broker.requests().contains { $0.method == "DELETE" })

        order.record("release")
        postGate.signal()
        ready = await waitFor {
            order.snapshot.contains("delete-received") && broker.requests().contains(where: {
                $0.method == "DELETE" && $0.target == "/v1/login/health?attempt_id=attempt-before"
            })
        }
        #expect(ready)
        await finish.value

        let entries = order.snapshot
        if let held = entries.firstIndex(of: "post-held"),
           let release = entries.firstIndex(of: "release"),
           let unblocked = entries.firstIndex(of: "post-unblocked"),
           let deleted = entries.firstIndex(of: "delete-received"),
           let finished = entries.firstIndex(of: "quit-finished") {
            #expect(held < release)
            #expect(release < unblocked)
            #expect(unblocked < deleted)
            #expect(deleted < finished)
        } else {
            Issue.record("missing operation order entries: \(entries)")
        }
    }

    @Test func quitAfterPostReplyClearsSecretAndDeletesAttempt() async throws {
        let feed = EventFeed()
        let client = FakeAppBroker(
            begin: { _, _, _ in "attempt-after" },
            events: { _, _ in feed.stream }
        )
        let model = MenuBarViewModel(
            client: client,
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false }
        )

        model.startLogin(service: "health", method: "smartid-qr", binding: "govsso")
        var ready = await waitFor { model.login.attemptID == "attempt-after" }
        #expect(ready)
        feed.send(makeEvent(
            attemptID: "attempt-after",
            state: "pending",
            surface: "compare",
            controlCode: "4321"
        ))
        ready = await waitFor { model.login.prompt == .compare("4321") }
        #expect(ready)

        let needsWait = model.beginQuit()
        #expect(needsWait)
        #expect(model.login == .idle)
        ready = await waitFor {
            client.cancels == [CancelCall(service: "health", attemptID: "attempt-after")]
        }
        #expect(ready)
        await model.finishQuit(timeout: 30.0)
        feed.finish()
    }

    @Test func finishQuitReturnsAfterTimeoutWhenPostNeverAnswers() async throws {
        let gate = AsyncGate()
        defer { gate.open() }
        let client = FakeAppBroker(
            begin: { _, _, _ in
                await gate.wait()
                return "attempt-post-timeout"
            }
        )
        let model = MenuBarViewModel(
            client: client,
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false }
        )

        model.startLogin(service: "health", method: "smartid-qr", binding: "govsso")
        var ready = await waitFor { client.begins.count == 1 }
        #expect(ready)
        #expect(model.beginQuit())
        #expect(model.login == .idle)

        let flag = FlagBox()
        let start = Date()
        let finish = Task {
            await model.finishQuit(timeout: 0.12)
            flag.set()
        }
        let finished = await waitFor(timeout: 10.0) { flag.isSet }
        let elapsed = Date().timeIntervalSince(start)
        #expect(finished)
        #expect(elapsed >= 0.08)
        #expect(elapsed < 10.0)
        gate.open()
        await finish.value
    }

    @Test func finishQuitReturnsAfterTimeoutWhenDeleteNeverAnswers() async throws {
        let gate = AsyncGate()
        defer { gate.open() }
        let feed = EventFeed()
        defer { feed.finish() }
        let client = FakeAppBroker(
            begin: { _, _, _ in "attempt-delete-timeout" },
            events: { _, _ in feed.stream },
            cancel: { _, _ in
                await gate.wait()
            }
        )
        let model = MenuBarViewModel(
            client: client,
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false }
        )

        model.startLogin(service: "health", method: "smartid-qr", binding: "govsso")
        var ready = await waitFor { model.login.attemptID == "attempt-delete-timeout" }
        #expect(ready)
        #expect(model.beginQuit())
        #expect(model.login == .idle)
        ready = await waitFor { client.cancels.count == 1 }
        #expect(ready)

        let flag = FlagBox()
        let start = Date()
        let finish = Task {
            await model.finishQuit(timeout: 0.12)
            flag.set()
        }
        let finished = await waitFor(timeout: 10.0) { flag.isSet }
        let elapsed = Date().timeIntervalSince(start)
        #expect(finished)
        #expect(elapsed >= 0.08)
        #expect(elapsed < 10.0)
        gate.open()
        await finish.value
    }

    @Test func cancelThenQuitWaitsForPendingPostAndDeletes() async throws {
        let postGate = Gate()
        let postHeld = TestFlag()
        let order = OperationLog()
        let broker = try FakeBroker(concurrentConnections: true) { request, connection in
            switch (request.method, request.target) {
            case ("POST", "/v1/login/health"):
                order.record("post-held")
                postHeld.set()
                _ = postGate.wait(timeout: 10.0)
                order.record("post-unblocked")
                connection.sendJSON(
                    status: 202,
                    reason: "Accepted",
                    body: #"{"attempt_id":"attempt-cancel-quit"}"#
                )
            case ("DELETE", "/v1/login/health?attempt_id=attempt-cancel-quit"):
                order.record("delete-received")
                connection.sendEmpty(status: 204)
            default:
                connection.sendJSON(status: 404, reason: "Not Found", body: #"{"error":"unexpected"}"#)
            }
        }
        defer {
            postGate.signal()
            broker.stop()
        }
        let client = ControlSocketClient(
            socketPath: broker.socketPath,
            requestTimeout: 30.0,
            loginTimeout: 30.0
        )
        let model = MenuBarViewModel(
            client: client,
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false }
        )

        model.startLogin(service: "health", method: "smartid-qr", binding: "govsso")
        var ready = await waitFor {
            postHeld.isSet && broker.requests().contains {
                $0.method == "POST" && $0.target == "/v1/login/health"
            }
        }
        #expect(ready)

        model.cancelLogin()
        #expect(model.login == .idle)
        #expect(!broker.requests().contains { $0.method == "DELETE" })
        #expect(model.beginQuit())
        #expect(!broker.requests().contains { $0.method == "DELETE" })

        let finishStarted = TestFlag()
        let finish = Task {
            finishStarted.set()
            await model.finishQuit(timeout: 30.0)
            order.record("quit-finished")
        }
        ready = await waitFor { finishStarted.isSet }
        #expect(ready)
        await Task.yield()
        #expect(!order.snapshot.contains("quit-finished"))
        #expect(!broker.requests().contains { $0.method == "DELETE" })

        order.record("release")
        postGate.signal()
        ready = await waitFor {
            order.snapshot.contains("delete-received") && broker.requests().contains(where: {
                $0.method == "DELETE" && $0.target == "/v1/login/health?attempt_id=attempt-cancel-quit"
            })
        }
        #expect(ready)
        await finish.value
        #expect(!model.beginQuit())

        let entries = order.snapshot
        if let held = entries.firstIndex(of: "post-held"),
           let release = entries.firstIndex(of: "release"),
           let unblocked = entries.firstIndex(of: "post-unblocked"),
           let deleted = entries.firstIndex(of: "delete-received"),
           let finished = entries.firstIndex(of: "quit-finished") {
            #expect(held < release)
            #expect(release < unblocked)
            #expect(unblocked < deleted)
            #expect(deleted < finished)
        } else {
            Issue.record("missing operation order entries: \(entries)")
        }
    }

    @Test func cancelThenQuitWaitsForPendingDelete() async throws {
        let gate = AsyncGate()
        defer { gate.open() }
        let deleteEntered = TestFlag()
        let feed = EventFeed()
        defer { feed.finish() }
        let client = FakeAppBroker(
            begin: { _, _, _ in "attempt-cancel-delete" },
            events: { _, _ in feed.stream },
            cancel: { _, _ in
                deleteEntered.set()
                await gate.wait()
            }
        )
        let model = MenuBarViewModel(
            client: client,
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false }
        )

        model.startLogin(service: "health", method: "smartid-qr", binding: "govsso")
        var ready = await waitFor { model.login.attemptID == "attempt-cancel-delete" }
        #expect(ready)

        model.cancelLogin()
        #expect(model.login == .idle)
        ready = await waitFor { client.cancels.count == 1 && deleteEntered.isSet }
        #expect(ready)
        #expect(model.beginQuit())

        let order = OperationLog()
        let finishStarted = TestFlag()
        let finish = Task {
            finishStarted.set()
            await model.finishQuit(timeout: 30.0)
            order.record("quit-finished")
        }
        ready = await waitFor { finishStarted.isSet }
        #expect(ready)
        await Task.yield()
        #expect(!order.snapshot.contains("quit-finished"))

        order.record("release")
        gate.open()
        await finish.value
        let entries = order.snapshot
        if let release = entries.firstIndex(of: "release"),
           let finished = entries.firstIndex(of: "quit-finished") {
            #expect(release < finished)
        } else {
            Issue.record("missing operation order entries: \(entries)")
        }
        #expect(!model.beginQuit())
    }

    @Test func loginPostTimeoutSaysBrokerDidNotRespondMayHaveStartedAndRefreshes() async throws {
        let closed = FlagBox()
        let servicesBody = #"[{"service":"health","title":"Terviseportaal","state":"connected","expires_at":"2026-12-15T18:40:00Z","last_error":"","reason":"","offers":[]}]"#
        let aboutBody = #"{"version":"v1.0.0","latest":"v1.0.0","newer":false,"dashboard_url":"http://127.0.0.1:8788/"}"#
        let broker = try FakeBroker { request, connection in
            switch (request.method, request.target) {
            case ("GET", "/v1/services"):
                connection.sendJSON(status: 200, body: servicesBody)
            case ("GET", "/v1/about"):
                connection.sendJSON(status: 200, body: aboutBody)
            case ("POST", "/v1/login/health"):
                if connection.waitForPeerClose(timeout: 10.0) {
                    closed.set()
                }
            default:
                connection.sendJSON(status: 404, reason: "Not Found", body: #"{"error":"unexpected"}"#)
            }
        }
        defer { broker.stop() }
        let client = ControlSocketClient(
            socketPath: broker.socketPath,
            requestTimeout: 1.0,
            loginTimeout: 0.05
        )
        let model = MenuBarViewModel(
            client: client,
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false }
        )

        await model.refreshStatus()
        #expect(model.brokerRunning)
        model.startLogin(service: "health", method: "smartid-qr", binding: "govsso")
        var ready = await waitFor {
            model.login.phase == .failed("The broker did not respond. The login may have started.")
        }
        #expect(ready)
        #expect(model.login.attemptID == nil)
        #expect(model.login.prompt == nil)
        ready = await waitFor { closed.isSet }
        #expect(ready)
        ready = await waitFor {
            broker.requests().filter { $0.method == "GET" && $0.target == "/v1/services" }.count >= 2
        }
        #expect(ready)

        let requests = broker.requests()
        #expect(requests.filter { $0.method == "POST" }.count == 1)
        #expect(!requests.contains { $0.method == "DELETE" })
        #expect(!requests.contains { $0.target.contains("/events") })
    }

    @Test func loginPostClosedReplySaysBrokerDidNotRespondMayHaveStartedAndRefreshes() async throws {
        let servicesBody = #"[{"service":"health","title":"Terviseportaal","state":"connected","expires_at":"2026-12-15T18:40:00Z","last_error":"","reason":"","offers":[]}]"#
        let aboutBody = #"{"version":"v1.0.0","latest":"v1.0.0","newer":false,"dashboard_url":"http://127.0.0.1:8788/"}"#
        let broker = try FakeBroker { request, connection in
            switch (request.method, request.target) {
            case ("GET", "/v1/services"):
                connection.sendJSON(status: 200, body: servicesBody)
            case ("GET", "/v1/about"):
                connection.sendJSON(status: 200, body: aboutBody)
            case ("POST", "/v1/login/health"):
                return
            default:
                connection.sendJSON(status: 404, reason: "Not Found", body: #"{"error":"unexpected"}"#)
            }
        }
        defer { broker.stop() }
        let client = ControlSocketClient(
            socketPath: broker.socketPath,
            requestTimeout: 1.0,
            loginTimeout: 2.0
        )
        let model = MenuBarViewModel(
            client: client,
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false }
        )

        await model.refreshStatus()
        #expect(model.brokerRunning)
        model.startLogin(service: "health", method: "smartid-qr", binding: "govsso")
        var ready = await waitFor {
            model.login.phase == .failed("The broker did not respond. The login may have started.")
        }
        #expect(ready)
        #expect(model.login.attemptID == nil)
        #expect(model.login.prompt == nil)
        ready = await waitFor {
            broker.requests().filter { $0.method == "GET" && $0.target == "/v1/services" }.count >= 2
        }
        #expect(ready)

        let requests = broker.requests()
        #expect(requests.filter { $0.method == "POST" }.count == 1)
        #expect(!requests.contains { $0.method == "DELETE" })
        #expect(!requests.contains { $0.target.contains("/events") })
    }

    @Test func lateLoginIDBeforeDeadlineAfterCloseDeletesScopedAttempt() async throws {
        let gate = Gate()
        let postHeld = TestFlag()
        let order = OperationLog()
        let broker = try FakeBroker(concurrentConnections: true) { request, connection in
            switch (request.method, request.target) {
            case ("POST", "/v1/login/health"):
                order.record("post-held")
                postHeld.set()
                _ = gate.wait(timeout: 10.0)
                order.record("post-unblocked")
                connection.sendJSON(
                    status: 202,
                    reason: "Accepted",
                    body: #"{"attempt_id":"attempt-late"}"#
                )
            case ("DELETE", "/v1/login/health?attempt_id=attempt-late"):
                order.record("delete-received")
                connection.sendEmpty(status: 204)
            default:
                connection.sendJSON(status: 404, reason: "Not Found", body: #"{"error":"unexpected"}"#)
            }
        }
        defer {
            gate.signal()
            broker.stop()
        }
        let client = ControlSocketClient(
            socketPath: broker.socketPath,
            requestTimeout: 30.0,
            loginTimeout: 30.0
        )
        let model = MenuBarViewModel(
            client: client,
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false }
        )

        model.startLogin(service: "health", method: "smartid-qr", binding: "govsso")
        var ready = await waitFor {
            postHeld.isSet && broker.requests().contains {
                $0.method == "POST" && $0.target == "/v1/login/health"
            }
        }
        #expect(ready)
        model.closePanel()
        #expect(model.login == .idle)
        order.record("close-panel")
        await Task.yield()
        #expect(!broker.requests().contains { $0.method == "DELETE" })

        order.record("release")
        gate.signal()
        ready = await waitFor {
            order.snapshot.contains("delete-received") && broker.requests().contains(where: {
                $0.method == "DELETE" && $0.target == "/v1/login/health?attempt_id=attempt-late"
            })
        }
        #expect(ready)
        #expect(model.login == .idle)
        #expect(!broker.requests().contains { $0.target.contains("/events") })

        let entries = order.snapshot
        if let held = entries.firstIndex(of: "post-held"),
           let close = entries.firstIndex(of: "close-panel"),
           let release = entries.firstIndex(of: "release"),
           let unblocked = entries.firstIndex(of: "post-unblocked"),
           let deleted = entries.firstIndex(of: "delete-received") {
            #expect(held < close)
            #expect(close < release)
            #expect(release < unblocked)
            #expect(unblocked < deleted)
        } else {
            Issue.record("missing operation order entries: \(entries)")
        }
    }

    @Test func failureRefreshRestoresLoginPromptly() async throws {
        let box = ServiceListBox([
            makeService(
                service: "health",
                title: "Terviseportaal",
                state: "not_connected",
                reason: "expired",
                offers: [makeOffer(method: "smartid-qr", surface: "qr-link")]
            ),
        ])
        let feed = EventFeed()
        defer { feed.finish() }
        let client = FakeAppBroker(
            services: { box.services() },
            begin: { _, _, _ in "attempt-refresh-fail" },
            events: { _, _ in feed.stream }
        )
        let model = MenuBarViewModel(
            client: client,
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            pollInterval: 3600,
            fileExists: { _ in false }
        )

        await model.refreshStatus()
        model.startLogin(service: "health", method: "smartid-qr", binding: "govsso")
        var ready = await waitFor { model.login.attemptID == "attempt-refresh-fail" }
        #expect(ready)

        box.set([
            makeService(
                service: "health",
                title: "Terviseportaal",
                state: "logging_in"
            ),
        ])
        await model.refreshStatus()
        #expect(model.rows.first?.kind == .loggingIn)
        #expect(model.rows.first?.action == ServiceRowAction.none)

        box.set([
            makeService(
                service: "health",
                title: "Terviseportaal",
                state: "not_connected",
                reason: "expired",
                offers: [makeOffer(method: "smartid-qr", surface: "qr-link")]
            ),
        ])
        feed.send(makeEvent(
            attemptID: "attempt-refresh-fail",
            state: "failed",
            error: "The confirmation code was wrong"
        ))
        ready = await waitFor {
            model.login.phase == .failed("The confirmation code was wrong") &&
                model.rows.first?.kind == .loginEnded &&
                model.rows.first?.action == .login(method: "smartid-qr", binding: "govsso")
        }
        #expect(ready)
    }

    @Test func cancelRefreshRestoresLoginPromptly() async throws {
        let gate = AsyncGate()
        defer { gate.open() }
        let box = ServiceListBox([
            makeService(
                service: "health",
                title: "Terviseportaal",
                state: "not_connected",
                reason: "expired",
                offers: [makeOffer(method: "smartid-qr", surface: "qr-link")]
            ),
        ])
        let feed = EventFeed()
        defer { feed.finish() }
        let client = FakeAppBroker(
            services: { box.services() },
            begin: { _, _, _ in "attempt-refresh-cancel" },
            events: { _, _ in feed.stream },
            cancel: { _, _ in
                await gate.wait()
            }
        )
        let model = MenuBarViewModel(
            client: client,
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            pollInterval: 3600,
            fileExists: { _ in false }
        )

        await model.refreshStatus()
        model.startLogin(service: "health", method: "smartid-qr", binding: "govsso")
        var ready = await waitFor { model.login.attemptID == "attempt-refresh-cancel" }
        #expect(ready)

        box.set([
            makeService(
                service: "health",
                title: "Terviseportaal",
                state: "logging_in"
            ),
        ])
        await model.refreshStatus()
        #expect(model.rows.first?.kind == .loggingIn)
        #expect(model.rows.first?.action == ServiceRowAction.none)

        box.set([
            makeService(
                service: "health",
                title: "Terviseportaal",
                state: "not_connected",
                reason: "expired",
                offers: [makeOffer(method: "smartid-qr", surface: "qr-link")]
            ),
        ])
        model.cancelLogin()
        ready = await waitFor { client.cancels.count == 1 }
        #expect(ready)
        #expect(model.rows.first?.kind == .loggingIn)

        gate.open()
        ready = await waitFor {
            model.rows.first?.kind == .loginEnded &&
                model.rows.first?.action == .login(method: "smartid-qr", binding: "govsso")
        }
        #expect(ready)
    }

    @Test func olderRefreshDoesNotReplacePostLoginRows() async throws {
        let release = AsyncGate()
        defer { release.open() }
        let entered = FlagBox()
        let aboutCalls = CounterBox()
        let box = ServiceListBox([])
        let feed = EventFeed()
        defer { feed.finish() }
        let client = FakeAppBroker(
            services: { box.services() },
            about: {
                let call = aboutCalls.increment()
                if call == 1 {
                    entered.set()
                    await release.wait()
                }
                return nil
            },
            begin: { _, _, _ in "attempt-refresh-race" },
            events: { _, _ in feed.stream }
        )
        let model = MenuBarViewModel(
            client: client,
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            pollInterval: 3600,
            fileExists: { _ in false }
        )

        model.startLogin(service: "health", method: "smartid-qr", binding: "govsso")
        var ready = await waitFor { model.login.attemptID == "attempt-refresh-race" }
        #expect(ready)

        box.set([
            makeService(
                service: "health",
                title: "Terviseportaal",
                state: "logging_in"
            ),
        ])
        let older = Task {
            await model.refreshStatus()
        }
        ready = await waitFor { entered.isSet }
        #expect(ready)

        box.set([
            makeService(
                service: "health",
                title: "Terviseportaal",
                state: "connected",
                expiresAt: "2026-12-15T18:40:00Z"
            ),
        ])
        feed.send(makeEvent(
            attemptID: "attempt-refresh-race",
            state: "done",
            surface: "qr-link"
        ))
        ready = await waitFor {
            model.login.phase == .done && model.rows.first?.kind == .connected
        }
        #expect(ready)

        release.open()
        await older.value
        #expect(model.rows.first?.kind == .connected)
        #expect(model.brokerRunning)
    }

    @Test func olderRefreshErrorDoesNotReplaceNewerSuccess() async throws {
        let release = AsyncGate()
        defer { release.open() }
        let entered = FlagBox()
        let calls = CounterBox()
        let client = FakeAppBroker(
            services: {
                let call = calls.increment()
                if call == 1 {
                    entered.set()
                    await release.wait()
                    throw ControlError.brokerNotRunning
                }
                return [
                    makeService(
                        service: "health",
                        title: "Terviseportaal",
                        state: "connected",
                        expiresAt: "2026-12-15T18:40:00Z"
                    ),
                ]
            }
        )
        let model = MenuBarViewModel(
            client: client,
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            pollInterval: 3600,
            fileExists: { _ in false }
        )

        let older = Task {
            await model.refreshStatus()
        }
        var ready = await waitFor { entered.isSet }
        #expect(ready)

        await model.refreshStatus()
        #expect(model.brokerRunning)
        #expect(model.rows.first?.kind == .connected)

        release.open()
        await older.value
        #expect(model.brokerRunning)
        #expect(model.rows.first?.kind == .connected)
    }

    @Test func olderBrokerReplacesCachedAboutURL() async throws {
        let directory = makeStateDirectory()
        defer { try? FileManager.default.removeItem(at: directory) }
        writeAddresses(to: directory, dashboardAddr: "127.0.0.1:9999")
        let aboutBox = AboutBox(
            makeAbout(latest: "v1.0.0", newer: false, dashboardURL: "http://127.0.0.1:8788/")
        )
        let client = FakeAppBroker(
            services: { [] },
            about: { aboutBox.value }
        )
        let opener = FakeURLOpener()
        let model = MenuBarViewModel(
            client: client,
            opener: opener,
            processRunner: FakeProcessRunner(),
            stateDirectory: directory,
            fileExists: { _ in false }
        )

        await model.refreshStatus()
        model.openDashboard()
        #expect(opener.opened.last == URL(string: "http://127.0.0.1:8788/"))

        aboutBox.value = nil
        await model.refreshStatus()
        model.openDashboard()
        model.openLoginDetails()
        #expect(opener.opened.last == URL(string: "http://127.0.0.1:9999/login-details"))
        #expect(opener.opened.contains(URL(string: "http://127.0.0.1:9999/")!))
    }

    @Test func refusalShowsBrokerMessageAndLoginDetails() async throws {
        let client = FakeAppBroker(
            services: { [] },
            about: {
                makeAbout(latest: "v1.0.0", newer: false, dashboardURL: "http://127.0.0.1:8788/")
            },
            begin: { _, _, _ in
                throw ControlError.refused(status: 409, message: "the service is already connected")
            }
        )
        let opener = FakeURLOpener()
        let model = MenuBarViewModel(
            client: client,
            opener: opener,
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false }
        )

        await model.refreshStatus()
        model.startLogin(service: "health", method: "smartid-qr", binding: "govsso")
        let ready = await waitFor {
            model.login.phase == .failed("the service is already connected")
        }
        #expect(ready)
        #expect(model.login.prompt == nil)
        #expect(model.loginDetailsURL == URL(string: "http://127.0.0.1:8788/login-details"))
        model.openLoginDetails()
        #expect(opener.opened == [URL(string: "http://127.0.0.1:8788/login-details")!])
    }

    @Test func unsupportedSurfaceOffersDashboard() async throws {
        let feed = EventFeed()
        let client = FakeAppBroker(
            services: { [] },
            about: {
                makeAbout(latest: "v1.0.0", newer: false, dashboardURL: "http://127.0.0.1:8788/")
            },
            begin: { _, _, _ in "attempt-widget" },
            events: { _, _ in feed.stream }
        )
        let opener = FakeURLOpener()
        let model = MenuBarViewModel(
            client: client,
            opener: opener,
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false }
        )

        await model.refreshStatus()
        model.startLogin(service: "health", method: "smartid-qr", binding: "govsso")
        var ready = await waitFor { model.login.attemptID == "attempt-widget" }
        #expect(ready)
        feed.send(makeEvent(attemptID: "attempt-widget", state: "pending", surface: "widget"))
        ready = await waitFor { model.login.prompt == .openDashboard }
        #expect(ready)
        model.openDashboard()
        #expect(opener.opened == [URL(string: "http://127.0.0.1:8788/")!])
        feed.finish()
    }

    @Test func brokerDownShowsMessageAndUsesAddressesFile() async throws {
        let directory = makeStateDirectory()
        defer { try? FileManager.default.removeItem(at: directory) }
        writeAddresses(to: directory, dashboardAddr: "127.0.0.1:9998")

        let client = FakeAppBroker(
            services: { throw ControlError.brokerNotRunning }
        )
        let opener = FakeURLOpener()
        let model = MenuBarViewModel(
            client: client,
            opener: opener,
            processRunner: FakeProcessRunner(),
            stateDirectory: directory,
            fileExists: { _ in false }
        )

        await model.refreshStatus()
        #expect(!model.brokerRunning)
        #expect(model.rows.isEmpty)
        #expect(model.iconState == .brokerDown)
        #expect(model.statusMessage == "The broker is not running.")
        model.openDashboard()
        #expect(opener.opened == [URL(string: "http://127.0.0.1:9998/")!])
    }

    @Test func restartBrokerUsesHomebrewInPath() async throws {
        let runner = FakeProcessRunner { _, _, _ in
            ProcessResult(exitCode: 0)
        }
        let client = FakeAppBroker(services: { [] })
        let model = MenuBarViewModel(
            client: client,
            opener: FakeURLOpener(),
            processRunner: runner,
            stateDirectory: makeStateDirectory(),
            fileExists: { $0 == "/opt/homebrew/bin/brew" }
        )

        await model.restartBroker()
        #expect(model.restartError == nil)
        #expect(runner.calls == [
            ProcessCall(
                executable: "/opt/homebrew/bin/brew",
                arguments: ["services", "restart", "tara-broker"],
                environment: ["PATH": "/opt/homebrew/bin:/usr/bin:/bin"]
            ),
        ])
        #expect(client.servicesCalls == 1)

        let fallbackRunner = FakeProcessRunner { _, _, _ in
            ProcessResult(exitCode: 0)
        }
        let fallbackModel = MenuBarViewModel(
            client: FakeAppBroker(services: { [] }),
            opener: FakeURLOpener(),
            processRunner: fallbackRunner,
            stateDirectory: makeStateDirectory(),
            fileExists: { $0 == "/usr/local/bin/brew" }
        )
        await fallbackModel.restartBroker()
        #expect(fallbackRunner.calls == [
            ProcessCall(
                executable: "/usr/local/bin/brew",
                arguments: ["services", "restart", "tara-broker"],
                environment: ["PATH": "/usr/local/bin:/usr/bin:/bin"]
            ),
        ])
    }

    @Test func restartBrokerFailureIsPlainWords() async throws {
        let runner = FakeProcessRunner { _, _, _ in
            ProcessResult(exitCode: 1, errorOutput: "Error: service not found\n")
        }
        let model = MenuBarViewModel(
            client: FakeAppBroker(services: { [] }),
            opener: FakeURLOpener(),
            processRunner: runner,
            stateDirectory: makeStateDirectory(),
            fileExists: { $0 == "/opt/homebrew/bin/brew" }
        )
        await model.restartBroker()
        #expect(model.restartError == "Could not restart the broker: Error: service not found")

        let missingModel = MenuBarViewModel(
            client: FakeAppBroker(services: { [] }),
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false }
        )
        await missingModel.restartBroker()
        #expect(missingModel.restartError == "Homebrew was not found, so the broker could not be restarted.")
    }

    @Test func endedLoginsNotifyOnceAndClickOpensWindowOnly() async throws {
        let services = [
            makeService(
                service: "health",
                title: "Terviseportaal",
                state: "not_connected",
                reason: "expired",
                offers: [makeOffer(method: "smartid-qr", surface: "qr-link")]
            ),
            makeService(
                service: "eesti",
                title: "eesti.ee",
                state: "not_connected",
                reason: "unreadable",
                offers: [makeOffer(method: "smartid-qr", surface: "qr-link")]
            ),
        ]
        let client = FakeAppBroker(services: { services })
        let center = FakeNotificationCenter()
        let store = MemoryNotifiedStore()
        let model = MenuBarViewModel(
            client: client,
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false },
            notificationCenter: center,
            notifiedStore: store
        )
        let opened = CounterBox()
        model.setOnOpenWindow {
            _ = opened.increment()
        }

        await model.refreshStatus()
        #expect(model.notificationsAllowed == true)
        #expect(center.delivered == [
            AppNotification(kind: .loginEnded, message: "Login ended: Terviseportaal, eesti.ee"),
        ])
        #expect(store.snapshot.endedServices == Set(["health", "eesti"]))

        await model.refreshStatus()
        #expect(center.delivered.count == 1)
        #expect(center.authorizationCalls == 1)

        center.click(.loginEnded)
        #expect(opened.current == 1)
        #expect(client.begins.isEmpty)
        #expect(model.login.phase == .idle)
        #expect(model.login.prompt == nil)
        #expect(model.rows.map(\.action) == [
            .login(method: "smartid-qr", binding: "govsso"),
            .login(method: "smartid-qr", binding: "govsso"),
        ])
    }

    @Test func notificationsDoNotRepeatAfterRestartWithUserDefaults() async throws {
        let suite = "tara-restart-test-\(UUID().uuidString)"
        guard let defaults = UserDefaults(suiteName: suite) else {
            Issue.record("could not open test defaults")
            return
        }
        defer { defaults.removePersistentDomain(forName: suite) }
        let services = [
            makeService(
                service: "health",
                title: "Terviseportaal",
                state: "not_connected",
                reason: "expired"
            ),
        ]
        let about = makeAbout(latest: "v1.2.0", newer: true)
        let firstCenter = FakeNotificationCenter()
        let first = MenuBarViewModel(
            client: FakeAppBroker(services: { services }, about: { about }),
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false },
            notificationCenter: firstCenter,
            notifiedStore: UserDefaultsNotifiedStateStore(defaults: defaults, key: "test.notified")
        )
        await first.refreshStatus()
        #expect(firstCenter.delivered.count == 2)

        let secondCenter = FakeNotificationCenter()
        let second = MenuBarViewModel(
            client: FakeAppBroker(services: { services }, about: { about }),
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false },
            notificationCenter: secondCenter,
            notifiedStore: UserDefaultsNotifiedStateStore(defaults: defaults, key: "test.notified")
        )
        await second.refreshStatus()
        #expect(secondCenter.delivered.isEmpty)
    }

    @Test func newVersionNotifiesOnceAndClickOpensWindowWithVersion() async throws {
        let aboutBox = AboutBox(makeAbout(latest: "v1.2.0", newer: true))
        let client = FakeAppBroker(services: { [] }, about: { aboutBox.value })
        let center = FakeNotificationCenter()
        let model = MenuBarViewModel(
            client: client,
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false },
            notificationCenter: center,
            notifiedStore: MemoryNotifiedStore()
        )
        let opened = CounterBox()
        model.setOnOpenWindow {
            _ = opened.increment()
        }

        await model.refreshStatus()
        #expect(model.availableVersion == "v1.2.0")
        #expect(center.delivered == [
            AppNotification(kind: .versionAvailable, message: "New version available: v1.2.0"),
        ])

        await model.refreshStatus()
        #expect(center.delivered.count == 1)

        aboutBox.value = makeAbout(latest: "v1.3.0", newer: true)
        await model.refreshStatus()
        #expect(model.availableVersion == "v1.3.0")
        #expect(center.delivered.count == 2)
        #expect(center.delivered.last == AppNotification(
            kind: .versionAvailable,
            message: "New version available: v1.3.0"
        ))

        aboutBox.value = makeAbout(latest: "v1.4.0", newer: false)
        await model.refreshStatus()
        #expect(model.availableVersion == nil)
        #expect(center.delivered.count == 2)

        center.click(.versionAvailable)
        #expect(opened.current == 1)
    }

    @Test func refusedNotificationsKeepAppWorkingWithoutDelivering() async throws {
        let services = [
            makeService(
                service: "health",
                title: "Terviseportaal",
                state: "not_connected",
                reason: "expired"
            ),
        ]
        let center = FakeNotificationCenter(authorization: false)
        let store = MemoryNotifiedStore()
        let model = MenuBarViewModel(
            client: FakeAppBroker(services: { services }),
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false },
            notificationCenter: center,
            notifiedStore: store
        )

        await model.refreshStatus()
        #expect(model.notificationsAllowed == false)
        #expect(model.brokerRunning)
        #expect(model.rows.first?.kind == .loginEnded)
        #expect(center.delivered.isEmpty)
        #expect(store.snapshot.endedServices.isEmpty)

        await model.refreshStatus()
        #expect(center.authorizationCalls == 1)
        #expect(store.snapshot.endedServices.isEmpty)
    }

    @Test func deniedNotificationIsDeliveredAfterAuthorizedRestart() async throws {
        let suite = "tara-denied-test-\(UUID().uuidString)"
        guard let defaults = UserDefaults(suiteName: suite) else {
            Issue.record("could not open test defaults")
            return
        }
        defer { defaults.removePersistentDomain(forName: suite) }
        let services = [
            makeService(
                service: "health",
                title: "Terviseportaal",
                state: "not_connected",
                reason: "expired"
            ),
        ]
        let about = makeAbout(latest: "v1.2.0", newer: true)
        let deniedCenter = FakeNotificationCenter(authorization: false)
        let deniedModel = MenuBarViewModel(
            client: FakeAppBroker(services: { services }, about: { about }),
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false },
            notificationCenter: deniedCenter,
            notifiedStore: UserDefaultsNotifiedStateStore(defaults: defaults, key: "test.notified")
        )
        await deniedModel.refreshStatus()
        #expect(deniedCenter.delivered.isEmpty)
        let afterDenial = defaults.data(forKey: "test.notified")
        #expect(afterDenial == nil)

        let allowedCenter = FakeNotificationCenter(authorization: true)
        let restartedModel = MenuBarViewModel(
            client: FakeAppBroker(services: { services }, about: { about }),
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false },
            notificationCenter: allowedCenter,
            notifiedStore: UserDefaultsNotifiedStateStore(defaults: defaults, key: "test.notified")
        )
        await restartedModel.refreshStatus()
        #expect(allowedCenter.delivered == [
            AppNotification(kind: .loginEnded, message: "Login ended: Terviseportaal"),
            AppNotification(kind: .versionAvailable, message: "New version available: v1.2.0"),
        ])
        await restartedModel.refreshStatus()
        #expect(allowedCenter.delivered.count == 2)
    }

    @Test func failedDeliveryIsRetriedOnceAfterCentreAccepts() async throws {
        let services = [
            makeService(
                service: "health",
                title: "Terviseportaal",
                state: "not_connected",
                reason: "expired"
            ),
        ]
        let about = makeAbout(latest: "v1.2.0", newer: true)
        let center = FakeNotificationCenter()
        center.failNextDeliveries(1)
        let store = MemoryNotifiedStore()
        let model = MenuBarViewModel(
            client: FakeAppBroker(services: { services }, about: { about }),
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false },
            notificationCenter: center,
            notifiedStore: store
        )
        let login = AppNotification(kind: .loginEnded, message: "Login ended: Terviseportaal")
        let version = AppNotification(kind: .versionAvailable, message: "New version available: v1.2.0")

        await model.refreshStatus()
        #expect(center.delivered == [version])
        #expect(store.snapshot.endedServices.isEmpty)
        #expect(store.snapshot.versions == Set(["v1.2.0"]))

        await model.refreshStatus()
        #expect(center.delivered == [version, login])
        #expect(store.snapshot.endedServices == Set(["health"]))
        #expect(store.snapshot.versions == Set(["v1.2.0"]))

        await model.refreshStatus()
        #expect(center.delivered == [version, login])
    }

    @Test func overlappingReconnectionCancelsPendingLoginDuringAuthorizationWait() async throws {
        let box = ServiceListBox([
            makeService(
                service: "health",
                title: "Terviseportaal",
                state: "not_connected",
                reason: "expired"
            ),
        ])
        let center = FakeNotificationCenter()
        let gate = AsyncGate()
        defer { gate.open() }
        center.setAuthorizationGate(gate)
        let store = MemoryNotifiedStore()
        let model = MenuBarViewModel(
            client: FakeAppBroker(services: { box.services() }),
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false },
            notificationCenter: center,
            notifiedStore: store
        )

        let first = Task {
            await model.refreshStatus()
        }
        var ready = await waitFor { center.authorizationCalls == 1 }
        #expect(ready)

        box.set([
            makeService(
                service: "health",
                title: "Terviseportaal",
                state: "connected",
                expiresAt: "2026-12-15T18:40:00Z"
            ),
        ])
        await model.refreshStatus()
        #expect(model.rows.first?.kind == .connected)

        gate.open()
        await first.value
        #expect(center.delivered.isEmpty)
        #expect(store.snapshot.endedServices.isEmpty)
    }

    @Test func openingWindowRefreshesChangedNotificationPermission() async throws {
        let services = [
            makeService(
                service: "health",
                title: "Terviseportaal",
                state: "not_connected",
                reason: "expired"
            ),
        ]
        let center = FakeNotificationCenter(authorization: true)
        let model = MenuBarViewModel(
            client: FakeAppBroker(services: { services }),
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false },
            notificationCenter: center,
            notifiedStore: MemoryNotifiedStore()
        )

        await model.refreshStatus()
        #expect(model.notificationsAllowed == true)
        #expect(center.authorizationCalls == 1)

        center.setCurrentAuthorization(false)
        model.windowDidOpen()
        var changed = await waitFor { model.notificationsAllowed == false }
        #expect(changed)
        #expect(center.currentAuthorizationCalls >= 1)
        #expect(center.authorizationCalls == 1)

        center.setCurrentAuthorization(true)
        model.windowDidOpen()
        changed = await waitFor { model.notificationsAllowed == true }
        #expect(changed)
        #expect(center.authorizationCalls == 1)
    }

    @Test func notificationsOffSaysWhereToAllowAndButtonOpensSettings() async throws {
        let services = [
            makeService(
                service: "health",
                title: "Terviseportaal",
                state: "not_connected",
                reason: "expired"
            ),
        ]
        let center = FakeNotificationCenter(authorization: false)
        let opener = FakeURLOpener()
        let model = MenuBarViewModel(
            client: FakeAppBroker(services: { services }),
            opener: opener,
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false },
            notificationCenter: center,
            notifiedStore: MemoryNotifiedStore()
        )

        await model.refreshStatus()
        #expect(model.notificationsAllowed == false)
        #expect(model.notificationsMessage ==
            "Notifications are not allowed. Allow them in System Settings > Notifications > Tara.")

        model.openNotificationSettings()
        #expect(opener.opened == [
            URL(string: "x-apple.systempreferences:com.apple.Notifications-Settings.extension")!,
        ])

        center.setCurrentAuthorization(true)
        model.windowDidOpen()
        let changed = await waitFor { model.notificationsAllowed == true }
        #expect(changed)
        #expect(model.notificationsMessage == nil)
    }

    @Test func windowOpenWakeAndPollingRefresh() async throws {
        let client = FakeAppBroker(services: { [] })
        let model = MenuBarViewModel(
            client: client,
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            pollInterval: 0.05,
            fileExists: { _ in false }
        )
        defer { model.stopPolling() }

        model.windowDidOpen()
        var ready = await waitFor { client.servicesCalls == 1 }
        #expect(ready)

        model.systemDidWake()
        ready = await waitFor { client.servicesCalls == 2 }
        #expect(ready)

        model.startPolling()
        ready = await waitFor { client.servicesCalls >= 4 }
        #expect(ready)
        model.stopPolling()
    }

    @Test func lockedStateShowsLockIconOneNotificationAndUnlockWindowEntry() async throws {
        let lockedService = makeService(
            service: "health",
            title: "Terviseportaal",
            state: "not_connected",
            reason: "never",
            offers: [makeOffer(method: "smartid-qr", surface: "qr-link")],
            locked: true
        )
        let unlockedService = makeService(
            service: "health",
            title: "Terviseportaal",
            state: "connected",
            expiresAt: "2026-12-15T18:40:00Z"
        )
        let box = ServiceListBox([lockedService])
        let center = FakeNotificationCenter()
        let store = MemoryNotifiedStore()
        let client = FakeAppBroker(services: { box.services() })
        let model = MenuBarViewModel(
            client: client,
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false },
            notificationCenter: center,
            notifiedStore: store
        )
        let openedUnlock = CounterBox()
        model.setOnOpenUnlock {
            _ = openedUnlock.increment()
        }

        await model.refreshStatus()
        #expect(model.brokerLocked)
        #expect(model.iconState == .locked)
        #expect(center.delivered == [
            AppNotification(
                kind: .brokerLocked,
                message: "The broker is locked. Enter the password in Tara."
            ),
        ])
        #expect(store.snapshot.lockedNotified == true)

        model.requestUnlock()
        #expect(openedUnlock.current == 1)

        await model.refreshStatus()
        #expect(center.delivered.count == 1)

        box.set([unlockedService])
        await model.refreshStatus()
        #expect(!model.brokerLocked)
        #expect(model.iconState == .allFine)
        #expect(store.snapshot.lockedNotified == false)
        #expect(center.delivered.count == 1)

        box.set([lockedService])
        await model.refreshStatus()
        #expect(center.delivered.count == 2)
        #expect(center.delivered.last?.kind == .brokerLocked)
    }

    @Test func olderDaemonWithoutLockedFieldsBehavesAsBefore() async throws {
        let connected = makeService(
            service: "health",
            title: "Terviseportaal",
            state: "connected",
            expiresAt: "2026-12-15T18:40:00Z"
        )
        let expired = makeService(
            service: "health",
            title: "Terviseportaal",
            state: "not_connected",
            reason: "expired"
        )
        let box = ServiceListBox([connected])
        let center = FakeNotificationCenter()
        let store = MemoryNotifiedStore()
        let model = MenuBarViewModel(
            client: FakeAppBroker(services: { box.services() }),
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false },
            notificationCenter: center,
            notifiedStore: store
        )

        await model.refreshStatus()
        #expect(!model.brokerLocked)
        #expect(model.iconState == .allFine)
        #expect(center.delivered.isEmpty)
        #expect(store.snapshot.lockedNotified == false)

        box.set([expired])
        await model.refreshStatus()
        #expect(!model.brokerLocked)
        #expect(model.iconState == .loginEnded)
        #expect(center.delivered == [
            AppNotification(kind: .loginEnded, message: "Login ended: Terviseportaal"),
        ])
    }

    @Test func unlockFormOpensDashboardAndRefreshesAfterUnlock() async throws {
        let lockedService = makeService(
            service: "health",
            title: "Terviseportaal",
            state: "not_connected",
            reason: "never",
            locked: true
        )
        let unlockedService = makeService(
            service: "health",
            title: "Terviseportaal",
            state: "connected",
            expiresAt: "2026-12-15T18:40:00Z"
        )
        let box = ServiceListBox([lockedService])
        let about = makeAbout(latest: "", newer: false, dashboardURL: "http://127.0.0.1:8788/")
        let order = OperationLog()
        let opener = FakeURLOpener { url in
            order.record("open:\(url.absoluteString)")
        }
        let noPasswordClient = FakeAppBroker(
            services: { box.services() },
            about: { about },
            unlock: { _ in .noPassword }
        )
        let noPasswordModel = MenuBarViewModel(
            client: noPasswordClient,
            opener: opener,
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false }
        )
        noPasswordModel.unlockForm.setOnChange { phase in
            if let message = phase.message {
                order.record("message:\(message)")
            }
        }
        await noPasswordModel.refreshStatus()
        noPasswordModel.unlockForm.password = "synthetic password"
        noPasswordModel.unlockForm.submit()
        var ready = await waitFor {
            noPasswordModel.unlockForm.phase == .noPassword && !opener.opened.isEmpty &&
                order.snapshot.count >= 2
        }
        #expect(ready)
        #expect(noPasswordModel.unlockForm.password == "")
        #expect(opener.opened == [URL(string: "http://127.0.0.1:8788/")!])
        #expect(order.snapshot == [
            "message:No password is set yet. Opening the dashboard.",
            "open:http://127.0.0.1:8788/",
        ])

        let unlockClient = FakeAppBroker(
            services: { box.services() },
            about: { about },
            unlock: { _ in .unlocked }
        )
        let unlockModel = MenuBarViewModel(
            client: unlockClient,
            opener: FakeURLOpener(),
            processRunner: FakeProcessRunner(),
            stateDirectory: makeStateDirectory(),
            fileExists: { _ in false }
        )
        await unlockModel.refreshStatus()
        #expect(unlockModel.brokerLocked)
        box.set([unlockedService])
        unlockModel.unlockForm.password = "synthetic password"
        unlockModel.unlockForm.submit()
        ready = await waitFor {
            unlockModel.unlockForm.phase == .unlocked && !unlockModel.brokerLocked
        }
        #expect(ready)
        #expect(unlockModel.unlockForm.password == "")
    }
}

private struct ProcessCall: Equatable, Sendable {
    let executable: String
    let arguments: [String]
    let environment: [String: String]
}

private final class FakeURLOpener: URLOpener, @unchecked Sendable {
    private let lock = NSLock()
    private var _opened: [URL] = []
    private let onOpen: (@Sendable (URL) -> Void)?

    init(onOpen: (@Sendable (URL) -> Void)? = nil) {
        self.onOpen = onOpen
    }

    var opened: [URL] {
        lock.lock()
        defer { lock.unlock() }
        return _opened
    }

    func open(_ url: URL) {
        lock.lock()
        _opened.append(url)
        lock.unlock()
        onOpen?(url)
    }
}

private final class FakeProcessRunner: ProcessRunning, @unchecked Sendable {
    private let lock = NSLock()
    private var _calls: [ProcessCall] = []
    private let handler: @Sendable (String, [String], [String: String]) async -> ProcessResult

    init(
        handler: @escaping @Sendable (String, [String], [String: String]) async -> ProcessResult = { _, _, _ in
            ProcessResult(exitCode: 0)
        }
    ) {
        self.handler = handler
    }

    var calls: [ProcessCall] {
        lock.lock()
        defer { lock.unlock() }
        return _calls
    }

    func run(
        executable: String,
        arguments: [String],
        environment: [String: String]
    ) async -> ProcessResult {
        lock.lock()
        _calls.append(ProcessCall(
            executable: executable,
            arguments: arguments,
            environment: environment
        ))
        lock.unlock()
        return await handler(executable, arguments, environment)
    }
}

private final class ServiceListBox: @unchecked Sendable {
    private let lock = NSLock()
    private var value: [ServiceStatus]

    init(_ value: [ServiceStatus]) {
        self.value = value
    }

    func services() -> [ServiceStatus] {
        lock.lock()
        defer { lock.unlock() }
        return value
    }

    func set(_ value: [ServiceStatus]) {
        lock.lock()
        self.value = value
        lock.unlock()
    }
}

private final class FakeAppBroker: BrokerStatusClient, @unchecked Sendable {
    private let lock = NSLock()
    private var _servicesCalls = 0
    private var _begins: [BeginCall] = []
    private var _cancels: [CancelCall] = []
    private var _eventCalls: [EventCall] = []
    private let servicesHandler: @Sendable () async throws -> [ServiceStatus]
    private let aboutHandler: @Sendable () async throws -> About?
    private let beginHandler: @Sendable (String, String?, String?) async throws -> String
    private let eventsHandler: @Sendable (String, String?) -> AsyncThrowingStream<LoginEvent, Error>
    private let cancelHandler: @Sendable (String, String) async throws -> Void
    private let unlockHandler: @Sendable (String) async throws -> UnlockStatus

    init(
        services: @escaping @Sendable () async throws -> [ServiceStatus] = { [] },
        about: @escaping @Sendable () async throws -> About? = { nil },
        begin: @escaping @Sendable (String, String?, String?) async throws -> String = { _, _, _ in "attempt-1" },
        events: @escaping @Sendable (String, String?) -> AsyncThrowingStream<LoginEvent, Error> = { _, _ in
            AsyncThrowingStream<LoginEvent, Error> { continuation in
                continuation.finish()
            }
        },
        cancel: @escaping @Sendable (String, String) async throws -> Void = { _, _ in },
        unlock: @escaping @Sendable (String) async throws -> UnlockStatus = { _ in .unlocked }
    ) {
        self.servicesHandler = services
        self.aboutHandler = about
        self.beginHandler = begin
        self.eventsHandler = events
        self.cancelHandler = cancel
        self.unlockHandler = unlock
    }

    var servicesCalls: Int {
        lock.lock()
        defer { lock.unlock() }
        return _servicesCalls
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

    func services() async throws -> [ServiceStatus] {
        lock.lock()
        _servicesCalls += 1
        lock.unlock()
        return try await servicesHandler()
    }

    func about() async throws -> About? {
        try await aboutHandler()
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

    func unlock(password: String) async throws -> UnlockStatus {
        try await unlockHandler(password)
    }
}

private final class AboutBox: @unchecked Sendable {
    private let lock = NSLock()
    private var stored: About?

    init(_ value: About?) {
        stored = value
    }

    var value: About? {
        get {
            lock.lock()
            defer { lock.unlock() }
            return stored
        }
        set {
            lock.lock()
            stored = newValue
            lock.unlock()
        }
    }
}

private final class CounterBox: @unchecked Sendable {
    private let lock = NSLock()
    private var value = 0

    var current: Int {
        lock.lock()
        defer { lock.unlock() }
        return value
    }

    func increment() -> Int {
        lock.lock()
        defer { lock.unlock() }
        value += 1
        return value
    }
}

private final class FlagBox: @unchecked Sendable {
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

private func makeStateDirectory() -> URL {
    let directory = FileManager.default.temporaryDirectory
        .appendingPathComponent("tara-vm-\(UUID().uuidString.prefix(8))", isDirectory: true)
    try? FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
    return directory
}

private func writeAddresses(to directory: URL, dashboardAddr: String) {
    let json = "{\"mcp_addr\":\"127.0.0.1:8787\",\"dashboard_addr\":\"\(dashboardAddr)\"}\n"
    try? Data(json.utf8).write(to: directory.appendingPathComponent("addresses.json"))
}
