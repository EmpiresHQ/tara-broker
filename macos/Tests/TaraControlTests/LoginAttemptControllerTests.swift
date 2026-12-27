import Foundation
import Testing
@testable import TaraControl

@Suite("Login attempt model")
struct LoginAttemptControllerTests {
    @Test func promptsMapAndDoneClearsSecret() async throws {
        let base = Date(timeIntervalSince1970: 1_800_000_000)
        let feed = SignallingEventFeed()
        let fake = FakeLoginClient(
            begin: { _, _, _ in "attempt-1" },
            events: { _, _ in feed.stream }
        )
        let controller = LoginAttemptController(client: fake, now: { base })

        controller.start(service: "health", method: "smartid-qr", binding: "govsso")
        var ready = await waitFor {
            controller.current.attemptID == "attempt-1" && controller.current.phase == .pending
        }
        #expect(ready)
        #expect(fake.begins == [
            BeginCall(service: "health", method: "smartid-qr", binding: "govsso"),
        ])

        feed.send(makeEvent(
            attemptID: "attempt-1",
            state: "pending",
            surface: "qr-link",
            deviceLink: "smart-id://example.invalid/one"
        ))
        ready = await waitFor {
            controller.current.prompt == .qrLink("smart-id://example.invalid/one")
        }
        #expect(ready)

        feed.send(makeEvent(
            attemptID: "attempt-1",
            state: "pending",
            surface: "qr-png",
            qrPNG: "AAECAw=="
        ))
        ready = await waitFor { controller.current.prompt == .qrPNG("AAECAw==") }
        #expect(ready)

        feed.send(makeEvent(
            attemptID: "attempt-1",
            state: "pending",
            surface: "compare",
            controlCode: "0421"
        ))
        ready = await waitFor { controller.current.prompt == .compare("0421") }
        #expect(ready)

        feed.send(makeEvent(
            attemptID: "attempt-1",
            state: "pending",
            surface: "widget"
        ))
        ready = await waitFor { controller.current.prompt == .openDashboard }
        #expect(ready)

        feed.send(makeEvent(
            attemptID: "attempt-1",
            state: "pending",
            surface: "qr-link",
            deviceLink: "SECRET-A"
        ))
        ready = await waitFor { controller.current.prompt == .qrLink("SECRET-A") }
        #expect(ready)

        feed.send(makeEvent(
            attemptID: "attempt-1",
            state: "pending",
            surface: "qr-link"
        ))
        ready = await waitFor { controller.current.prompt == nil }
        #expect(ready)

        feed.send(makeEvent(
            attemptID: "attempt-1",
            state: "pending",
            surface: "compare",
            controlCode: "5555"
        ))
        ready = await waitFor { controller.current.prompt == .compare("5555") }
        #expect(ready)

        feed.send(makeEvent(
            attemptID: "attempt-1",
            state: "pending",
            surface: "redirect"
        ))
        ready = await waitFor { controller.current.prompt == .openDashboard }
        #expect(ready)

        feed.send(makeEvent(
            attemptID: "attempt-1",
            state: "pending",
            surface: "qr-link",
            deviceLink: "SHOULD-NOT-SHOW",
            browserRequired: true
        ))
        ready = await waitFor { controller.current.prompt == .openDashboard }
        #expect(ready)

        feed.send(makeEvent(
            attemptID: "attempt-1",
            state: "done",
            surface: "compare"
        ))
        ready = await waitFor {
            controller.current.phase == .done && controller.current.prompt == nil
        }
        #expect(ready)
        #expect(controller.current == LoginAttemptSnapshot(
            service: "health",
            attemptID: "attempt-1",
            phase: .done,
            prompt: nil
        ))

        let deliveredBefore = feed.deliveredCount
        feed.send(makeEvent(
            attemptID: "attempt-1",
            state: "pending",
            surface: "qr-link",
            deviceLink: "LATE-SECRET"
        ))
        let settled = await waitFor {
            feed.hasConsumerEnded ||
                (feed.deliveredCount > deliveredBefore && feed.isWaiting)
        }
        #expect(settled)
        #expect(controller.current.prompt == nil)
        feed.finish()
    }

    @Test func failedCarriesBrokersMessageAndClearsSecret() async throws {
        let base = Date(timeIntervalSince1970: 1_800_000_000)
        let feed = EventFeed()
        let fake = FakeLoginClient(
            begin: { _, _, _ in "attempt-failed" },
            events: { _, _ in feed.stream }
        )
        let controller = LoginAttemptController(client: fake, now: { base })

        controller.start(service: "health", method: "mobile-id", binding: "govsso")
        var ready = await waitFor { controller.current.attemptID == "attempt-failed" }
        #expect(ready)

        feed.send(makeEvent(
            attemptID: "attempt-failed",
            state: "pending",
            surface: "compare",
            controlCode: "1111"
        ))
        ready = await waitFor { controller.current.prompt == .compare("1111") }
        #expect(ready)

        feed.send(makeEvent(
            attemptID: "attempt-failed",
            state: "failed",
            error: "The confirmation code was wrong"
        ))
        ready = await waitFor {
            controller.current.phase == .failed("The confirmation code was wrong") &&
                controller.current.prompt == nil
        }
        #expect(ready)
        #expect(controller.current.prompt == nil)
        feed.finish()
    }

    @Test func emptyStateEndsAndClearsSecret() async throws {
        let base = Date(timeIntervalSince1970: 1_800_000_000)
        let feed = EventFeed()
        let fake = FakeLoginClient(
            begin: { _, _, _ in "attempt-ended" },
            events: { _, _ in feed.stream }
        )
        let controller = LoginAttemptController(client: fake, now: { base })

        controller.start(service: "health", method: "smartid-qr", binding: "govsso")
        var ready = await waitFor { controller.current.attemptID == "attempt-ended" }
        #expect(ready)

        feed.send(makeEvent(
            attemptID: "attempt-ended",
            state: "pending",
            surface: "qr-link",
            deviceLink: "SECRET-E"
        ))
        ready = await waitFor { controller.current.prompt == .qrLink("SECRET-E") }
        #expect(ready)

        feed.send(makeEvent(state: ""))
        ready = await waitFor {
            controller.current.phase == .ended &&
                controller.current.prompt == nil &&
                controller.current.attemptID == nil
        }
        #expect(ready)
        feed.finish()
    }

    @Test func passedFrameOrDeadlineClearsPrompt() async throws {
        let base = Date(timeIntervalSince1970: 1_800_000_000)
        let clock = TestClock(base)
        let feed = EventFeed()
        let fake = FakeLoginClient(
            begin: { _, _, _ in "attempt-expiry" },
            events: { _, _ in feed.stream }
        )
        let controller = LoginAttemptController(client: fake, now: { clock.now })

        controller.start(service: "health", method: "smartid-qr", binding: "govsso")
        var ready = await waitFor { controller.current.attemptID == "attempt-expiry" }
        #expect(ready)

        let frame = base.addingTimeInterval(30)
        let deadline = base.addingTimeInterval(120)
        feed.send(makeEvent(
            attemptID: "attempt-expiry",
            state: "pending",
            surface: "qr-link",
            deviceLink: "SECRET-1",
            frameUntil: rfc3339(frame),
            deadline: rfc3339(deadline)
        ))
        ready = await waitFor { controller.current.prompt == .qrLink("SECRET-1") }
        #expect(ready)

        clock.set(base.addingTimeInterval(29))
        #expect(controller.current.prompt == .qrLink("SECRET-1"))
        clock.set(frame)
        #expect(controller.current.prompt == nil)

        clock.set(base)
        let compareDeadline = base.addingTimeInterval(60)
        feed.send(makeEvent(
            attemptID: "attempt-expiry",
            state: "pending",
            surface: "compare",
            controlCode: "1234",
            deadline: rfc3339(compareDeadline)
        ))
        ready = await waitFor { controller.current.prompt == .compare("1234") }
        #expect(ready)
        clock.set(base.addingTimeInterval(59))
        #expect(controller.current.prompt == .compare("1234"))
        clock.set(compareDeadline)
        #expect(controller.current.prompt == nil)

        clock.set(base)
        feed.send(makeEvent(
            attemptID: "attempt-expiry",
            state: "pending",
            surface: "qr-link",
            deviceLink: "SECRET-2"
        ))
        ready = await waitFor { controller.current.prompt == .qrLink("SECRET-2") }
        #expect(ready)

        feed.send(makeEvent(
            attemptID: "attempt-expiry",
            state: "pending",
            surface: "qr-link",
            deviceLink: "SECRET-3",
            frameUntil: rfc3339(base.addingTimeInterval(-1))
        ))
        ready = await waitFor { controller.current.prompt == nil }
        #expect(ready)

        feed.send(makeEvent(
            attemptID: "attempt-expiry",
            state: "pending",
            surface: "compare",
            controlCode: "4321"
        ))
        ready = await waitFor { controller.current.prompt == .compare("4321") }
        #expect(ready)

        feed.send(makeEvent(
            attemptID: "attempt-expiry",
            state: "pending",
            surface: "compare",
            controlCode: "4322",
            deadline: rfc3339(base.addingTimeInterval(-1))
        ))
        ready = await waitFor { controller.current.prompt == nil }
        #expect(ready)
        feed.finish()
    }

    @Test func unexpectedEndOfStreamClearsPrompt() async throws {
        let base = Date(timeIntervalSince1970: 1_800_000_000)
        let feed = EventFeed()
        let fake = FakeLoginClient(
            begin: { _, _, _ in "attempt-eof" },
            events: { _, _ in feed.stream }
        )
        let controller = LoginAttemptController(client: fake, now: { base })

        controller.start(service: "health", method: "smartid-qr", binding: "govsso")
        var ready = await waitFor { controller.current.attemptID == "attempt-eof" }
        #expect(ready)

        feed.send(makeEvent(
            attemptID: "attempt-eof",
            state: "pending",
            surface: "qr-link",
            deviceLink: "SECRET-EOF"
        ))
        ready = await waitFor { controller.current.prompt == .qrLink("SECRET-EOF") }
        #expect(ready)

        feed.finish()
        ready = await waitFor {
            controller.current.phase == .ended &&
                controller.current.prompt == nil &&
                controller.current.attemptID == nil
        }
        #expect(ready)
        ready = await waitFor {
            fake.cancels == [CancelCall(service: "health", attemptID: "attempt-eof")]
        }
        #expect(ready)
    }

    @Test func thrownStreamErrorClearsPromptAndDeletesAttempt() async throws {
        let base = Date(timeIntervalSince1970: 1_800_000_000)
        let feed = EventFeed()
        let fake = FakeLoginClient(
            begin: { _, _, _ in "attempt-error" },
            events: { _, _ in feed.stream }
        )
        let controller = LoginAttemptController(client: fake, now: { base })

        controller.start(service: "health", method: "smartid-qr", binding: "govsso")
        var ready = await waitFor { controller.current.attemptID == "attempt-error" }
        #expect(ready)

        feed.send(makeEvent(
            attemptID: "attempt-error",
            state: "pending",
            surface: "qr-link",
            deviceLink: "SECRET-ERROR"
        ))
        ready = await waitFor { controller.current.prompt == .qrLink("SECRET-ERROR") }
        #expect(ready)

        feed.finish(throwing: ControlError.invalidResponse("stream broke"))
        ready = await waitFor {
            controller.current.phase == .ended &&
                controller.current.prompt == nil &&
                controller.current.attemptID == nil
        }
        #expect(ready)
        ready = await waitFor {
            fake.cancels == [CancelCall(service: "health", attemptID: "attempt-error")]
        }
        #expect(ready)
    }

    @Test func cancelSendsDeleteAndDropsSecret() async throws {
        let base = Date(timeIntervalSince1970: 1_800_000_000)
        let feed = EventFeed()
        let fake = FakeLoginClient(
            begin: { _, _, _ in "attempt-cancel" },
            events: { _, _ in feed.stream }
        )
        let controller = LoginAttemptController(client: fake, now: { base })

        controller.start(service: "health", method: "smartid-qr", binding: "govsso")
        var ready = await waitFor { controller.current.attemptID == "attempt-cancel" }
        #expect(ready)

        feed.send(makeEvent(
            attemptID: "attempt-cancel",
            state: "pending",
            surface: "qr-link",
            deviceLink: "SECRET-CANCEL"
        ))
        ready = await waitFor { controller.current.prompt == .qrLink("SECRET-CANCEL") }
        #expect(ready)

        controller.cancel()
        #expect(controller.current == .idle)
        ready = await waitFor {
            fake.cancels == [CancelCall(service: "health", attemptID: "attempt-cancel")]
        }
        #expect(ready)

        let ended = await waitFor { feed.isTerminated }
        #expect(ended)
        #expect(!feed.send(makeEvent(
            attemptID: "attempt-cancel",
            state: "pending",
            surface: "qr-link",
            deviceLink: "LATE-CANCEL"
        )))
        #expect(controller.current == .idle)
    }

    @Test func cancelBeforePostAnswersDeletesLateAttempt() async throws {
        let base = Date(timeIntervalSince1970: 1_800_000_000)
        let gate = AsyncGate()
        let feed = EventFeed()
        let fake = FakeLoginClient(
            begin: { _, _, _ in
                await gate.wait()
                return "late-attempt"
            },
            events: { _, _ in feed.stream }
        )
        let controller = LoginAttemptController(client: fake, now: { base })

        controller.start(service: "health", method: "smartid-qr", binding: "govsso")
        var ready = await waitFor { fake.begins.count == 1 }
        #expect(ready)
        #expect(controller.current.phase == .starting)

        controller.close()
        #expect(controller.current == .idle)
        gate.open()
        ready = await waitFor {
            fake.cancels == [CancelCall(service: "health", attemptID: "late-attempt")]
        }
        #expect(ready)
        #expect(fake.eventCalls.isEmpty)
        #expect(controller.current == .idle)
        feed.finish()
    }

    @Test func switchingWhileFirstPostDelayedIgnoresLateReplyAndDeletesIt() async throws {
        let base = Date(timeIntervalSince1970: 1_800_000_000)
        let gate = AsyncGate()
        let firstFeed = EventFeed()
        let secondFeed = EventFeed()
        let fake = FakeLoginClient(
            begin: { service, _, _ in
                if service == "first" {
                    await gate.wait()
                    return "attempt-first"
                }
                return "attempt-second"
            },
            events: { service, _ in
                if service == "first" {
                    return firstFeed.stream
                }
                return secondFeed.stream
            }
        )
        let controller = LoginAttemptController(client: fake, now: { base })

        controller.start(service: "first", method: "smartid-qr", binding: "govsso")
        var ready = await waitFor { fake.begins.count == 1 }
        #expect(ready)
        #expect(controller.current.phase == .starting)

        controller.start(service: "second", method: "smartid-code", binding: "native")
        ready = await waitFor {
            controller.current.service == "second" &&
                controller.current.attemptID == "attempt-second" &&
                controller.current.phase == .pending
        }
        #expect(ready)

        gate.open()
        ready = await waitFor {
            fake.cancels.contains(CancelCall(service: "first", attemptID: "attempt-first"))
        }
        #expect(ready)
        #expect(controller.current.service == "second")
        #expect(controller.current.attemptID == "attempt-second")
        #expect(controller.current.prompt == nil)
        ready = await waitFor {
            fake.eventCalls.contains(EventCall(service: "second", attemptID: "attempt-second"))
        }
        #expect(ready)
        #expect(!fake.eventCalls.contains(EventCall(service: "first", attemptID: "attempt-first")))

        secondFeed.send(makeEvent(
            attemptID: "attempt-second",
            state: "pending",
            surface: "compare",
            controlCode: "4321"
        ))
        ready = await waitFor { controller.current.prompt == .compare("4321") }
        #expect(ready)
        firstFeed.finish()
        secondFeed.finish()
    }

    @Test func switchingActiveAttemptCancelsPreviousAndIgnoresLateEvents() async throws {
        let base = Date(timeIntervalSince1970: 1_800_000_000)
        let firstFeed = EventFeed()
        let secondFeed = EventFeed()
        let fake = FakeLoginClient(
            begin: { service, _, _ in
                service == "alpha" ? "attempt-alpha" : "attempt-beta"
            },
            events: { service, _ in
                service == "alpha" ? firstFeed.stream : secondFeed.stream
            }
        )
        let controller = LoginAttemptController(client: fake, now: { base })

        controller.start(service: "alpha", method: "smartid-qr", binding: "govsso")
        var ready = await waitFor { controller.current.attemptID == "attempt-alpha" }
        #expect(ready)

        firstFeed.send(makeEvent(
            attemptID: "attempt-alpha",
            state: "pending",
            surface: "qr-link",
            deviceLink: "SECRET-ALPHA"
        ))
        ready = await waitFor { controller.current.prompt == .qrLink("SECRET-ALPHA") }
        #expect(ready)

        controller.start(service: "beta", method: "smartid-code", binding: "native")
        ready = await waitFor {
            controller.current.service == "beta" &&
                controller.current.attemptID == "attempt-beta"
        }
        #expect(ready)
        ready = await waitFor {
            fake.cancels.contains(CancelCall(service: "alpha", attemptID: "attempt-alpha"))
        }
        #expect(ready)
        #expect(controller.current.prompt == nil)

        let firstEnded = await waitFor { firstFeed.isTerminated }
        #expect(firstEnded)
        #expect(!firstFeed.send(makeEvent(
            attemptID: "attempt-alpha",
            state: "pending",
            surface: "qr-link",
            deviceLink: "LATE-ALPHA"
        )))
        firstFeed.finish()
        #expect(controller.current.service == "beta")
        #expect(controller.current.attemptID == "attempt-beta")
        #expect(controller.current.prompt == nil)

        secondFeed.send(makeEvent(
            attemptID: "attempt-beta",
            state: "pending",
            surface: "compare",
            controlCode: "2468"
        ))
        ready = await waitFor { controller.current.prompt == .compare("2468") }
        #expect(ready)
        secondFeed.finish()
    }

    @Test func offerStartPostsOfferMethodAndBinding() async throws {
        let base = Date(timeIntervalSince1970: 1_800_000_000)
        let feed = EventFeed()
        let row = try #require(
            ServiceRows.make(from: [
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
            ]).first
        )
        let offer = try #require(row.offer)
        let fake = FakeLoginClient(
            begin: { _, _, _ in "attempt-offer" },
            events: { _, _ in feed.stream }
        )
        let controller = LoginAttemptController(client: fake, now: { base })

        controller.start(service: row.service, offer: offer)
        let ready = await waitFor {
            fake.begins == [
                BeginCall(service: "perearst24", method: "smartid-code", binding: "native"),
            ]
        }
        #expect(ready)
        #expect(row.action == .login(method: "smartid-code", binding: "native"))
        feed.finish()
    }

    @Test func postFailureUsesBrokersMessage() async throws {
        let base = Date(timeIntervalSince1970: 1_800_000_000)
        let fake = FakeLoginClient(
            begin: { _, _, _ in
                throw ControlError.refused(status: 409, message: "the service is already connected")
            },
            events: { _, _ in
                AsyncThrowingStream<LoginEvent, Error> { continuation in
                    continuation.finish()
                }
            }
        )
        let controller = LoginAttemptController(client: fake, now: { base })

        controller.start(service: "health", method: "smartid-qr", binding: "govsso")
        let ready = await waitFor {
            controller.current.phase == .failed("the service is already connected")
        }
        #expect(ready)
        #expect(controller.current.prompt == nil)
    }
}
