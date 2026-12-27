import Foundation

public enum UpdateStep: String, Codable, Equatable, Sendable, CaseIterable {
    case brewUpdate
    case brewUpgrade
    case checkVersion
    case restartBroker
    case updateSkills
    case relaunch

    public var title: String {
        switch self {
        case .brewUpdate:
            return "Update Homebrew"
        case .brewUpgrade:
            return "Upgrade tara-broker"
        case .checkVersion:
            return "Check installed version"
        case .restartBroker:
            return "Restart broker"
        case .updateSkills:
            return "Update skills"
        case .relaunch:
            return "Reopen Tara"
        }
    }
}

public struct UpdateRecord: Codable, Equatable, Sendable {
    public let startingVersion: String
    public let targetVersion: String
    public let nextStep: UpdateStep
    public let installedVersion: String?

    public init(
        startingVersion: String,
        targetVersion: String,
        nextStep: UpdateStep,
        installedVersion: String? = nil
    ) {
        self.startingVersion = startingVersion
        self.targetVersion = targetVersion
        self.nextStep = nextStep
        self.installedVersion = installedVersion
    }
}

public protocol UpdateStateStore: Sendable {
    func load() -> UpdateRecord?
    func save(_ record: UpdateRecord?)
    func loadNote() -> String?
    func saveNote(_ note: String?)
}

public struct UserDefaultsUpdateStateStore: UpdateStateStore, @unchecked Sendable {
    private let defaults: UserDefaults
    private let key: String
    private let noteKey: String

    public init(
        defaults: UserDefaults = .standard,
        key: String = "tara.update",
        noteKey: String = "tara.updateNote"
    ) {
        self.defaults = defaults
        self.key = key
        self.noteKey = noteKey
    }

    public func load() -> UpdateRecord? {
        guard let data = defaults.data(forKey: key) else {
            return nil
        }
        return try? JSONDecoder().decode(UpdateRecord.self, from: data)
    }

    public func save(_ record: UpdateRecord?) {
        guard let record, let data = try? JSONEncoder().encode(record) else {
            defaults.removeObject(forKey: key)
            return
        }
        defaults.set(data, forKey: key)
    }

    public func loadNote() -> String? {
        defaults.string(forKey: noteKey)
    }

    public func saveNote(_ note: String?) {
        if let note {
            defaults.set(note, forKey: noteKey)
        } else {
            defaults.removeObject(forKey: noteKey)
        }
    }
}

public struct UpdateFailure: Equatable, Sendable {
    public let step: UpdateStep
    public let detail: String

    public init(step: UpdateStep, detail: String) {
        self.step = step
        self.detail = detail
    }

    public var message: String {
        "Failed at \(step.title): \(detail)"
    }
}

public enum UpdatePhase: Equatable, Sendable {
    case idle
    case running(step: UpdateStep, installedVersion: String?)
    case failed(failure: UpdateFailure, installedVersion: String?)
    case waitingForFormula(installedVersion: String)
    case finished(installedVersion: String, skillsSkipped: Bool)
}

struct BrokerVersion: Equatable, Comparable, Sendable {
    let major: UInt64
    let minor: UInt64
    let patch: UInt64

    static func parse(_ text: String) -> BrokerVersion? {
        var value = text
        if value.hasPrefix("v") {
            value.removeFirst()
        }
        let parts = value.split(separator: ".", omittingEmptySubsequences: false)
        guard parts.count == 3 else {
            return nil
        }
        var numbers: [UInt64] = []
        for part in parts {
            guard !part.isEmpty,
                  part.utf8.allSatisfy({ $0 >= 48 && $0 <= 57 }),
                  let number = UInt64(part) else {
                return nil
            }
            numbers.append(number)
        }
        return BrokerVersion(major: numbers[0], minor: numbers[1], patch: numbers[2])
    }

    var normalized: String {
        "\(major).\(minor).\(patch)"
    }

    static func < (lhs: BrokerVersion, rhs: BrokerVersion) -> Bool {
        if lhs.major != rhs.major {
            return lhs.major < rhs.major
        }
        if lhs.minor != rhs.minor {
            return lhs.minor < rhs.minor
        }
        return lhs.patch < rhs.patch
    }
}

enum BrokerProbeResult: Equatable, Sendable {
    case running
    case notRunning
    case timedOut
}

private final class TimeoutRaceBox<T: Sendable>: @unchecked Sendable {
    private let lock = NSLock()
    private var continuation: CheckedContinuation<T?, Never>?
    private var finished = false
    private var operationTask: Task<Void, Never>?
    private var timeoutTask: Task<Void, Never>?

    func start(
        seconds: TimeInterval,
        operation: @escaping @Sendable () async -> T,
        continuation: CheckedContinuation<T?, Never>
    ) {
        lock.lock()
        if finished {
            lock.unlock()
            continuation.resume(returning: nil)
            return
        }
        self.continuation = continuation
        lock.unlock()
        let operationTask = Task {
            let value = await operation()
            self.finish(value)
        }
        let timeoutTask = Task {
            await UpdateController.systemWait(seconds: seconds)
            if Task.isCancelled {
                return
            }
            self.finish(nil)
        }
        lock.lock()
        self.operationTask = operationTask
        self.timeoutTask = timeoutTask
        let done = finished
        lock.unlock()
        if done {
            operationTask.cancel()
            timeoutTask.cancel()
        }
    }

    func cancel() {
        finish(nil)
    }

    private func finish(_ value: T?) {
        lock.lock()
        if finished {
            lock.unlock()
            return
        }
        finished = true
        let continuation = self.continuation
        self.continuation = nil
        let operation = operationTask
        let timer = timeoutTask
        lock.unlock()
        timer?.cancel()
        if value == nil {
            operation?.cancel()
        }
        continuation?.resume(returning: value)
    }
}

func raceWithTimeout<T: Sendable>(
    seconds: TimeInterval,
    operation: @escaping @Sendable () async -> T
) async -> T? {
    let box = TimeoutRaceBox<T>()
    return await withTaskCancellationHandler {
        await withCheckedContinuation { continuation in
            box.start(seconds: seconds, operation: operation, continuation: continuation)
        }
    } onCancel: {
        box.cancel()
    }
}

final class UpdateController: @unchecked Sendable {
    private let processRunner: any ProcessRunning
    private let fileExists: @Sendable (String) -> Bool
    private let store: any UpdateStateStore
    private let instanceLock: SingleInstanceLock?
    private let wait: @Sendable (TimeInterval) async -> Void
    private let processEnvironment: [String: String]
    private let lock = NSLock()

    private var _record: UpdateRecord?
    private var _phase: UpdatePhase = .idle
    private var _note: String?
    private var _isRunning = false
    private var _onChange: (@Sendable () -> Void)?
    private var _probeBroker: (@Sendable () async -> BrokerProbeResult)?
    private var _onQuitAfterRelaunch: (@Sendable () -> Void)?

    init(
        processRunner: any ProcessRunning,
        fileExists: @escaping @Sendable (String) -> Bool,
        store: any UpdateStateStore,
        instanceLock: SingleInstanceLock?,
        wait: @escaping @Sendable (TimeInterval) async -> Void,
        environment: [String: String]
    ) {
        self.processRunner = processRunner
        self.fileExists = fileExists
        self.store = store
        self.instanceLock = instanceLock
        self.wait = wait
        self.processEnvironment = environment
        let record = store.load()
        self._record = record
        if let note = store.loadNote() {
            self._note = note
            if record == nil {
                store.saveNote(nil)
            }
        }
    }

    var phase: UpdatePhase {
        withLock { _phase }
    }

    var pendingRecord: UpdateRecord? {
        withLock { _record }
    }

    var note: String? {
        withLock { _note }
    }

    var isRunning: Bool {
        withLock { _isRunning }
    }

    var hasUnfinishedUpdate: Bool {
        withLock { _record != nil }
    }

    func setOnChange(_ handler: (@Sendable () -> Void)?) {
        withLock {
            _onChange = handler
        }
    }

    func setProbeBroker(_ handler: (@Sendable () async -> BrokerProbeResult)?) {
        withLock {
            _probeBroker = handler
        }
    }

    func setOnQuitAfterRelaunch(_ handler: (@Sendable () -> Void)?) {
        withLock {
            _onQuitAfterRelaunch = handler
        }
    }

    func start(startingVersion: String, targetVersion: String) async {
        let record: UpdateRecord? = withLock {
            guard !_isRunning, _record == nil else {
                return nil
            }
            let fresh = UpdateRecord(
                startingVersion: startingVersion,
                targetVersion: targetVersion,
                nextStep: .brewUpdate
            )
            _record = fresh
            _phase = .running(step: .brewUpdate, installedVersion: nil)
            _note = nil
            _isRunning = true
            store.saveNote(nil)
            store.save(fresh)
            return fresh
        }
        guard let record else {
            return
        }
        notifyChange()
        await run(record)
    }

    func retry() async {
        let record: UpdateRecord? = withLock {
            guard !_isRunning, let existing = _record else {
                return nil
            }
            _phase = .running(step: existing.nextStep, installedVersion: existing.installedVersion)
            _isRunning = true
            store.save(existing)
            return existing
        }
        guard let record else {
            return
        }
        notifyChange()
        await run(record)
    }

    private func run(_ initial: UpdateRecord) async {
        var current = initial
        let brewCandidates = ["/opt/homebrew/bin/brew", "/usr/local/bin/brew"]
        guard let brewPath = brewCandidates.first(where: { fileExists($0) }) else {
            finishFailure(
                step: current.nextStep,
                detail: "Homebrew was not found, so the update could not start.",
                record: current
            )
            return
        }
        let binDirectory = URL(fileURLWithPath: brewPath).deletingLastPathComponent().path
        let prefix = URL(fileURLWithPath: binDirectory).deletingLastPathComponent().path
        let environment = [
            "PATH": Self.searchPath(brewBin: binDirectory, processEnvironment: processEnvironment),
        ]
        let brokerdPath = prefix + "/bin/tara-brokerd"
        let appPath = prefix + "/opt/tara-broker/Tara.app"

        while true {
            switch current.nextStep {
            case .brewUpdate:
                let result = await processRunner.run(
                    executable: brewPath,
                    arguments: ["update"],
                    environment: environment
                )
                guard result.exitCode == 0 else {
                    finishFailure(
                        step: .brewUpdate,
                        detail: Self.detail(for: result),
                        record: current
                    )
                    return
                }
                current = advance(current, to: .brewUpgrade)
                store.save(current)
                setPhase(.running(step: .brewUpgrade, installedVersion: current.installedVersion))
                notifyChange()

            case .brewUpgrade:
                let result = await processRunner.run(
                    executable: brewPath,
                    arguments: ["upgrade", "tara-broker"],
                    environment: environment
                )
                guard result.exitCode == 0 else {
                    finishFailure(
                        step: .brewUpgrade,
                        detail: Self.detail(for: result),
                        record: current
                    )
                    return
                }
                current = advance(current, to: .checkVersion)
                store.save(current)
                setPhase(.running(step: .checkVersion, installedVersion: current.installedVersion))
                notifyChange()

            case .checkVersion:
                let result = await processRunner.run(
                    executable: brokerdPath,
                    arguments: ["version"],
                    environment: environment
                )
                guard result.exitCode == 0 else {
                    finishFailure(
                        step: .checkVersion,
                        detail: Self.detail(for: result),
                        record: current
                    )
                    return
                }
                guard let installed = Self.parseVersionOutput(result.output),
                      let starting = BrokerVersion.parse(current.startingVersion),
                      BrokerVersion.parse(current.targetVersion) != nil else {
                    finishFailure(
                        step: .checkVersion,
                        detail: "The installed version could not be read.",
                        record: current
                    )
                    return
                }
                if installed <= starting {
                    let waiting = UpdateRecord(
                        startingVersion: current.startingVersion,
                        targetVersion: current.targetVersion,
                        nextStep: .brewUpdate
                    )
                    store.save(waiting)
                    setWaiting(installed: installed.normalized, record: waiting)
                    return
                }
                current = UpdateRecord(
                    startingVersion: current.startingVersion,
                    targetVersion: current.targetVersion,
                    nextStep: .restartBroker,
                    installedVersion: installed.normalized
                )
                store.save(current)
                setPhase(.running(step: .restartBroker, installedVersion: installed.normalized))
                notifyChange()

            case .restartBroker:
                let result = await processRunner.run(
                    executable: brewPath,
                    arguments: ["services", "restart", "tara-broker"],
                    environment: environment
                )
                var probe = await probeBrokerNow()
                if result.exitCode == 0 && probe == .notRunning {
                    for delay in Self.restartCheckDelays {
                        await wait(delay)
                        probe = await probeBrokerNow()
                        if probe != .notRunning {
                            break
                        }
                    }
                }
                if result.exitCode != 0 || probe != .running {
                    let detail = Self.restartFailureDetail(commandResult: result, probe: probe)
                    finishFailure(step: .restartBroker, detail: detail, record: current)
                    return
                }
                current = advance(current, to: .updateSkills)
                store.save(current)
                setPhase(.running(step: .updateSkills, installedVersion: current.installedVersion))
                notifyChange()

            case .updateSkills:
                let result = await processRunner.run(
                    executable: brokerdPath,
                    arguments: ["agents", "install", "-skills-only"],
                    environment: environment
                )
                if result.exitCode == 0 {
                    // Skills are updated.
                } else if result.exitCode == 1 && Self.isNoAgentsLine(result.errorOutput) {
                    let note = "No skills were updated: no supported assistant was found on this Mac."
                    withLock {
                        _note = note
                    }
                    store.saveNote(note)
                } else {
                    finishFailure(
                        step: .updateSkills,
                        detail: Self.detail(for: result),
                        record: current
                    )
                    return
                }
                current = advance(current, to: .relaunch)
                store.save(current)
                setPhase(.running(step: .relaunch, installedVersion: current.installedVersion))
                notifyChange()

            case .relaunch:
                instanceLock?.release()
                if let note = withLock({ _note }) {
                    store.saveNote(note)
                }
                withLock {
                    _record = nil
                }
                store.save(nil)
                let result = await processRunner.run(
                    executable: "/usr/bin/open",
                    arguments: ["-n", appPath],
                    environment: environment
                )
                guard result.exitCode == 0 else {
                    _ = instanceLock?.reacquire()
                    finishFailure(
                        step: .relaunch,
                        detail: Self.detail(for: result),
                        record: current
                    )
                    return
                }
                finishSuccess(record: current)
                return
            }
        }
    }

    private func advance(_ record: UpdateRecord, to step: UpdateStep) -> UpdateRecord {
        UpdateRecord(
            startingVersion: record.startingVersion,
            targetVersion: record.targetVersion,
            nextStep: step,
            installedVersion: record.installedVersion
        )
    }

    private func finishFailure(step: UpdateStep, detail: String, record: UpdateRecord) {
        let stored = UpdateRecord(
            startingVersion: record.startingVersion,
            targetVersion: record.targetVersion,
            nextStep: step,
            installedVersion: record.installedVersion
        )
        withLock {
            _isRunning = false
            _record = stored
            _phase = .failed(
                failure: UpdateFailure(step: step, detail: detail),
                installedVersion: record.installedVersion
            )
        }
        store.save(stored)
        notifyChange()
    }

    private func setWaiting(installed: String, record: UpdateRecord) {
        withLock {
            _isRunning = false
            _record = record
            _phase = .waitingForFormula(installedVersion: installed)
        }
        notifyChange()
    }

    private func finishSuccess(record: UpdateRecord) {
        let callback: (@Sendable () -> Void)? = withLock {
            _isRunning = false
            _record = nil
            let skipped = _note != nil
            _phase = .finished(
                installedVersion: record.installedVersion ?? "",
                skillsSkipped: skipped
            )
            return _onQuitAfterRelaunch
        }
        store.save(nil)
        notifyChange()
        callback?()
    }

    private func setPhase(_ phase: UpdatePhase) {
        withLock {
            _phase = phase
        }
    }

    private func probeBrokerNow() async -> BrokerProbeResult {
        let probe = withLock { _probeBroker }
        guard let probe else {
            return .notRunning
        }
        return await probe()
    }

    private func notifyChange() {
        let handler = withLock { _onChange }
        handler?()
    }

    private func withLock<T>(_ body: () -> T) -> T {
        lock.lock()
        defer {
            lock.unlock()
        }
        return body()
    }

    private static func parseVersionOutput(_ output: String) -> BrokerVersion? {
        let line = removingTrailingNewline(output)
        let prefix = "tara-brokerd "
        guard line.hasPrefix(prefix) else {
            return nil
        }
        let rest = String(line.dropFirst(prefix.count))
        guard !rest.isEmpty, !rest.contains(where: { $0.isWhitespace }) else {
            return nil
        }
        return BrokerVersion.parse(rest)
    }

    private static func isNoAgentsLine(_ text: String) -> Bool {
        removingTrailingNewline(text) == "tara-brokerd: no supported agents found on this machine"
    }

    private static func removingTrailingNewline(_ text: String) -> String {
        if text.hasSuffix("\r\n") {
            return String(text.dropLast(2))
        }
        if text.hasSuffix("\n") {
            return String(text.dropLast(1))
        }
        return text
    }

    private static let restartCheckDelays: [TimeInterval] = [0.5, 0.5, 1, 1, 1, 2]

    static func searchPath(brewBin: String, processEnvironment: [String: String]) -> String {
        let homeValue = processEnvironment["HOME"] ?? ""
        let home = homeValue.isEmpty ? FileManager.default.homeDirectoryForCurrentUser.path : homeValue
        var candidates: [String] = [brewBin]
        candidates.append(contentsOf: (processEnvironment["PATH"] ?? "")
            .split(separator: ":")
            .map(String.init))
        candidates.append(home + "/.local/bin")
        candidates.append(home + "/bin")
        candidates.append("/usr/local/bin")
        candidates.append("/opt/homebrew/bin")
        candidates.append("/usr/bin")
        candidates.append("/bin")
        candidates.append("/usr/sbin")
        candidates.append("/sbin")
        var seen = Set<String>()
        var result: [String] = []
        for candidate in candidates where !candidate.isEmpty && !seen.contains(candidate) {
            seen.insert(candidate)
            result.append(candidate)
        }
        return result.joined(separator: ":")
    }

    private static func restartFailureDetail(
        commandResult: ProcessResult,
        probe: BrokerProbeResult
    ) -> String {
        let commandDetail = detail(for: commandResult)
        switch probe {
        case .running:
            return "The restart command failed: \(commandDetail)."
        case .notRunning:
            if commandResult.exitCode == 0 {
                return "The broker was not running after the restart."
            }
            return "The broker was not running after the restart (\(commandDetail))."
        case .timedOut:
            if commandResult.exitCode == 0 {
                return "The broker did not respond after the restart."
            }
            return "The broker did not respond after the restart (\(commandDetail))."
        }
    }

    static func systemWait(seconds: TimeInterval) async {
        guard seconds > 0 else {
            return
        }
        let value = seconds * 1_000_000_000
        let nanoseconds = value >= Double(UInt64.max) ? UInt64.max : UInt64(value)
        try? await Task.sleep(nanoseconds: nanoseconds)
    }

    private static func detail(for result: ProcessResult) -> String {
        let errorText = result.errorOutput.trimmingCharacters(in: .whitespacesAndNewlines)
        if !errorText.isEmpty {
            return errorText
        }
        let outputText = result.output.trimmingCharacters(in: .whitespacesAndNewlines)
        if !outputText.isEmpty {
            return outputText
        }
        return "exited with code \(result.exitCode)"
    }
}
