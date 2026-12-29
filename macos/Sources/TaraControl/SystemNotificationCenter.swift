import Foundation
import UserNotifications

public final class SystemNotificationCenter: NSObject, NotificationCenterClient, UNUserNotificationCenterDelegate, @unchecked Sendable {
    private let center: UNUserNotificationCenter?
    private let lock = NSLock()
    private var handler: (@Sendable (AppNotification.Kind) -> Void)?

    public override init() {
        let bundle = Bundle.main
        let insideAppBundle = bundle.bundleIdentifier != nil && bundle.bundleURL.pathExtension == "app"
        if insideAppBundle {
            self.center = UNUserNotificationCenter.current()
        } else {
            self.center = nil
        }
        super.init()
        center?.delegate = self
    }

    public var isAvailable: Bool {
        center != nil
    }

    public func requestAuthorization() async -> Bool {
        guard let center = self.center else {
            return false
        }
        return await withCheckedContinuation { continuation in
            center.requestAuthorization(options: [.alert, .sound]) { granted, _ in
                continuation.resume(returning: granted)
            }
        }
    }

    public func currentAuthorization() async -> Bool {
        guard let center = self.center else {
            return false
        }
        return await withCheckedContinuation { continuation in
            center.getNotificationSettings { settings in
                continuation.resume(returning: settings.authorizationStatus == .authorized)
            }
        }
    }

    public func deliver(_ notification: AppNotification) async throws {
        guard let center = self.center else {
            throw NotificationCenterError.unavailable
        }
        let content = UNMutableNotificationContent()
        content.title = "Tara"
        content.body = notification.message
        let request = UNNotificationRequest(
            identifier: Self.identifier(for: notification.kind),
            content: content,
            trigger: nil
        )
        try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<Void, Error>) in
            center.add(request) { error in
                if let error {
                    continuation.resume(throwing: error)
                } else {
                    continuation.resume()
                }
            }
        }
    }

    public func setOnClick(_ handler: (@Sendable (AppNotification.Kind) -> Void)?) {
        lock.lock()
        self.handler = handler
        lock.unlock()
    }

    public func userNotificationCenter(
        _ center: UNUserNotificationCenter,
        willPresent notification: UNNotification,
        withCompletionHandler completionHandler: @escaping (UNNotificationPresentationOptions) -> Void
    ) {
        completionHandler([.banner, .sound])
    }

    public func userNotificationCenter(
        _ center: UNUserNotificationCenter,
        didReceive response: UNNotificationResponse,
        withCompletionHandler completionHandler: @escaping () -> Void
    ) {
        if let kind = Self.kind(for: response.notification.request.identifier) {
            lock.lock()
            let current = handler
            lock.unlock()
            current?(kind)
        }
        completionHandler()
    }

    private static func identifier(for kind: AppNotification.Kind) -> String {
        switch kind {
        case .loginEnded:
            return "tara.loginEnded"
        case .versionAvailable:
            return "tara.versionAvailable"
        case .brokerLocked:
            return "tara.brokerLocked"
        case .test:
            return "tara.test"
        }
    }

    private static func kind(for identifier: String) -> AppNotification.Kind? {
        switch identifier {
        case "tara.loginEnded":
            return .loginEnded
        case "tara.versionAvailable":
            return .versionAvailable
        case "tara.brokerLocked":
            return .brokerLocked
        case "tara.test":
            return .test
        default:
            return nil
        }
    }
}
