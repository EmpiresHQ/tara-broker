import AppKit
import TaraControl

@main
struct TaraApp {
    @MainActor
    static func main() {
        let application = NSApplication.shared
        application.setActivationPolicy(.accessory)
        application.run()
    }
}
