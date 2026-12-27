import Foundation

public struct NotifiedState: Equatable, Sendable {
    public var endedServices: Set<String>
    public var versions: Set<String>

    public init(endedServices: Set<String> = [], versions: Set<String> = []) {
        self.endedServices = endedServices
        self.versions = versions
    }
}

public protocol NotifiedStateStore {
    func load() -> NotifiedState
    func save(_ state: NotifiedState)
}

public struct AppNotification: Equatable, Sendable {
    public enum Kind: Equatable, Sendable {
        case loginEnded
        case versionAvailable
    }

    public let kind: Kind
    public let message: String

    public init(kind: Kind, message: String) {
        self.kind = kind
        self.message = message
    }
}

public final class NotificationModel {
    private let store: NotifiedStateStore
    private var state: NotifiedState

    public init(store: NotifiedStateStore) {
        self.store = store
        self.state = store.load()
    }

    @discardableResult
    public func servicesUpdated(_ services: [ServiceStatus]?) -> [AppNotification] {
        guard let services else {
            return []
        }
        var changed = false
        var newlyEnded: [String] = []
        for status in services {
            guard let kind = ServiceRows.kind(for: status) else {
                continue
            }
            switch kind {
            case .connected:
                if state.endedServices.remove(status.service) != nil {
                    changed = true
                }
            case .loginEnded:
                if !state.endedServices.contains(status.service) {
                    state.endedServices.insert(status.service)
                    changed = true
                    newlyEnded.append(status.title.isEmpty ? status.service : status.title)
                }
            case .recovering, .loggingIn, .notConnected:
                break
            }
        }
        if changed {
            store.save(state)
        }
        guard !newlyEnded.isEmpty else {
            return []
        }
        return [
            AppNotification(
                kind: .loginEnded,
                message: "Login ended: \(newlyEnded.joined(separator: ", "))"
            )
        ]
    }

    @discardableResult
    public func aboutUpdated(_ about: About?) -> [AppNotification] {
        guard let about, about.newer, !about.latest.isEmpty else {
            return []
        }
        if state.versions.contains(about.latest) {
            return []
        }
        state.versions.insert(about.latest)
        store.save(state)
        return [
            AppNotification(
                kind: .versionAvailable,
                message: "New version available: \(about.latest)"
            )
        ]
    }
}
