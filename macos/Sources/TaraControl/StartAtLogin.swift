import Foundation

public enum TaraAppInfo {
    public static let bundleIdentifier = "com.empireshq.tara"
    public static let name = "Tara"
    public static let launchAgentLabel = "com.empireshq.tara.launchagent"
}

public enum StartAtLoginPaths {
    public static func appPath(forBundle bundleURL: URL) -> String? {
        appPath(forBundlePath: bundleURL.standardizedFileURL.path)
    }

    public static func appPath(forBundlePath bundlePath: String) -> String? {
        let normalized = URL(fileURLWithPath: bundlePath).standardizedFileURL
        guard normalized.pathExtension == "app" else {
            return nil
        }
        let path = normalized.path
        let parts = path.split(separator: "/").map(String.init)
        guard parts.count >= 4 else {
            return path
        }
        let suffix = Array(parts.suffix(4))
        guard suffix[0] == "Cellar", suffix[1] == "tara-broker", suffix[3] == "Tara.app" else {
            return path
        }
        let prefixParts = parts.dropLast(4)
        if prefixParts.isEmpty {
            return "/opt/tara-broker/Tara.app"
        }
        return "/" + prefixParts.joined(separator: "/") + "/opt/tara-broker/Tara.app"
    }
}

public protocol LaunchAgentWriting {
    var plistURL: URL { get }
    func plistExists() -> Bool
    func writePlist(appPath: String) throws
}

public final class FileLaunchAgentWriter: LaunchAgentWriting {
    public let plistURL: URL
    private let label: String
    private let fileManager: FileManager

    public init(
        homeDirectory: URL = FileManager.default.homeDirectoryForCurrentUser,
        label: String = TaraAppInfo.launchAgentLabel,
        fileManager: FileManager = .default
    ) {
        self.label = label
        self.fileManager = fileManager
        self.plistURL = homeDirectory
            .appendingPathComponent("Library", isDirectory: true)
            .appendingPathComponent("LaunchAgents", isDirectory: true)
            .appendingPathComponent("\(label).plist")
    }

    public func plistExists() -> Bool {
        fileManager.fileExists(atPath: plistURL.path)
    }

    public func writePlist(appPath: String) throws {
        let data = Data(Self.plist(label: label, appPath: appPath).utf8)
        if let existing = try? Data(contentsOf: plistURL), existing == data {
            return
        }
        try fileManager.createDirectory(
            at: plistURL.deletingLastPathComponent(),
            withIntermediateDirectories: true
        )
        try data.write(to: plistURL, options: .atomic)
    }

    static func plist(label: String, appPath: String) -> String {
        """
        <?xml version="1.0" encoding="UTF-8"?>
        <!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
        <plist version="1.0">
        <dict>
            <key>Label</key>
            <string>\(escapeXML(label))</string>
            <key>ProgramArguments</key>
            <array>
                <string>/usr/bin/open</string>
                <string>-g</string>
                <string>\(escapeXML(appPath))</string>
            </array>
            <key>RunAtLoad</key>
            <true/>
        </dict>
        </plist>
        """
    }

    private static func escapeXML(_ value: String) -> String {
        var result = value
        result = result.replacingOccurrences(of: "&", with: "&amp;")
        result = result.replacingOccurrences(of: "<", with: "&lt;")
        result = result.replacingOccurrences(of: ">", with: "&gt;")
        result = result.replacingOccurrences(of: "\"", with: "&quot;")
        result = result.replacingOccurrences(of: "'", with: "&apos;")
        return result
    }
}

public final class StartAtLoginManager {
    public static let registeredKey = "tara.startAtLoginRegistered"

    private let writer: any LaunchAgentWriting
    private let defaults: UserDefaults
    private let registeredKey: String

    public init(
        writer: any LaunchAgentWriting,
        defaults: UserDefaults = .standard,
        registeredKey: String = StartAtLoginManager.registeredKey
    ) {
        self.writer = writer
        self.defaults = defaults
        self.registeredKey = registeredKey
    }

    public convenience init(
        homeDirectory: URL = FileManager.default.homeDirectoryForCurrentUser,
        defaults: UserDefaults = .standard
    ) {
        self.init(
            writer: FileLaunchAgentWriter(homeDirectory: homeDirectory),
            defaults: defaults
        )
    }

    public func registerOnLaunch(bundleURL: URL) {
        guard let appPath = StartAtLoginPaths.appPath(forBundle: bundleURL) else {
            return
        }
        if !defaults.bool(forKey: registeredKey) {
            do {
                try writer.writePlist(appPath: appPath)
            } catch {
                return
            }
            defaults.set(true, forKey: registeredKey)
            return
        }
        guard writer.plistExists() else {
            return
        }
        try? writer.writePlist(appPath: appPath)
    }
}
