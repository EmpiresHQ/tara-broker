import Foundation

public struct ProcessResult: Equatable, Sendable {
    public let exitCode: Int32
    public let output: String
    public let errorOutput: String

    public init(exitCode: Int32, output: String = "", errorOutput: String = "") {
        self.exitCode = exitCode
        self.output = output
        self.errorOutput = errorOutput
    }
}

public protocol ProcessRunning: Sendable {
    func run(
        executable: String,
        arguments: [String],
        environment: [String: String]
    ) async -> ProcessResult
}

public struct SystemProcessRunner: ProcessRunning {
    public init() {}

    public func run(
        executable: String,
        arguments: [String],
        environment: [String: String]
    ) async -> ProcessResult {
        await withCheckedContinuation { continuation in
            DispatchQueue.global().async {
                let process = Process()
                process.executableURL = URL(fileURLWithPath: executable)
                process.arguments = arguments
                var merged = ProcessInfo.processInfo.environment
                for (key, value) in environment {
                    merged[key] = value
                }
                process.environment = merged
                let outPipe = Pipe()
                let errPipe = Pipe()
                process.standardOutput = outPipe
                process.standardError = errPipe
                do {
                    try process.run()
                } catch {
                    continuation.resume(returning: ProcessResult(
                        exitCode: 127,
                        output: "",
                        errorOutput: error.localizedDescription
                    ))
                    return
                }
                let group = DispatchGroup()
                let outBox = DataBox()
                let errBox = DataBox()
                let outHandle = outPipe.fileHandleForReading
                let errHandle = errPipe.fileHandleForReading
                group.enter()
                DispatchQueue.global().async {
                    outBox.set(outHandle.readDataToEndOfFile())
                    group.leave()
                }
                group.enter()
                DispatchQueue.global().async {
                    errBox.set(errHandle.readDataToEndOfFile())
                    group.leave()
                }
                process.waitUntilExit()
                group.wait()
                continuation.resume(returning: ProcessResult(
                    exitCode: process.terminationStatus,
                    output: String(decoding: outBox.get(), as: UTF8.self),
                    errorOutput: String(decoding: errBox.get(), as: UTF8.self)
                ))
            }
        }
    }
}

public protocol URLOpener: Sendable {
    func open(_ url: URL)
}

private final class DataBox: @unchecked Sendable {
    private let lock = NSLock()
    private var data = Data()

    func set(_ value: Data) {
        lock.lock()
        data = value
        lock.unlock()
    }

    func get() -> Data {
        lock.lock()
        defer { lock.unlock() }
        return data
    }
}
