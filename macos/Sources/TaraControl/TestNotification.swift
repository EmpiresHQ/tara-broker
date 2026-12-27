import Foundation

public enum TestNotificationFailure: Error, Equatable, Sendable {
    case noAppBundle
    case denied
    case deliveryFailed

    public var message: String {
        switch self {
        case .noAppBundle:
            return "Tara is not running from an app bundle, so macOS cannot show notifications."
        case .denied:
            return NotificationGuidance.message
        case .deliveryFailed:
            return "The notification could not be delivered."
        }
    }
}

public enum TestNotificationOutcome: Equatable, Sendable {
    case shown
    case failed(TestNotificationFailure)

    public var failure: TestNotificationFailure? {
        if case let .failed(failure) = self {
            return failure
        }
        return nil
    }

    public var failureReason: String? {
        failure?.message
    }
}

public enum TestNotification {
    public static let message = "Tara test notification"

    @discardableResult
    public static func run(center: any NotificationCenterClient) async -> TestNotificationOutcome {
        guard center.isAvailable else {
            return .failed(.noAppBundle)
        }
        var allowed = await center.currentAuthorization()
        if !allowed {
            allowed = await center.requestAuthorization()
        }
        guard allowed else {
            return .failed(.denied)
        }
        do {
            try await center.deliver(
                AppNotification(kind: .test, message: message)
            )
            return .shown
        } catch {
            return .failed(.deliveryFailed)
        }
    }
}
