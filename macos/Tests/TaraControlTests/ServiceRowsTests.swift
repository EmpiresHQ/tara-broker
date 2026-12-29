import Foundation
import Testing
@testable import TaraControl

@Suite("Service rows and icon")
struct ServiceRowsTests {
    @Test func rowsKeepBrokerOrderSkipDisabledAndClassify() throws {
        let services = [
            makeService(
                service: "health",
                title: "Terviseportaal",
                state: "connected",
                expiresAt: "2026-12-15T12:34:00Z",
                offers: [makeOffer(method: "smartid-qr", surface: "qr-link")]
            ),
            makeService(
                service: "fines",
                title: "Trahvid",
                state: "disabled",
                offers: [makeOffer(method: "smartid-qr", surface: "qr-link")]
            ),
            makeService(
                service: "recovery",
                title: "Recovery",
                state: "recovering",
                offers: []
            ),
            makeService(
                service: "login",
                title: "Login",
                state: "logging_in",
                offers: []
            ),
            makeService(
                service: "expired",
                title: "Expired",
                state: "not_connected",
                reason: "expired",
                offers: []
            ),
            makeService(
                service: "unreadable",
                title: "Unreadable",
                state: "not_connected",
                reason: "unreadable",
                offers: [makeOffer(method: "smartid-qr", surface: "qr-link")]
            ),
            makeService(
                service: "never",
                title: "Never",
                state: "not_connected",
                reason: "never",
                offers: []
            ),
            makeService(
                service: "old",
                title: "Older broker",
                state: "not_connected",
                reason: "",
                offers: []
            ),
            makeService(
                service: "no-expiry",
                title: "No expiry",
                state: "connected",
                expiresAt: "",
                offers: []
            ),
        ]

        let rows = ServiceRows.make(
            from: services,
            timeZone: TimeZone(secondsFromGMT: 0)!
        )

        #expect(rows.map(\.service) == [
            "health", "recovery", "login", "expired", "unreadable", "never", "old", "no-expiry",
        ])
        guard rows.count == 8 else {
            return
        }

        #expect(rows[0].kind == .connected)
        #expect(rows[0].text == "connected until 12:34")
        #expect(rows[0].action == .none)
        #expect(rows[0].offer == nil)

        #expect(rows[1].kind == .recovering)
        #expect(rows[1].text == "reconnecting")
        #expect(rows[1].action == .none)

        #expect(rows[2].kind == .loggingIn)
        #expect(rows[2].text == "login in progress")
        #expect(rows[2].action == .none)

        #expect(rows[3].kind == .loginEnded)
        #expect(rows[3].text == "login ended")
        #expect(rows[3].action == .openDashboard)

        #expect(rows[4].kind == .loginEnded)
        #expect(rows[4].text == "login ended")
        #expect(rows[4].action == .login(method: "smartid-qr", binding: "govsso"))

        #expect(rows[5].kind == .notConnected)
        #expect(rows[5].text == "not connected")
        #expect(rows[5].action == .openDashboard)

        #expect(rows[6].kind == .notConnected)
        #expect(rows[6].text == "not connected")
        #expect(rows[6].action == .openDashboard)

        #expect(rows[7].kind == .connected)
        #expect(rows[7].text == "connected")
        #expect(rows[7].action == .none)
    }

    @Test func offerChoiceIsFirstSupportedInBrokerOrder() throws {
        let offers = [
            makeOffer(method: "redirect-only", surface: "redirect"),
            makeOffer(binding: "govsso", method: "mobile-id", input: "phone-and-code", surface: "compare"),
            makeOffer(binding: "native", method: "smartid-qr", surface: "qr-link"),
        ]
        let row = try #require(
            ServiceRows.make(from: [
                makeService(
                    service: "eesti",
                    title: "eesti.ee",
                    state: "not_connected",
                    reason: "expired",
                    offers: offers
                ),
            ]).first
        )

        #expect(row.offer?.binding == "govsso")
        #expect(row.offer?.method == "mobile-id")
        #expect(row.action == .login(method: "mobile-id", binding: "govsso"))
    }

    @Test func perearstCompareOfferNeedsNoQRCode() throws {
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

        #expect(row.offer?.method == "smartid-code")
        #expect(row.action == .login(method: "smartid-code", binding: "native"))
    }

    @Test func noSupportedOfferOpensDashboard() throws {
        let row = try #require(
            ServiceRows.make(from: [
                makeService(
                    service: "only-widget",
                    title: "Only widget",
                    state: "not_connected",
                    reason: "expired",
                    offers: [
                        makeOffer(method: "smartid-qr", surface: "widget"),
                        makeOffer(method: "smartid-code", surface: "redirect"),
                    ]
                ),
            ]).first
        )

        #expect(row.offer == nil)
        #expect(row.action == .openDashboard)
    }

    @Test func unsettledReasonIsAnEndedLogin() throws {
        let unsettled = makeService(
            service: "health",
            title: "Terviseportaal",
            state: "not_connected",
            reason: "unsettled",
            offers: [makeOffer(method: "smartid-qr", surface: "qr-link")]
        )
        let rows = ServiceRows.make(from: [unsettled])
        let row = try #require(rows.first)

        #expect(row.kind == .loginEnded)
        #expect(row.text == "login ended")
        #expect(row.action == .login(method: "smartid-qr", binding: "govsso"))
        #expect(IconRules.state(brokerRunning: true, rows: rows) == .loginEnded)
    }

    @Test func lockedIconTakesPrecedenceOverServiceRows() throws {
        let expired = makeService(
            service: "health",
            title: "Terviseportaal",
            state: "not_connected",
            reason: "expired"
        )
        #expect(
            IconRules.state(
                brokerRunning: true,
                services: [expired],
                timeZone: TimeZone(secondsFromGMT: 0)!,
                brokerLocked: true
            ) == .locked
        )
        #expect(
            IconRules.state(
                brokerRunning: false,
                services: [expired],
                timeZone: TimeZone(secondsFromGMT: 0)!,
                brokerLocked: true
            ) == .brokerDown
        )
    }

    @Test func iconState() throws {
        let expired = makeService(
            service: "health",
            title: "Terviseportaal",
            state: "not_connected",
            reason: "expired"
        )
        let never = makeService(
            service: "emta",
            title: "e-MTA",
            state: "not_connected",
            reason: "never"
        )
        let connected = makeService(
            service: "eesti",
            title: "eesti.ee",
            state: "connected",
            expiresAt: "2026-12-15T12:00:00Z"
        )
        let recovering = makeService(
            service: "recover",
            title: "Recover",
            state: "recovering"
        )
        let loggingIn = makeService(
            service: "login",
            title: "Login",
            state: "logging_in"
        )

        #expect(
            IconRules.state(
                brokerRunning: false,
                rows: ServiceRows.make(from: [expired])
            ) == .brokerDown
        )
        #expect(
            IconRules.state(
                brokerRunning: true,
                rows: ServiceRows.make(from: [never, connected, recovering, loggingIn])
            ) == .allFine
        )
        #expect(
            IconRules.state(
                brokerRunning: true,
                rows: ServiceRows.make(from: [never, expired])
            ) == .loginEnded
        )
        #expect(
            IconRules.state(
                brokerRunning: true,
                services: [never, connected, recovering, loggingIn]
            ) == .allFine
        )
    }
}
