import Foundation

public struct LoginOffer: Decodable, Equatable, Sendable {
    public let binding: String
    public let provider: String
    public let method: String
    public let input: String
    public let surface: String
    public let storedPush: Bool

    enum CodingKeys: String, CodingKey {
        case binding
        case provider
        case method
        case input
        case surface
        case storedPush = "stored_push"
    }

    public init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        binding = try container.decodeIfPresent(String.self, forKey: .binding) ?? ""
        provider = try container.decodeIfPresent(String.self, forKey: .provider) ?? ""
        method = try container.decodeIfPresent(String.self, forKey: .method) ?? ""
        input = try container.decodeIfPresent(String.self, forKey: .input) ?? ""
        surface = try container.decodeIfPresent(String.self, forKey: .surface) ?? ""
        storedPush = try container.decodeIfPresent(Bool.self, forKey: .storedPush) ?? false
    }
}

public struct ServiceStatus: Decodable, Equatable, Sendable, Identifiable {
    public let service: String
    public let title: String
    public let state: String
    public let expiresAt: String
    public let lastError: String
    public let reason: String
    public let offers: [LoginOffer]
    public let locked: Bool
    public let lockedMessage: String

    public var id: String { service }

    enum CodingKeys: String, CodingKey {
        case service
        case title
        case state
        case expiresAt = "expires_at"
        case lastError = "last_error"
        case reason
        case offers
        case locked
        case lockedMessage = "locked_message"
    }

    public init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        service = try container.decodeIfPresent(String.self, forKey: .service) ?? ""
        title = try container.decodeIfPresent(String.self, forKey: .title) ?? ""
        state = try container.decodeIfPresent(String.self, forKey: .state) ?? ""
        expiresAt = try container.decodeIfPresent(String.self, forKey: .expiresAt) ?? ""
        lastError = try container.decodeIfPresent(String.self, forKey: .lastError) ?? ""
        reason = try container.decodeIfPresent(String.self, forKey: .reason) ?? ""
        offers = try container.decodeIfPresent([LoginOffer].self, forKey: .offers) ?? []
        locked = try container.decodeIfPresent(Bool.self, forKey: .locked) ?? false
        lockedMessage = try container.decodeIfPresent(String.self, forKey: .lockedMessage) ?? ""
    }
}

public struct LoginEvent: Decodable, Equatable, Sendable {
    public let attemptID: String?
    public let binding: String?
    public let provider: String?
    public let method: String?
    public let state: String
    public let surface: String?
    public let revision: UInt64?
    public let deadline: String?
    public let frameUntil: String?
    public let deviceLink: String?
    public let qrPNG: String?
    public let controlCode: String?
    public let browserRequired: Bool?
    public let browserURL: String?
    public let code: String?
    public let error: String?

    enum CodingKeys: String, CodingKey {
        case attemptID = "attempt_id"
        case binding
        case provider
        case method
        case state
        case surface
        case revision
        case deadline
        case frameUntil = "frame_until"
        case deviceLink = "device_link"
        case qrPNG = "qr_png"
        case controlCode = "control_code"
        case browserRequired = "browser_required"
        case browserURL = "browser_url"
        case code
        case error
    }

    public init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        attemptID = try container.decodeIfPresent(String.self, forKey: .attemptID)
        binding = try container.decodeIfPresent(String.self, forKey: .binding)
        provider = try container.decodeIfPresent(String.self, forKey: .provider)
        method = try container.decodeIfPresent(String.self, forKey: .method)
        state = try container.decodeIfPresent(String.self, forKey: .state) ?? ""
        surface = try container.decodeIfPresent(String.self, forKey: .surface)
        revision = try container.decodeIfPresent(UInt64.self, forKey: .revision)
        deadline = try container.decodeIfPresent(String.self, forKey: .deadline)
        frameUntil = try container.decodeIfPresent(String.self, forKey: .frameUntil)
        deviceLink = try container.decodeIfPresent(String.self, forKey: .deviceLink)
        qrPNG = try container.decodeIfPresent(String.self, forKey: .qrPNG)
        controlCode = try container.decodeIfPresent(String.self, forKey: .controlCode)
        browserRequired = try container.decodeIfPresent(Bool.self, forKey: .browserRequired)
        browserURL = try container.decodeIfPresent(String.self, forKey: .browserURL)
        code = try container.decodeIfPresent(String.self, forKey: .code)
        error = try container.decodeIfPresent(String.self, forKey: .error)
    }
}

public struct About: Decodable, Equatable, Sendable {
    public let version: String
    public let latest: String
    public let newer: Bool
    public let dashboardURL: String

    enum CodingKeys: String, CodingKey {
        case version
        case latest
        case newer
        case dashboardURL = "dashboard_url"
    }

    public init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        version = try container.decodeIfPresent(String.self, forKey: .version) ?? ""
        latest = try container.decodeIfPresent(String.self, forKey: .latest) ?? ""
        newer = try container.decodeIfPresent(Bool.self, forKey: .newer) ?? false
        dashboardURL = try container.decodeIfPresent(String.self, forKey: .dashboardURL) ?? ""
    }
}

public enum UnlockStatus: Equatable, Sendable {
    case unlocked
    case wrongPassword
    case wait(seconds: Int)
    case noPassword
    case recoveryNeeded
}

public enum ControlError: Error, Equatable, Sendable, LocalizedError {
    case brokerNotRunning
    case timedOut
    case refused(status: Int, message: String)
    case socketPathTooLong
    case invalidResponse(String)

    public var errorDescription: String? {
        switch self {
        case .brokerNotRunning:
            return "The broker is not running."
        case .timedOut:
            return "The broker did not respond."
        case let .refused(status, message):
            return "The broker refused the request (HTTP \(status)): \(message)"
        case .socketPathTooLong:
            return "The control socket path is too long."
        case let .invalidResponse(reason):
            return "Invalid answer from the broker: \(reason)"
        }
    }
}
