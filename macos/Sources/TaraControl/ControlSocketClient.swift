import Darwin
import Foundation

public struct ControlSocketClient: Sendable {
    // Socket calls block, so they run on a private queue, not the Swift cooperative pool.
    private static let ioQueue = DispatchQueue(
        label: "tara.control.socket",
        attributes: .concurrent
    )

    public let socketPath: String
    private let requestTimeout: TimeInterval
    private let loginTimeout: TimeInterval

    public init() {
        self.init(socketPath: Self.defaultSocketPath)
    }

    public init(
        socketPath: String,
        requestTimeout: TimeInterval = 5,
        loginTimeout: TimeInterval = 10
    ) {
        self.socketPath = socketPath
        self.requestTimeout = requestTimeout
        self.loginTimeout = loginTimeout
    }

    public init(
        stateDirectory: URL,
        requestTimeout: TimeInterval = 5,
        loginTimeout: TimeInterval = 10
    ) {
        self.init(
            socketPath: stateDirectory.appendingPathComponent("control.sock").path,
            requestTimeout: requestTimeout,
            loginTimeout: loginTimeout
        )
    }

    public static var defaultStateDirectory: URL {
        FileManager.default.homeDirectoryForCurrentUser
            .appendingPathComponent(".local", isDirectory: true)
            .appendingPathComponent("state", isDirectory: true)
            .appendingPathComponent("tara-brokerd", isDirectory: true)
    }

    public static var defaultSocketPath: String {
        defaultStateDirectory.appendingPathComponent("control.sock").path
    }

    public func services() async throws -> [ServiceStatus] {
        let result = try await perform(
            method: "GET",
            path: "/v1/services",
            timeout: requestTimeout
        )
        let data = try checkedBody(result)
        do {
            return try JSONDecoder().decode([ServiceStatus].self, from: data)
        } catch {
            throw ControlError.invalidResponse("cannot decode services")
        }
    }

    public func beginLogin(service: String, method: String? = nil, binding: String? = nil) async throws -> String {
        let selection = LoginSelection(method: method, binding: binding)
        let body: Data
        do {
            body = try JSONEncoder().encode(selection)
        } catch {
            throw ControlError.invalidResponse("cannot encode the login request")
        }
        let path = "/v1/login/\(Self.percentEncode(service))"
        let result = try await perform(
            method: "POST",
            path: path,
            headers: ["Content-Type": "application/json"],
            body: body,
            timeout: loginTimeout
        )
        let data = try checkedBody(result)
        do {
            return try JSONDecoder().decode(LoginStarted.self, from: data).attemptID
        } catch {
            throw ControlError.invalidResponse("cannot decode the login answer")
        }
    }

    public func events(service: String, attemptID: String? = nil) -> AsyncThrowingStream<LoginEvent, Error> {
        var path = "/v1/login/\(Self.percentEncode(service))/events"
        if let attemptID {
            path += "?attempt_id=\(Self.percentEncode(attemptID))"
        }
        let socketPath = self.socketPath
        let box = SocketBox()

        return AsyncThrowingStream { continuation in
            continuation.onTermination = { _ in
                box.cancel()
            }
            Self.ioQueue.async {
                do {
                    if box.isCancelled {
                        throw CancellationError()
                    }
                    let connection = try SocketConnection.open(path: socketPath)
                    box.attach(connection.fd)
                    defer {
                        box.detach()
                        connection.close()
                    }
                    if box.isCancelled {
                        box.cancel()
                        throw CancellationError()
                    }
                    try connection.writeRequest(method: "GET", path: path)
                    let head = try connection.readResponseHead()
                    if head.status != 200 {
                        let body = try connection.readBody()
                        let message = (try? JSONDecoder().decode(Refusal.self, from: body))?.error ?? "request failed"
                        throw ControlError.refused(status: head.status, message: message)
                    }
                    try Self.readEvents(from: connection) { event in
                        _ = continuation.yield(event)
                    }
                    continuation.finish()
                } catch {
                    if box.isCancelled {
                        continuation.finish()
                    } else {
                        continuation.finish(throwing: error)
                    }
                }
            }
        }
    }

    public func cancelLogin(service: String, attemptID: String) async throws {
        let path = "/v1/login/\(Self.percentEncode(service))?attempt_id=\(Self.percentEncode(attemptID))"
        let result = try await perform(
            method: "DELETE",
            path: path,
            timeout: requestTimeout
        )
        _ = try checkedBody(result)
    }

    public func unlock(password: String) async throws -> UnlockStatus {
        let body: Data
        do {
            body = try JSONEncoder().encode(UnlockRequest(password: password))
        } catch {
            throw ControlError.invalidResponse("cannot encode the unlock request")
        }
        let result = try await perform(
            method: "POST",
            path: "/v1/unlock",
            headers: ["Content-Type": "application/json"],
            body: body,
            timeout: requestTimeout
        )
        if let reply = try? JSONDecoder().decode(UnlockReply.self, from: result.body),
           let status = reply.value {
            return status
        }
        let message = (try? JSONDecoder().decode(Refusal.self, from: result.body))?.error ?? "request failed"
        throw ControlError.refused(status: result.status, message: message)
    }

    public func about() async throws -> About? {
        let result = try await perform(
            method: "GET",
            path: "/v1/about",
            timeout: requestTimeout
        )
        if result.status == 404 {
            return nil
        }
        let data = try checkedBody(result)
        do {
            return try JSONDecoder().decode(About.self, from: data)
        } catch {
            throw ControlError.invalidResponse("cannot decode about")
        }
    }

    private func perform(
        method: String,
        path: String,
        headers: [String: String] = [:],
        body: Data? = nil,
        timeout: TimeInterval
    ) async throws -> HTTPResult {
        try Task.checkCancellation()
        let socketPath = self.socketPath
        let box = SocketBox()
        return try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<HTTPResult, Error>) in
                Self.ioQueue.async {
                    do {
                        let result = try ControlSocketClient.requestOnce(
                            socketPath: socketPath,
                            box: box,
                            method: method,
                            path: path,
                            headers: headers,
                            body: body,
                            timeout: timeout
                        )
                        if box.isCancelled {
                            continuation.resume(throwing: CancellationError())
                        } else {
                            continuation.resume(returning: result)
                        }
                    } catch {
                        if box.isCancelled {
                            continuation.resume(throwing: CancellationError())
                        } else {
                            continuation.resume(throwing: error)
                        }
                    }
                }
            }
        } onCancel: {
            box.cancel()
        }
    }

    private static func requestOnce(
        socketPath: String,
        box: SocketBox,
        method: String,
        path: String,
        headers: [String: String],
        body: Data?,
        timeout: TimeInterval
    ) throws -> HTTPResult {
        if box.isCancelled {
            throw CancellationError()
        }
        let connection = try SocketConnection.open(path: socketPath, timeout: timeout)
        box.attach(connection.fd)
        defer {
            box.detach()
            connection.close()
        }
        if box.isCancelled {
            throw CancellationError()
        }
        try connection.writeRequest(method: method, path: path, headers: headers, body: body)
        let head = try connection.readResponseHead()
        let data = try connection.readBody()
        return HTTPResult(status: head.status, headers: head.headers, body: data)
    }

    private func checkedBody(_ result: HTTPResult) throws -> Data {
        if (200..<300).contains(result.status) {
            return result.body
        }
        let message = (try? JSONDecoder().decode(Refusal.self, from: result.body))?.error ?? "request failed"
        throw ControlError.refused(status: result.status, message: message)
    }

    private static let maxEventLineBytes = 256 * 1024

    private static func decodeEventLine(_ lineData: Data, decoder: JSONDecoder) throws -> LoginEvent? {
        var line = lineData
        if line.last == 13 {
            line.removeLast()
        }
        if line.isEmpty {
            return nil
        }
        if line.count >= maxEventLineBytes {
            throw ControlError.invalidResponse("event line too long")
        }
        do {
            return try decoder.decode(LoginEvent.self, from: line)
        } catch {
            throw ControlError.invalidResponse("invalid login event")
        }
    }

    private static func readEvents(from connection: SocketConnection, onEvent: (LoginEvent) -> Void) throws {
        let decoder = JSONDecoder()
        var buffer = Data()

        while let chunk = try connection.nextBodyChunk(max: 16 * 1024) {
            buffer.append(contentsOf: chunk)
            while let newline = buffer.firstIndex(of: 10) {
                let after = buffer.index(after: newline)
                let line = Data(buffer[buffer.startIndex..<newline])
                buffer.removeSubrange(buffer.startIndex..<after)
                if let event = try decodeEventLine(line, decoder: decoder) {
                    onEvent(event)
                }
            }
            if buffer.count >= maxEventLineBytes {
                throw ControlError.invalidResponse("event line too long")
            }
        }
        if !buffer.isEmpty, let event = try decodeEventLine(buffer, decoder: decoder) {
            onEvent(event)
        }
    }

    private static let allowedURLCharacters = CharacterSet(
        charactersIn: "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~"
    )

    private static func percentEncode(_ value: String) -> String {
        value.addingPercentEncoding(withAllowedCharacters: allowedURLCharacters) ?? value
    }
}

private struct LoginSelection: Encodable {
    let method: String?
    let binding: String?
}

private struct LoginStarted: Decodable {
    let attemptID: String

    enum CodingKeys: String, CodingKey {
        case attemptID = "attempt_id"
    }
}

private struct Refusal: Decodable {
    let error: String
}

private struct UnlockRequest: Encodable {
    let password: String
}

private struct UnlockReply: Decodable {
    let status: String
    let waitSeconds: Int?

    enum CodingKeys: String, CodingKey {
        case status
        case waitSeconds = "wait_seconds"
    }

    var value: UnlockStatus? {
        switch status {
        case "unlocked":
            return .unlocked
        case "wrong_password":
            return .wrongPassword
        case "wait":
            return .wait(seconds: Swift.max(1, waitSeconds ?? 1))
        case "no_password":
            return .noPassword
        case "recovery_needed":
            return .recoveryNeeded
        default:
            return nil
        }
    }
}

private struct HTTPResult: Sendable {
    let status: Int
    let headers: [String: String]
    let body: Data
}

private final class SocketBox: @unchecked Sendable {
    private let lock = NSLock()
    private var fd: Int32?
    private var cancelled = false

    var isCancelled: Bool {
        lock.lock()
        defer {
            lock.unlock()
        }
        return cancelled
    }

    func attach(_ fd: Int32) {
        lock.lock()
        self.fd = fd
        if cancelled {
            _ = Darwin.shutdown(fd, SHUT_RDWR)
        }
        lock.unlock()
    }

    func detach() {
        lock.lock()
        fd = nil
        lock.unlock()
    }

    func cancel() {
        lock.lock()
        cancelled = true
        if let fd = fd {
            _ = Darwin.shutdown(fd, SHUT_RDWR)
        }
        lock.unlock()
    }
}

private final class SocketConnection {
    let fd: Int32
    private let deadline: TimeInterval?
    private var closed = false
    private var pending = Data()
    private var bodyMode = BodyMode.none
    private var contentRemaining = 0
    private var chunkRemaining = 0
    private var chunksFinished = false
    private var statusCode = 0
    private var headers: [String: String] = [:]

    private enum BodyMode {
        case none
        case contentLength
        case chunked
        case untilEOF
    }

    private init(fd: Int32, deadline: TimeInterval?) {
        self.fd = fd
        self.deadline = deadline
    }

    deinit {
        close()
    }

    func close() {
        guard !closed else {
            return
        }
        closed = true
        Darwin.close(fd)
    }

    static func open(path: String, timeout: TimeInterval? = nil) throws -> SocketConnection {
        let pathBytes = Array(path.utf8)
        guard pathBytes.count < 104 else {
            throw ControlError.socketPathTooLong
        }

        let fd = Darwin.socket(AF_UNIX, SOCK_STREAM, 0)
        guard fd >= 0 else {
            throw ControlError.brokerNotRunning
        }

        var one: Int32 = 1
        _ = Darwin.setsockopt(
            fd,
            SOL_SOCKET,
            SO_NOSIGPIPE,
            &one,
            socklen_t(MemoryLayout<Int32>.size)
        )

        var address = sockaddr_un()
        address.sun_family = sa_family_t(AF_UNIX)
        address.sun_len = UInt8(MemoryLayout<sockaddr_un>.size)
        withUnsafeMutableBytes(of: &address.sun_path) { raw in
            for (index, byte) in pathBytes.enumerated() {
                raw[index] = byte
            }
            raw[pathBytes.count] = 0
        }

        let connected = withUnsafePointer(to: &address) { pointer in
            pointer.withMemoryRebound(to: sockaddr.self, capacity: 1) { socketAddress in
                Darwin.connect(fd, socketAddress, socklen_t(MemoryLayout<sockaddr_un>.size))
            }
        }
        guard connected == 0 else {
            Darwin.close(fd)
            throw ControlError.brokerNotRunning
        }
        if timeout != nil {
            let flags = Darwin.fcntl(fd, F_GETFL, 0)
            if flags >= 0 {
                _ = Darwin.fcntl(fd, F_SETFL, flags | O_NONBLOCK)
            }
        }
        let deadline = timeout.map { ProcessInfo.processInfo.systemUptime + max(0, $0) }
        return SocketConnection(fd: fd, deadline: deadline)
    }

    func writeRequest(
        method: String,
        path: String,
        headers: [String: String] = [:],
        body: Data? = nil
    ) throws {
        var head = "\(method) \(path) HTTP/1.1\r\n"
        head += "Host: localhost\r\n"
        head += "Connection: close\r\n"
        for key in headers.keys.sorted() {
            head += "\(key): \(headers[key] ?? "")\r\n"
        }
        if let body {
            head += "Content-Length: \(body.count)\r\n"
        }
        head += "\r\n"
        try writeAll(Data(head.utf8))
        if let body {
            try writeAll(body)
        }
    }

    func readResponseHead() throws -> (status: Int, headers: [String: String]) {
        let delimiter = Data([13, 10, 13, 10])
        let maxHeaderBytes = 64 * 1024
        while pending.range(of: delimiter) == nil {
            if pending.count > maxHeaderBytes {
                throw ControlError.invalidResponse("response header too large")
            }
            if !(try fill()) {
                throw ControlError.invalidResponse("connection closed before response")
            }
        }
        guard let range = pending.range(of: delimiter) else {
            throw ControlError.invalidResponse("malformed response header")
        }
        let headData = pending.subdata(in: pending.startIndex..<range.lowerBound)
        pending.removeSubrange(pending.startIndex..<range.upperBound)
        guard let head = String(data: headData, encoding: .utf8) else {
            throw ControlError.invalidResponse("malformed response header")
        }
        let lines = head.components(separatedBy: "\r\n")
        guard let statusLine = lines.first else {
            throw ControlError.invalidResponse("missing status line")
        }
        let parts = statusLine.split(separator: " ", maxSplits: 2, omittingEmptySubsequences: true)
        guard parts.count >= 2, let code = Int(parts[1]) else {
            throw ControlError.invalidResponse("bad status line")
        }

        var parsed: [String: String] = [:]
        for line in lines.dropFirst() {
            guard let colon = line.firstIndex(of: ":") else {
                continue
            }
            let name = String(line[..<colon]).trimmingCharacters(in: .whitespaces).lowercased()
            let value = String(line[line.index(after: colon)...]).trimmingCharacters(in: .whitespaces)
            if let old = parsed[name] {
                parsed[name] = old + "," + value
            } else {
                parsed[name] = value
            }
        }
        statusCode = code
        headers = parsed
        configureBody()
        return (code, parsed)
    }

    func nextBodyChunk(max: Int) throws -> Data? {
        switch bodyMode {
        case .none:
            return nil
        case .contentLength:
            if contentRemaining == 0 {
                return nil
            }
            while pending.isEmpty {
                if !(try fill()) {
                    throw ControlError.invalidResponse("response ended early")
                }
            }
            let count = Swift.min(contentRemaining, Swift.min(pending.count, max))
            let chunk = take(count)
            contentRemaining -= count
            return chunk
        case .untilEOF:
            if pending.isEmpty {
                if !(try fill()) {
                    return nil
                }
            }
            return take(Swift.min(pending.count, max))
        case .chunked:
            return try nextChunked(max: max)
        }
    }

    func readBody() throws -> Data {
        var body = Data()
        while let chunk = try nextBodyChunk(max: 64 * 1024) {
            body.append(contentsOf: chunk)
        }
        return body
    }

    private func configureBody() {
        if statusCode == 204 || statusCode == 304 || (100..<200).contains(statusCode) {
            bodyMode = .none
            return
        }
        if let encoding = headers["transfer-encoding"], encoding.lowercased().contains("chunked") {
            bodyMode = .chunked
            return
        }
        if let lengthText = headers["content-length"], let length = Int(lengthText), length >= 0 {
            contentRemaining = length
            bodyMode = length == 0 ? .none : .contentLength
            return
        }
        bodyMode = .untilEOF
    }

    private enum WaitEvent {
        case readable
        case writable

        var pollEvents: Int16 {
            switch self {
            case .readable:
                return Int16(POLLIN)
            case .writable:
                return Int16(POLLOUT)
            }
        }

        var failureMessage: String {
            switch self {
            case .readable:
                return "read failed"
            case .writable:
                return "write failed"
            }
        }
    }

    private func waitFor(_ event: WaitEvent) throws {
        guard let deadline else {
            return
        }
        while true {
            let remaining = deadline - ProcessInfo.processInfo.systemUptime
            if remaining <= 0 {
                throw ControlError.timedOut
            }
            let milliseconds = Swift.max(1, Swift.min(Int((remaining * 1000).rounded(.up)), Int(Int32.max)))
            var descriptor = pollfd(fd: fd, events: event.pollEvents, revents: 0)
            let ready = Darwin.poll(&descriptor, 1, Int32(milliseconds))
            if ready > 0 {
                return
            }
            if ready == 0 {
                if ProcessInfo.processInfo.systemUptime >= deadline {
                    throw ControlError.timedOut
                }
                continue
            }
            if errno == EINTR {
                continue
            }
            throw ControlError.invalidResponse(event.failureMessage)
        }
    }

    private var ioFlags: Int32 {
        deadline == nil ? 0 : Int32(MSG_DONTWAIT)
    }

    private func fill() throws -> Bool {
        var buffer = [UInt8](repeating: 0, count: 16 * 1024)
        while true {
            try waitFor(.readable)
            let received = buffer.withUnsafeMutableBytes { raw in
                Darwin.recv(fd, raw.baseAddress!, raw.count, ioFlags)
            }
            if received < 0 {
                if errno == EINTR {
                    continue
                }
                if errno == EAGAIN || errno == EWOULDBLOCK {
                    continue
                }
                throw ControlError.invalidResponse("read failed")
            }
            if received == 0 {
                return false
            }
            pending.append(contentsOf: buffer[0..<received])
            return true
        }
    }

    private func writeAll(_ data: Data) throws {
        guard !data.isEmpty else {
            return
        }
        var sent = 0
        while sent < data.count {
            try waitFor(.writable)
            let written = data.withUnsafeBytes { raw in
                Darwin.send(fd, raw.baseAddress!.advanced(by: sent), raw.count - sent, ioFlags)
            }
            if written < 0 {
                if errno == EINTR {
                    continue
                }
                if errno == EAGAIN || errno == EWOULDBLOCK {
                    continue
                }
                throw ControlError.invalidResponse("write failed")
            }
            if written == 0 {
                throw ControlError.invalidResponse("write failed")
            }
            sent += written
        }
    }

    private func take(_ count: Int) -> Data {
        let result = Data(pending.prefix(count))
        pending.removeFirst(count)
        return result
    }

    private func nextChunked(max: Int) throws -> Data? {
        let crlf = Data([13, 10])
        while true {
            if chunkRemaining > 0 {
                while pending.isEmpty {
                    if !(try fill()) {
                        throw ControlError.invalidResponse("chunk ended early")
                    }
                }
                let count = Swift.min(chunkRemaining, Swift.min(pending.count, max))
                let chunk = take(count)
                chunkRemaining -= count
                if chunkRemaining == 0 {
                    while pending.count < 2 {
                        if !(try fill()) {
                            throw ControlError.invalidResponse("chunk ended early")
                        }
                    }
                    let ending = Data(pending.prefix(2))
                    guard ending == crlf else {
                        throw ControlError.invalidResponse("bad chunk ending")
                    }
                    pending.removeFirst(2)
                }
                return chunk
            }
            if chunksFinished {
                return nil
            }
            let line = try readCRLFLine()
            let separatorParts = line.split(separator: ";", maxSplits: 1, omittingEmptySubsequences: false)
            let sizePart = separatorParts.first.map(String.init) ?? ""
            let sizeText = sizePart.trimmingCharacters(in: .whitespaces)
            guard let size = Int(sizeText, radix: 16), size >= 0 else {
                throw ControlError.invalidResponse("bad chunk size")
            }
            if size == 0 {
                while true {
                    let trailer = try readCRLFLine()
                    if trailer.isEmpty {
                        break
                    }
                }
                chunksFinished = true
                return nil
            }
            chunkRemaining = size
        }
    }

    private func readCRLFLine() throws -> String {
        let crlf = Data([13, 10])
        while pending.range(of: crlf) == nil {
            if pending.count > 4096 {
                throw ControlError.invalidResponse("chunk line too long")
            }
            if !(try fill()) {
                throw ControlError.invalidResponse("chunk ended early")
            }
        }
        guard let range = pending.range(of: crlf) else {
            throw ControlError.invalidResponse("bad chunk line")
        }
        let lineData = pending.subdata(in: pending.startIndex..<range.lowerBound)
        pending.removeSubrange(pending.startIndex..<range.upperBound)
        guard let line = String(data: lineData, encoding: .utf8) else {
            throw ControlError.invalidResponse("bad chunk line")
        }
        return line
    }
}
