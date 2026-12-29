import Foundation

public enum ServiceRowKind: Equatable, Sendable {
    case connected
    case recovering
    case loggingIn
    case loginEnded
    case notConnected
}

public enum ServiceRowAction: Equatable, Sendable {
    case login(method: String, binding: String)
    case openDashboard
    case none
}

public struct ServiceRow: Equatable, Sendable {
    public let service: String
    public let title: String
    public let kind: ServiceRowKind
    public let text: String
    public let action: ServiceRowAction
    public let offer: LoginOffer?
    public let expiresAt: String

    public init(
        service: String,
        title: String,
        kind: ServiceRowKind,
        text: String,
        action: ServiceRowAction,
        offer: LoginOffer? = nil,
        expiresAt: String = ""
    ) {
        self.service = service
        self.title = title
        self.kind = kind
        self.text = text
        self.action = action
        self.offer = offer
        self.expiresAt = expiresAt
    }
}

public enum ServiceRows {
    public static func make(from statuses: [ServiceStatus], timeZone: TimeZone = .current) -> [ServiceRow] {
        var rows: [ServiceRow] = []
        rows.reserveCapacity(statuses.count)
        for status in statuses {
            guard let kind = kind(for: status) else {
                continue
            }
            let text: String
            let offer: LoginOffer?
            let action: ServiceRowAction
            switch kind {
            case .connected:
                if let date = TaraTime.parse(status.expiresAt) {
                    text = "connected until \(TaraTime.hourMinute(date, timeZone: timeZone))"
                } else {
                    text = "connected"
                }
                offer = nil
                action = .none
            case .recovering:
                text = "reconnecting"
                offer = nil
                action = .none
            case .loggingIn:
                text = "login in progress"
                offer = nil
                action = .none
            case .loginEnded, .notConnected:
                text = kind == .loginEnded ? "login ended" : "not connected"
                let chosen = chooseOffer(from: status.offers)
                offer = chosen
                if let chosen {
                    action = .login(method: chosen.method, binding: chosen.binding)
                } else {
                    action = .openDashboard
                }
            }
            rows.append(
                ServiceRow(
                    service: status.service,
                    title: status.title,
                    kind: kind,
                    text: text,
                    action: action,
                    offer: offer,
                    expiresAt: status.expiresAt
                )
            )
        }
        return rows
    }

    public static func chooseOffer(from offers: [LoginOffer]) -> LoginOffer? {
        for offer in offers {
            switch offer.surface {
            case "qr-link", "qr-png", "compare":
                return offer
            default:
                continue
            }
        }
        return nil
    }

    static func kind(for status: ServiceStatus) -> ServiceRowKind? {
        switch status.state {
        case "disabled":
            return nil
        case "connected":
            return .connected
        case "recovering":
            return .recovering
        case "logging_in":
            return .loggingIn
        case "not_connected":
            if status.reason == "expired" || status.reason == "unreadable" ||
                status.reason == "unsettled" {
                return .loginEnded
            }
            return .notConnected
        default:
            return .notConnected
        }
    }
}

public enum IconState: Equatable, Sendable {
    case brokerDown
    case locked
    case loginEnded
    case allFine
}

public enum IconRules {
    public static func state(
        brokerRunning: Bool,
        rows: [ServiceRow],
        brokerLocked: Bool = false
    ) -> IconState {
        guard brokerRunning else {
            return .brokerDown
        }
        if brokerLocked {
            return .locked
        }
        if rows.contains(where: { $0.kind == .loginEnded }) {
            return .loginEnded
        }
        return .allFine
    }

    public static func state(
        brokerRunning: Bool,
        services: [ServiceStatus],
        timeZone: TimeZone = .current,
        brokerLocked: Bool = false
    ) -> IconState {
        state(
            brokerRunning: brokerRunning,
            rows: ServiceRows.make(from: services, timeZone: timeZone),
            brokerLocked: brokerLocked
        )
    }
}
