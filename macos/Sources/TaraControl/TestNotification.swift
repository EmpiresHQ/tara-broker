import Foundation

public enum TestNotification {
    public static let message = "Tara test notification"

    @discardableResult
    public static func run(center: any NotificationCenterClient) async -> Bool {
        var allowed = await center.currentAuthorization()
        if !allowed {
            allowed = await center.requestAuthorization()
        }
        guard allowed else {
            return false
        }
        do {
            try await center.deliver(
                AppNotification(kind: .test, message: message)
            )
            return true
        } catch {
            return false
        }
    }
}
