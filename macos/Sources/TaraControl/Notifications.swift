import Foundation

public struct NotifiedState: Equatable, Sendable {
    public var endedServices: Set<String>
    public var versions: Set<String>
    public var lockedNotified: Bool

    public init(
        endedServices: Set<String> = [],
        versions: Set<String> = [],
        lockedNotified: Bool = false
    ) {
        self.endedServices = endedServices
        self.versions = versions
        self.lockedNotified = lockedNotified
    }
}

public protocol NotifiedStateStore {
    func load() -> NotifiedState
    func save(_ state: NotifiedState)
}

public struct UserDefaultsNotifiedStateStore: NotifiedStateStore {
    private let defaults: UserDefaults
    private let key: String

    public init(defaults: UserDefaults = .standard, key: String = "tara.notified") {
        self.defaults = defaults
        self.key = key
    }

    public func load() -> NotifiedState {
        guard let data = defaults.data(forKey: key),
              let stored = try? JSONDecoder().decode(Stored.self, from: data) else {
            return NotifiedState()
        }
        return NotifiedState(
            endedServices: Set(stored.endedServices),
            versions: Set(stored.versions),
            lockedNotified: stored.lockedNotified ?? false
        )
    }

    public func save(_ state: NotifiedState) {
        let stored = Stored(
            endedServices: state.endedServices.sorted(),
            versions: state.versions.sorted(),
            lockedNotified: state.lockedNotified
        )
        guard let data = try? JSONEncoder().encode(stored) else {
            return
        }
        defaults.set(data, forKey: key)
    }

    private struct Stored: Codable {
        let endedServices: [String]
        let versions: [String]
        let lockedNotified: Bool?
    }
}

public enum NotificationCenterError: Error, Equatable, Sendable {
    case unavailable
}

public enum NotificationGuidance {
    public static let message =
        "Notifications are not allowed. Allow them in System Settings > Notifications > Tara."
    public static let settingsURL = URL(
        string: "x-apple.systempreferences:com.apple.Notifications-Settings.extension"
    )!
}

public protocol NotificationCenterClient: Sendable {
    var isAvailable: Bool { get }
    func requestAuthorization() async -> Bool
    func currentAuthorization() async -> Bool
    func deliver(_ notification: AppNotification) async throws
    func setOnClick(_ handler: (@Sendable (AppNotification.Kind) -> Void)?)
}

public struct AppNotification: Equatable, Sendable {
    public enum Kind: Equatable, Sendable {
        case loginEnded
        case versionAvailable
        case brokerLocked
        case test
    }

    public let kind: Kind
    public let message: String

    public init(kind: Kind, message: String) {
        self.kind = kind
        self.message = message
    }
}

struct PendingAlert: Equatable, Sendable {
    let notification: AppNotification
    let services: [String]
    let version: String?
}

private struct PendingLogin {
    let service: String
    let title: String
}

public final class NotificationModel {
    private let store: NotifiedStateStore
    private var state: NotifiedState
    private var pendingLogins: [PendingLogin] = []
    private var pendingVersions: [String] = []
    private var pendingLocked = false
    private var loginInFlight = false
    private var versionInFlight: String?
    private var lockedInFlight = false

    public init(store: NotifiedStateStore) {
        self.store = store
        self.state = store.load()
    }

    func observe(services: [ServiceStatus]?, about: About?, locked: Bool = false) {
        observeServices(services)
        observeAbout(about)
        let isLocked = locked || (services?.contains(where: { $0.locked }) ?? false)
        observeLock(isLocked)
    }

    func takePendingAlerts() -> [PendingAlert] {
        var alerts: [PendingAlert] = []
        if !loginInFlight, !pendingLogins.isEmpty {
            loginInFlight = true
            alerts.append(loginAlert())
        }
        if versionInFlight == nil, let version = pendingVersions.first {
            versionInFlight = version
            alerts.append(versionAlert(version))
        }
        if !lockedInFlight, pendingLocked {
            lockedInFlight = true
            alerts.append(lockedAlert())
        }
        return alerts
    }

    func revalidate(_ alert: PendingAlert) -> PendingAlert? {
        switch alert.notification.kind {
        case .loginEnded:
            guard loginInFlight else {
                return nil
            }
            guard !pendingLogins.isEmpty else {
                loginInFlight = false
                return nil
            }
            return loginAlert()
        case .versionAvailable:
            guard let version = alert.version, versionInFlight == version else {
                return nil
            }
            if state.versions.contains(version) || !pendingVersions.contains(version) {
                versionInFlight = nil
                return nil
            }
            return versionAlert(version)
        case .brokerLocked:
            guard lockedInFlight else {
                return nil
            }
            guard pendingLocked else {
                lockedInFlight = false
                return nil
            }
            return lockedAlert()
        case .test:
            return nil
        }
    }

    func accept(_ alert: PendingAlert) {
        switch alert.notification.kind {
        case .loginEnded:
            let stillPending = Set(pendingLogins.map(\.service))
            let accepted = Set(alert.services).intersection(stillPending)
            pendingLogins.removeAll { accepted.contains($0.service) }
            if !accepted.isEmpty {
                state.endedServices.formUnion(accepted)
                store.save(state)
            }
            loginInFlight = false
        case .versionAvailable:
            guard let version = alert.version else {
                return
            }
            pendingVersions.removeAll { $0 == version }
            if !state.versions.contains(version) {
                state.versions.insert(version)
                store.save(state)
            }
            if versionInFlight == version {
                versionInFlight = nil
            }
        case .brokerLocked:
            let accepted = pendingLocked
            pendingLocked = false
            lockedInFlight = false
            if accepted, !state.lockedNotified {
                state.lockedNotified = true
                store.save(state)
            }
        case .test:
            return
        }
    }

    func release(_ alert: PendingAlert) {
        switch alert.notification.kind {
        case .loginEnded:
            loginInFlight = false
        case .versionAvailable:
            if versionInFlight == alert.version {
                versionInFlight = nil
            }
        case .brokerLocked:
            lockedInFlight = false
        case .test:
            return
        }
    }

    @discardableResult
    public func servicesUpdated(_ services: [ServiceStatus]?, locked: Bool = false) -> [AppNotification] {
        observeServices(services)
        let isLocked = locked || (services?.contains(where: { $0.locked }) ?? false)
        observeLock(isLocked)
        var notifications: [AppNotification] = []
        if !pendingLogins.isEmpty {
            let alert = loginAlert()
            accept(alert)
            notifications.append(alert.notification)
        }
        if !pendingLocked {
            return notifications
        }
        lockedInFlight = true
        if let alert = revalidate(lockedAlert()) {
            accept(alert)
            notifications.append(alert.notification)
        }
        return notifications
    }

    @discardableResult
    public func aboutUpdated(_ about: About?) -> [AppNotification] {
        observeAbout(about)
        guard let version = pendingVersions.first else {
            return []
        }
        let alert = versionAlert(version)
        accept(alert)
        return [alert.notification]
    }

    private func observeServices(_ services: [ServiceStatus]?) {
        guard let services else {
            return
        }
        var changed = false
        for status in services {
            guard let kind = ServiceRows.kind(for: status) else {
                continue
            }
            switch kind {
            case .connected:
                if state.endedServices.remove(status.service) != nil {
                    changed = true
                }
                pendingLogins.removeAll { $0.service == status.service }
            case .loginEnded:
                if state.endedServices.contains(status.service) {
                    continue
                }
                if !pendingLogins.contains(where: { $0.service == status.service }) {
                    let title = status.title.isEmpty ? status.service : status.title
                    pendingLogins.append(PendingLogin(service: status.service, title: title))
                }
            case .recovering, .loggingIn, .notConnected:
                break
            }
        }
        if changed {
            store.save(state)
        }
    }

    private func observeAbout(_ about: About?) {
        guard let about, about.newer, !about.latest.isEmpty else {
            return
        }
        if state.versions.contains(about.latest) || pendingVersions.contains(about.latest) {
            return
        }
        pendingVersions.append(about.latest)
    }

    private func observeLock(_ locked: Bool) {
        if locked {
            if !state.lockedNotified, !pendingLocked, !lockedInFlight {
                pendingLocked = true
            }
            return
        }
        pendingLocked = false
        if state.lockedNotified {
            state.lockedNotified = false
            store.save(state)
        }
    }

    private func loginAlert() -> PendingAlert {
        let services = pendingLogins.map(\.service)
        let titles = pendingLogins.map(\.title)
        return PendingAlert(
            notification: AppNotification(
                kind: .loginEnded,
                message: "Login ended: \(titles.joined(separator: ", "))"
            ),
            services: services,
            version: nil
        )
    }

    private func versionAlert(_ version: String) -> PendingAlert {
        PendingAlert(
            notification: AppNotification(
                kind: .versionAvailable,
                message: "New version available: \(version)"
            ),
            services: [],
            version: version
        )
    }

    private func lockedAlert() -> PendingAlert {
        PendingAlert(
            notification: AppNotification(
                kind: .brokerLocked,
                message: "The broker is locked. Enter the password in Tara."
            ),
            services: [],
            version: nil
        )
    }
}
