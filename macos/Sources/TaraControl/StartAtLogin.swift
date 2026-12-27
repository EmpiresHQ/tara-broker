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

    private enum PlistReadError: Error {
        case invalidPlist
    }

    public func writePlist(appPath: String) throws {
        let data: Data
        if fileManager.fileExists(atPath: plistURL.path) {
            let existing = try Data(contentsOf: plistURL)
            let disabled = try Self.existingIsDisabled(existing)
            data = Data(Self.plist(label: label, appPath: appPath, disabled: disabled).utf8)
            if existing == data {
                return
            }
        } else {
            data = Data(Self.plist(label: label, appPath: appPath).utf8)
        }
        try fileManager.createDirectory(
            at: plistURL.deletingLastPathComponent(),
            withIntermediateDirectories: true
        )
        try data.write(to: plistURL, options: .atomic)
    }

    static func plist(label: String, appPath: String, disabled: Bool = false) -> String {
        let executable = appPath + "/Contents/MacOS/\(TaraAppInfo.name)"
        let disabledEntry = disabled ? "    <key>Disabled</key>\n    <true/>\n" : ""
        return """
        <?xml version="1.0" encoding="UTF-8"?>
        <!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
        <plist version="1.0">
        <dict>
            <key>Label</key>
            <string>\(escapeXML(label))</string>
            <key>ProgramArguments</key>
            <array>
                <string>\(escapeXML(executable))</string>
            </array>
            <key>AssociatedBundleIdentifiers</key>
            <array>
                <string>\(escapeXML(TaraAppInfo.bundleIdentifier))</string>
            </array>
            <key>RunAtLoad</key>
            <true/>
        \(disabledEntry)</dict>
        </plist>
        """
    }

    private static func existingIsDisabled(_ data: Data) throws -> Bool {
        let object = try PropertyListSerialization.propertyList(
            from: data,
            options: [],
            format: nil
        )
        guard let dictionary = object as? [String: Any] else {
            throw PlistReadError.invalidPlist
        }
        guard let value = dictionary["Disabled"] else {
            return false
        }
        guard let disabled = value as? Bool else {
            throw PlistReadError.invalidPlist
        }
        return disabled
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
