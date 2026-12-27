import Foundation
import Testing
@testable import TaraControl

@Suite("Start at login")
struct StartAtLoginTests {
    @Test func cellarBundleUsesOptPath() {
        #expect(
            StartAtLoginPaths.appPath(forBundlePath: "/opt/homebrew/Cellar/tara-broker/1.2.3/Tara.app")
                == "/opt/homebrew/opt/tara-broker/Tara.app"
        )
        #expect(
            StartAtLoginPaths.appPath(forBundlePath: "/usr/local/Cellar/tara-broker/0.3.12/Tara.app")
                == "/usr/local/opt/tara-broker/Tara.app"
        )
    }

    @Test func optBundleKeepsItsPath() {
        #expect(
            StartAtLoginPaths.appPath(forBundlePath: "/opt/homebrew/opt/tara-broker/Tara.app")
                == "/opt/homebrew/opt/tara-broker/Tara.app"
        )
        #expect(
            StartAtLoginPaths.appPath(forBundlePath: "/usr/local/opt/tara-broker/Tara.app")
                == "/usr/local/opt/tara-broker/Tara.app"
        )
    }

    @Test func otherBundleKeepsItsPath() {
        #expect(
            StartAtLoginPaths.appPath(forBundlePath: "/Applications/Tara.app")
                == "/Applications/Tara.app"
        )
        #expect(
            StartAtLoginPaths.appPath(forBundlePath: "/Users/someone/Desktop/Tara.app")
                == "/Users/someone/Desktop/Tara.app"
        )
    }

    @Test func noBundleHasNoPath() {
        #expect(StartAtLoginPaths.appPath(forBundlePath: "/usr/local/bin/Tara") == nil)
        #expect(StartAtLoginPaths.appPath(forBundlePath: "/tmp/Tara.app/Contents/MacOS/Tara") == nil)
    }

    @Test func firstLaunchWritesPlistInTemporaryHome() throws {
        let home = makeTemporaryDirectory()
        defer { try? FileManager.default.removeItem(at: home) }
        guard let testDefaults = makeTestDefaults() else {
            Issue.record("could not open test defaults")
            return
        }
        defer { testDefaults.cleanup() }

        let manager = StartAtLoginManager(
            homeDirectory: home,
            defaults: testDefaults.defaults
        )
        manager.registerOnLaunch(
            bundleURL: URL(fileURLWithPath: "/opt/homebrew/Cellar/tara-broker/1.2.3/Tara.app")
        )

        let plistURL = home.appendingPathComponent(
            "Library/LaunchAgents/\(TaraAppInfo.launchAgentLabel).plist"
        )
        #expect(FileManager.default.fileExists(atPath: plistURL.path))
        #expect(testDefaults.defaults.bool(forKey: StartAtLoginManager.registeredKey))

        let plist = try readPlist(at: plistURL)
        #expect(plist["Label"] as? String == TaraAppInfo.launchAgentLabel)
        #expect(plist["RunAtLoad"] as? Bool == true)
        #expect(plist["KeepAlive"] == nil)
        #expect(
            plist["ProgramArguments"] as? [String]
                == ["/opt/homebrew/opt/tara-broker/Tara.app/Contents/MacOS/Tara"]
        )
        #expect(
            plist["AssociatedBundleIdentifiers"] as? [String]
                == [TaraAppInfo.bundleIdentifier]
        )
    }

    @Test func optBundleWritesExecutablePlist() throws {
        let home = makeTemporaryDirectory()
        defer { try? FileManager.default.removeItem(at: home) }
        guard let testDefaults = makeTestDefaults() else {
            Issue.record("could not open test defaults")
            return
        }
        defer { testDefaults.cleanup() }

        let manager = StartAtLoginManager(
            homeDirectory: home,
            defaults: testDefaults.defaults
        )
        manager.registerOnLaunch(
            bundleURL: URL(fileURLWithPath: "/opt/homebrew/opt/tara-broker/Tara.app")
        )

        let plistURL = home.appendingPathComponent(
            "Library/LaunchAgents/\(TaraAppInfo.launchAgentLabel).plist"
        )
        let plist = try readPlist(at: plistURL)
        #expect(plist["Label"] as? String == TaraAppInfo.launchAgentLabel)
        #expect(plist["RunAtLoad"] as? Bool == true)
        #expect(plist["KeepAlive"] == nil)
        #expect(
            plist["ProgramArguments"] as? [String]
                == ["/opt/homebrew/opt/tara-broker/Tara.app/Contents/MacOS/Tara"]
        )
        #expect(
            plist["AssociatedBundleIdentifiers"] as? [String]
                == [TaraAppInfo.bundleIdentifier]
        )
    }

    @Test func noBundleDoesNotRegister() {
        let home = makeTemporaryDirectory()
        defer { try? FileManager.default.removeItem(at: home) }
        guard let testDefaults = makeTestDefaults() else {
            Issue.record("could not open test defaults")
            return
        }
        defer { testDefaults.cleanup() }

        let manager = StartAtLoginManager(
            homeDirectory: home,
            defaults: testDefaults.defaults
        )
        manager.registerOnLaunch(bundleURL: URL(fileURLWithPath: "/usr/local/bin/Tara"))
        manager.registerOnLaunch(
            bundleURL: URL(fileURLWithPath: "/tmp/Tara.app/Contents/MacOS/Tara")
        )

        let plistURL = home.appendingPathComponent(
            "Library/LaunchAgents/\(TaraAppInfo.launchAgentLabel).plist"
        )
        #expect(!FileManager.default.fileExists(atPath: plistURL.path))
        #expect(!testDefaults.defaults.bool(forKey: StartAtLoginManager.registeredKey))
    }

    @Test func removalThenReopenAndNewVersionStaysOff() throws {
        let home = makeTemporaryDirectory()
        defer { try? FileManager.default.removeItem(at: home) }
        guard let testDefaults = makeTestDefaults() else {
            Issue.record("could not open test defaults")
            return
        }
        defer { testDefaults.cleanup() }

        let plistURL = home.appendingPathComponent(
            "Library/LaunchAgents/\(TaraAppInfo.launchAgentLabel).plist"
        )
        let firstBundle = URL(
            fileURLWithPath: "/opt/homebrew/Cellar/tara-broker/1.0.0/Tara.app"
        )
        let manager = StartAtLoginManager(
            homeDirectory: home,
            defaults: testDefaults.defaults
        )
        manager.registerOnLaunch(bundleURL: firstBundle)
        #expect(FileManager.default.fileExists(atPath: plistURL.path))

        try FileManager.default.removeItem(at: plistURL)

        manager.registerOnLaunch(bundleURL: firstBundle)
        #expect(!FileManager.default.fileExists(atPath: plistURL.path))

        let nextManager = StartAtLoginManager(
            homeDirectory: home,
            defaults: testDefaults.defaults
        )
        nextManager.registerOnLaunch(
            bundleURL: URL(fileURLWithPath: "/opt/homebrew/Cellar/tara-broker/2.0.0/Tara.app")
        )
        #expect(!FileManager.default.fileExists(atPath: plistURL.path))
        #expect(testDefaults.defaults.bool(forKey: StartAtLoginManager.registeredKey))
    }

    @Test func existingPlistIsUpdatedToCurrentBundlePath() throws {
        let home = makeTemporaryDirectory()
        defer { try? FileManager.default.removeItem(at: home) }
        guard let testDefaults = makeTestDefaults() else {
            Issue.record("could not open test defaults")
            return
        }
        defer { testDefaults.cleanup() }

        let plistURL = home.appendingPathComponent(
            "Library/LaunchAgents/\(TaraAppInfo.launchAgentLabel).plist"
        )
        let manager = StartAtLoginManager(
            homeDirectory: home,
            defaults: testDefaults.defaults
        )
        manager.registerOnLaunch(bundleURL: URL(fileURLWithPath: "/Applications/Tara.app"))
        var plist = try readPlist(at: plistURL)
        #expect(
            plist["ProgramArguments"] as? [String]
                == ["/Applications/Tara.app/Contents/MacOS/Tara"]
        )
        #expect(
            plist["AssociatedBundleIdentifiers"] as? [String]
                == [TaraAppInfo.bundleIdentifier]
        )
        #expect(plist["KeepAlive"] == nil)

        manager.registerOnLaunch(
            bundleURL: URL(fileURLWithPath: "/Users/someone/Applications/Tara.app")
        )
        plist = try readPlist(at: plistURL)
        #expect(
            plist["ProgramArguments"] as? [String]
                == ["/Users/someone/Applications/Tara.app/Contents/MacOS/Tara"]
        )
        #expect(
            plist["AssociatedBundleIdentifiers"] as? [String]
                == [TaraAppInfo.bundleIdentifier]
        )
        #expect(plist["RunAtLoad"] as? Bool == true)
        #expect(plist["KeepAlive"] == nil)
        #expect(testDefaults.defaults.bool(forKey: StartAtLoginManager.registeredKey))
    }

    @Test func oldOpenPlistIsRewrittenToExecutable() throws {
        let home = makeTemporaryDirectory()
        defer { try? FileManager.default.removeItem(at: home) }
        guard let testDefaults = makeTestDefaults() else {
            Issue.record("could not open test defaults")
            return
        }
        defer { testDefaults.cleanup() }

        let plistURL = home.appendingPathComponent(
            "Library/LaunchAgents/\(TaraAppInfo.launchAgentLabel).plist"
        )
        try writeOldOpenPlist(to: plistURL, appPath: "/opt/homebrew/opt/tara-broker/Tara.app")
        testDefaults.defaults.set(true, forKey: StartAtLoginManager.registeredKey)

        let manager = StartAtLoginManager(
            homeDirectory: home,
            defaults: testDefaults.defaults
        )
        manager.registerOnLaunch(
            bundleURL: URL(fileURLWithPath: "/opt/homebrew/Cellar/tara-broker/1.2.3/Tara.app")
        )

        let plist = try readPlist(at: plistURL)
        #expect(plist["Label"] as? String == TaraAppInfo.launchAgentLabel)
        #expect(plist["RunAtLoad"] as? Bool == true)
        #expect(plist["KeepAlive"] == nil)
        #expect(plist["Disabled"] == nil)
        #expect(
            plist["ProgramArguments"] as? [String]
                == ["/opt/homebrew/opt/tara-broker/Tara.app/Contents/MacOS/Tara"]
        )
        #expect(
            plist["AssociatedBundleIdentifiers"] as? [String]
                == [TaraAppInfo.bundleIdentifier]
        )
        #expect(testDefaults.defaults.bool(forKey: StartAtLoginManager.registeredKey))
    }

    @Test func malformedPlistIsLeftUntouched() throws {
        let home = makeTemporaryDirectory()
        defer { try? FileManager.default.removeItem(at: home) }
        guard let testDefaults = makeTestDefaults() else {
            Issue.record("could not open test defaults")
            return
        }
        defer { testDefaults.cleanup() }

        let plistURL = home.appendingPathComponent(
            "Library/LaunchAgents/\(TaraAppInfo.launchAgentLabel).plist"
        )
        try FileManager.default.createDirectory(
            at: plistURL.deletingLastPathComponent(),
            withIntermediateDirectories: true
        )
        let original = Data("not a plist".utf8)
        try original.write(to: plistURL, options: .atomic)
        testDefaults.defaults.set(true, forKey: StartAtLoginManager.registeredKey)

        let manager = StartAtLoginManager(
            homeDirectory: home,
            defaults: testDefaults.defaults
        )
        manager.registerOnLaunch(
            bundleURL: URL(fileURLWithPath: "/opt/homebrew/Cellar/tara-broker/1.2.3/Tara.app")
        )

        let after = try Data(contentsOf: plistURL)
        #expect(after == original)
        #expect(testDefaults.defaults.bool(forKey: StartAtLoginManager.registeredKey))
    }

    @Test func disabledOldPlistStaysDisabledWhenRewritten() throws {
        let home = makeTemporaryDirectory()
        defer { try? FileManager.default.removeItem(at: home) }
        guard let testDefaults = makeTestDefaults() else {
            Issue.record("could not open test defaults")
            return
        }
        defer { testDefaults.cleanup() }

        let plistURL = home.appendingPathComponent(
            "Library/LaunchAgents/\(TaraAppInfo.launchAgentLabel).plist"
        )
        try writeOldOpenPlist(
            to: plistURL,
            appPath: "/opt/homebrew/opt/tara-broker/Tara.app",
            disabled: true
        )
        testDefaults.defaults.set(true, forKey: StartAtLoginManager.registeredKey)

        let manager = StartAtLoginManager(
            homeDirectory: home,
            defaults: testDefaults.defaults
        )
        manager.registerOnLaunch(
            bundleURL: URL(fileURLWithPath: "/opt/homebrew/Cellar/tara-broker/1.2.3/Tara.app")
        )

        let plist = try readPlist(at: plistURL)
        #expect(plist["Disabled"] as? Bool == true)
        #expect(
            plist["ProgramArguments"] as? [String]
                == ["/opt/homebrew/opt/tara-broker/Tara.app/Contents/MacOS/Tara"]
        )
        #expect(
            plist["AssociatedBundleIdentifiers"] as? [String]
                == [TaraAppInfo.bundleIdentifier]
        )
    }
}

@Suite("Test notification")
struct TestNotificationTests {
    @Test func shownWhenAlreadyAuthorizedWithoutAsking() async {
        let center = FakeNotificationCenter(authorization: true)
        center.setCurrentAuthorization(true)

        let outcome = await TestNotification.run(center: center)

        #expect(outcome == .shown)
        #expect(outcome.failureReason == nil)
        #expect(center.currentAuthorizationCalls == 1)
        #expect(center.authorizationCalls == 0)
        #expect(center.delivered == [
            AppNotification(kind: .test, message: TestNotification.message),
        ])
    }

    @Test func asksForPermissionWhenNeeded() async {
        let center = FakeNotificationCenter(authorization: true)
        center.setCurrentAuthorization(false)

        let outcome = await TestNotification.run(center: center)

        #expect(outcome == .shown)
        #expect(center.currentAuthorizationCalls == 1)
        #expect(center.authorizationCalls == 1)
        #expect(center.delivered == [
            AppNotification(kind: .test, message: TestNotification.message),
        ])
    }

    @Test func nothingIsShownWhenDenied() async {
        let center = FakeNotificationCenter(authorization: false)
        center.setCurrentAuthorization(false)

        let outcome = await TestNotification.run(center: center)

        #expect(outcome == .failed(.denied))
        #expect(outcome.failureReason ==
            "Notifications are not allowed. Allow them in System Settings > Notifications > Tara.")
        #expect(center.authorizationCalls == 1)
        #expect(center.delivered.isEmpty)
    }

    @Test func noAppBundleIsReportedWithoutAsking() async {
        let center = FakeNotificationCenter(authorization: true, isAvailable: false)

        let outcome = await TestNotification.run(center: center)

        #expect(outcome == .failed(.noAppBundle))
        #expect(outcome.failureReason ==
            "Tara is not running from an app bundle, so macOS cannot show notifications.")
        #expect(center.currentAuthorizationCalls == 0)
        #expect(center.authorizationCalls == 0)
        #expect(center.delivered.isEmpty)
    }

    @Test func deliveryErrorIsReported() async {
        let center = FakeNotificationCenter(authorization: true)
        center.setCurrentAuthorization(true)
        center.failNextDeliveries(1)

        let outcome = await TestNotification.run(center: center)

        #expect(outcome == .failed(.deliveryFailed))
        #expect(outcome.failureReason == "The notification could not be delivered.")
        #expect(center.delivered.isEmpty)
    }
}

@Suite("Single instance")
struct SingleInstanceTests {
    @Test func lockAllowsOneInstanceAtATime() {
        let directory = makeTemporaryDirectory()
        defer { try? FileManager.default.removeItem(at: directory) }
        let path = directory.appendingPathComponent("instance.lock")

        var first: SingleInstanceLock? = SingleInstanceLock(path: path)
        #expect(first != nil)
        let second = SingleInstanceLock(path: path)
        #expect(second == nil)

        first = nil
        let third = SingleInstanceLock(path: path)
        #expect(third != nil)
        _ = third
    }
}

private struct TestDefaults {
    let defaults: UserDefaults
    let suiteName: String

    func cleanup() {
        defaults.removePersistentDomain(forName: suiteName)
    }
}

private func makeTestDefaults() -> TestDefaults? {
    let suiteName = "tara-start-at-login-test-\(UUID().uuidString)"
    guard let defaults = UserDefaults(suiteName: suiteName) else {
        return nil
    }
    defaults.removePersistentDomain(forName: suiteName)
    return TestDefaults(defaults: defaults, suiteName: suiteName)
}

private func makeTemporaryDirectory() -> URL {
    let url = FileManager.default.temporaryDirectory
        .appendingPathComponent("tara-start-at-login-\(UUID().uuidString)", isDirectory: true)
    try? FileManager.default.createDirectory(at: url, withIntermediateDirectories: true)
    return url
}

private func readPlist(at url: URL) throws -> [String: Any] {
    let data = try Data(contentsOf: url)
    let object = try PropertyListSerialization.propertyList(
        from: data,
        options: [],
        format: nil
    )
    guard let dictionary = object as? [String: Any] else {
        return [:]
    }
    return dictionary
}

private func writeOldOpenPlist(
    to url: URL,
    appPath: String,
    disabled: Bool = false
) throws {
    try FileManager.default.createDirectory(
        at: url.deletingLastPathComponent(),
        withIntermediateDirectories: true
    )
    var dictionary: [String: Any] = [
        "Label": TaraAppInfo.launchAgentLabel,
        "ProgramArguments": ["/usr/bin/open", "-g", appPath],
        "RunAtLoad": true,
    ]
    if disabled {
        dictionary["Disabled"] = true
    }
    let data = try PropertyListSerialization.data(
        fromPropertyList: dictionary,
        format: .xml,
        options: 0
    )
    try data.write(to: url, options: .atomic)
}
