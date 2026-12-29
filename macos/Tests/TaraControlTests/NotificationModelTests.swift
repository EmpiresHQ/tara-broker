import Foundation
import Testing
@testable import TaraControl

@Suite("Notification rules")
struct NotificationModelTests {
    @Test func twoLoginsEndingTogetherAreOneNotificationAndNotRepeated() {
        let store = MemoryNotifiedStore()
        let model = NotificationModel(store: store)
        let services = [
            makeService(
                service: "health",
                title: "Terviseportaal",
                state: "not_connected",
                reason: "expired"
            ),
            makeService(
                service: "eesti",
                title: "eesti.ee",
                state: "not_connected",
                reason: "unreadable"
            ),
        ]

        let notes = model.servicesUpdated(services)
        #expect(notes == [
            AppNotification(
                kind: .loginEnded,
                message: "Login ended: Terviseportaal, eesti.ee"
            ),
        ])
        #expect(store.snapshot.endedServices == Set(["health", "eesti"]))
        #expect(store.snapshot.versions.isEmpty)
        #expect(model.servicesUpdated(services).isEmpty)
    }

    @Test func endedIsRememberedAcrossRestartAndOnlyResetByConnected() {
        let store = MemoryNotifiedStore()
        let expired = makeService(
            service: "health",
            title: "Terviseportaal",
            state: "not_connected",
            reason: "expired"
        )
        let connected = makeService(
            service: "health",
            title: "Terviseportaal",
            state: "connected",
            expiresAt: "2026-12-15T12:00:00Z"
        )

        let first = NotificationModel(store: store)
        #expect(first.servicesUpdated([expired]).count == 1)
        #expect(first.servicesUpdated([expired]).isEmpty)

        let restarted = NotificationModel(store: store)
        #expect(restarted.servicesUpdated([expired]).isEmpty)

        #expect(restarted.servicesUpdated([connected]).isEmpty)
        #expect(store.snapshot.endedServices.isEmpty)

        let notes = restarted.servicesUpdated([expired])
        #expect(notes == [
            AppNotification(kind: .loginEnded, message: "Login ended: Terviseportaal"),
        ])
        #expect(restarted.servicesUpdated([expired]).isEmpty)
    }

    @Test func neverConnectedIsNotAnEndedLogin() {
        let store = MemoryNotifiedStore()
        let model = NotificationModel(store: store)
        let never = makeService(
            service: "emta",
            title: "e-MTA",
            state: "not_connected",
            reason: "never"
        )
        let older = makeService(
            service: "old",
            title: "Older",
            state: "not_connected",
            reason: ""
        )

        #expect(model.servicesUpdated([never, older]).isEmpty)
        #expect(store.snapshot.endedServices.isEmpty)
    }

    @Test func unsettledReasonEndsLoginAndNotifies() {
        let store = MemoryNotifiedStore()
        let model = NotificationModel(store: store)
        let unsettled = makeService(
            service: "health",
            title: "Terviseportaal",
            state: "not_connected",
            reason: "unsettled"
        )

        let notes = model.servicesUpdated([unsettled])
        #expect(notes == [
            AppNotification(kind: .loginEnded, message: "Login ended: Terviseportaal"),
        ])
        #expect(store.snapshot.endedServices == Set(["health"]))
        #expect(model.servicesUpdated([unsettled]).isEmpty)
    }

    @Test func recoveringLoggingInAndBrokerDownKeepHistory() {
        let store = MemoryNotifiedStore()
        let model = NotificationModel(store: store)
        let expired = makeService(
            service: "health",
            title: "Terviseportaal",
            state: "not_connected",
            reason: "expired"
        )
        let recovering = makeService(
            service: "health",
            title: "Terviseportaal",
            state: "recovering"
        )
        let loggingIn = makeService(
            service: "health",
            title: "Terviseportaal",
            state: "logging_in"
        )

        #expect(model.servicesUpdated([expired]).count == 1)
        #expect(model.servicesUpdated([recovering]).isEmpty)
        #expect(store.snapshot.endedServices == Set(["health"]))
        #expect(model.servicesUpdated([loggingIn]).isEmpty)
        #expect(store.snapshot.endedServices == Set(["health"]))
        #expect(model.servicesUpdated(nil).isEmpty)
        #expect(store.snapshot.endedServices == Set(["health"]))
        #expect(model.servicesUpdated([expired]).isEmpty)
    }

    @Test func userDefaultsStoreRemembersAcrossRestart() {
        let suite = "tara-notified-test-\(UUID().uuidString)"
        guard let defaults = UserDefaults(suiteName: suite) else {
            Issue.record("could not open test defaults")
            return
        }
        defer { defaults.removePersistentDomain(forName: suite) }
        let expired = makeService(
            service: "health",
            title: "Terviseportaal",
            state: "not_connected",
            reason: "expired"
        )
        let about = makeAbout(latest: "v1.1.0", newer: true)
        let store = UserDefaultsNotifiedStateStore(defaults: defaults, key: "test.notified")
        let first = NotificationModel(store: store)

        #expect(first.servicesUpdated([expired]).count == 1)
        #expect(first.aboutUpdated(about).count == 1)
        #expect(store.load().endedServices == Set(["health"]))
        #expect(store.load().versions == Set(["v1.1.0"]))

        let restartedStore = UserDefaultsNotifiedStateStore(defaults: defaults, key: "test.notified")
        let restarted = NotificationModel(store: restartedStore)
        #expect(restarted.servicesUpdated([expired]).isEmpty)
        #expect(restarted.aboutUpdated(about).isEmpty)
    }

    @Test func brokerLockedNotifiesOnceAndResetsAfterUnlock() {
        let store = MemoryNotifiedStore()
        let model = NotificationModel(store: store)
        let locked = makeService(
            service: "health",
            title: "Terviseportaal",
            state: "not_connected",
            reason: "never",
            locked: true
        )
        let unlocked = makeService(
            service: "health",
            title: "Terviseportaal",
            state: "connected",
            expiresAt: "2026-12-15T12:00:00Z"
        )

        #expect(model.servicesUpdated([locked]) == [
            AppNotification(
                kind: .brokerLocked,
                message: "The broker is locked. Enter the password in Tara."
            ),
        ])
        #expect(store.snapshot.lockedNotified == true)
        #expect(model.servicesUpdated([locked]).isEmpty)

        #expect(model.servicesUpdated([unlocked]).isEmpty)
        #expect(store.snapshot.lockedNotified == false)

        #expect(model.servicesUpdated([locked]).count == 1)
        #expect(store.snapshot.lockedNotified == true)
    }

    @Test func unlockBeforeLockedDeliveryDoesNotSuppressNextLock() {
        let store = MemoryNotifiedStore()
        let model = NotificationModel(store: store)
        let locked = makeService(
            service: "health",
            title: "Terviseportaal",
            state: "not_connected",
            reason: "never",
            locked: true
        )
        let unlocked = makeService(
            service: "health",
            title: "Terviseportaal",
            state: "connected",
            expiresAt: "2026-12-15T12:00:00Z"
        )

        model.observe(services: [locked], about: nil, locked: true)
        let alerts = model.takePendingAlerts()
        #expect(alerts.count == 1)
        guard let alert = alerts.first else {
            return
        }
        guard let revalidated = model.revalidate(alert) else {
            Issue.record("the locked alert was not revalidated")
            return
        }

        model.observe(services: [unlocked], about: nil, locked: false)
        model.accept(revalidated)
        #expect(store.snapshot.lockedNotified == false)

        model.observe(services: [locked], about: nil, locked: true)
        let fresh = model.takePendingAlerts()
        #expect(fresh.count == 1)
        #expect(fresh.first?.notification.kind == .brokerLocked)
        #expect(store.snapshot.lockedNotified == false)
    }

    @Test func newVersionNotifiesOnceForEachLatestValue() {
        let store = MemoryNotifiedStore()
        let model = NotificationModel(store: store)

        let first = model.aboutUpdated(
            makeAbout(latest: "v1.1.0", newer: true)
        )
        #expect(first == [
            AppNotification(kind: .versionAvailable, message: "New version available: v1.1.0"),
        ])
        #expect(model.aboutUpdated(makeAbout(latest: "v1.1.0", newer: true)).isEmpty)
        #expect(model.aboutUpdated(makeAbout(latest: "v1.2.0", newer: false)).isEmpty)
        #expect(store.snapshot.versions == Set(["v1.1.0"]))

        let second = model.aboutUpdated(
            makeAbout(latest: "v1.2.0", newer: true)
        )
        #expect(second == [
            AppNotification(kind: .versionAvailable, message: "New version available: v1.2.0"),
        ])
        #expect(store.snapshot.versions == Set(["v1.1.0", "v1.2.0"]))
        #expect(model.aboutUpdated(makeAbout(latest: "v1.1.0", newer: true)).isEmpty)

        let restarted = NotificationModel(store: store)
        #expect(restarted.aboutUpdated(makeAbout(latest: "v1.2.0", newer: true)).isEmpty)
        #expect(restarted.aboutUpdated(nil).isEmpty)
    }
}
