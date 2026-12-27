import Darwin
import Foundation

struct FakeRequest: Sendable {
    let method: String
    let target: String
    let headers: [String: String]
    let body: Data
}

private final class RequestLog: @unchecked Sendable {
    private let lock = NSLock()
    private var items: [FakeRequest] = []

    func add(_ request: FakeRequest) {
        lock.lock()
        items.append(request)
        lock.unlock()
    }

    func snapshot() -> [FakeRequest] {
        lock.lock()
        defer { lock.unlock() }
        return items
    }
}

final class Gate: @unchecked Sendable {
    private let semaphore = DispatchSemaphore(value: 0)
    private let lock = NSLock()
    private var didTimeout = false

    func wait(timeout: TimeInterval) -> Bool {
        let result = semaphore.wait(timeout: .now() + timeout)
        if result == .timedOut {
            lock.lock()
            didTimeout = true
            lock.unlock()
            return false
        }
        return true
    }

    func signal() {
        semaphore.signal()
    }

    var timedOut: Bool {
        lock.lock()
        defer { lock.unlock() }
        return didTimeout
    }
}

private enum FakeBrokerError: Error {
    case socketFailed
    case pathTooLong
    case bindFailed
    case listenFailed
}

final class FakeConnection: @unchecked Sendable {
    let fd: Int32

    init(fd: Int32) {
        self.fd = fd
        var one: Int32 = 1
        _ = Darwin.setsockopt(
            fd,
            SOL_SOCKET,
            SO_NOSIGPIPE,
            &one,
            socklen_t(MemoryLayout<Int32>.size)
        )
    }

    func readRequest() -> FakeRequest? {
        let delimiter = Data([13, 10, 13, 10])
        var received = Data()
        var buffer = [UInt8](repeating: 0, count: 4096)
        while received.range(of: delimiter) == nil {
            let count = buffer.withUnsafeMutableBytes { raw in
                Darwin.recv(fd, raw.baseAddress!, raw.count, 0)
            }
            if count <= 0 {
                return nil
            }
            received.append(contentsOf: buffer[0..<count])
            if received.count > 1024 * 1024 {
                return nil
            }
        }
        guard let range = received.range(of: delimiter) else {
            return nil
        }
        let headData = received.subdata(in: received.startIndex..<range.lowerBound)
        var body = received.subdata(in: range.upperBound..<received.endIndex)
        let head = String(decoding: headData, as: UTF8.self)
        let lines = head.components(separatedBy: "\r\n")
        guard let first = lines.first else {
            return nil
        }
        let parts = first.split(separator: " ", omittingEmptySubsequences: true)
        guard parts.count >= 2 else {
            return nil
        }
        let method = String(parts[0])
        let target = String(parts[1])
        var headers: [String: String] = [:]
        for line in lines.dropFirst() {
            guard let colon = line.firstIndex(of: ":") else {
                continue
            }
            let name = String(line[..<colon]).trimmingCharacters(in: .whitespaces).lowercased()
            let value = String(line[line.index(after: colon)...]).trimmingCharacters(in: .whitespaces)
            headers[name] = value
        }
        if let lengthText = headers["content-length"], let length = Int(lengthText), length > 0 {
            while body.count < length {
                let count = buffer.withUnsafeMutableBytes { raw in
                    Darwin.recv(fd, raw.baseAddress!, raw.count, 0)
                }
                if count <= 0 {
                    return nil
                }
                body.append(contentsOf: buffer[0..<count])
            }
            if body.count > length {
                body = Data(body.prefix(length))
            }
        }
        return FakeRequest(method: method, target: target, headers: headers, body: body)
    }

    func write(_ data: Data) {
        guard !data.isEmpty else {
            return
        }
        var sent = 0
        while sent < data.count {
            let written = data.withUnsafeBytes { raw in
                Darwin.send(fd, raw.baseAddress!.advanced(by: sent), raw.count - sent, 0)
            }
            if written < 0 {
                if errno == EINTR {
                    continue
                }
                return
            }
            if written == 0 {
                return
            }
            sent += written
        }
    }

    func write(_ string: String) {
        write(Data(string.utf8))
    }

    func sendJSON(status: Int, reason: String = "OK", body: String) {
        let data = Data(body.utf8)
        var head = "HTTP/1.1 \(status) \(reason)\r\n"
        head += "Content-Type: application/json\r\n"
        head += "Content-Length: \(data.count)\r\n"
        head += "Connection: close\r\n"
        head += "\r\n"
        write(head)
        write(data)
    }

    func sendEmpty(status: Int, reason: String = "No Content") {
        var head = "HTTP/1.1 \(status) \(reason)\r\n"
        head += "Content-Length: 0\r\n"
        head += "Connection: close\r\n"
        head += "\r\n"
        write(head)
    }

    func startChunked(contentType: String = "application/x-ndjson") {
        var head = "HTTP/1.1 200 OK\r\n"
        head += "Content-Type: \(contentType)\r\n"
        head += "Transfer-Encoding: chunked\r\n"
        head += "Connection: close\r\n"
        head += "\r\n"
        write(head)
    }

    func sendChunk(_ data: Data) {
        write("\(String(data.count, radix: 16))\r\n")
        write(data)
        write("\r\n")
    }

    func sendChunk(_ string: String) {
        sendChunk(Data(string.utf8))
    }

    func endChunks() {
        write("0\r\n\r\n")
    }

    func waitForPeerClose(timeout: TimeInterval) -> Bool {
        let deadline = Date().addingTimeInterval(timeout)
        while true {
            let remaining = deadline.timeIntervalSinceNow
            if remaining <= 0 {
                return false
            }
            let milliseconds = Swift.max(1, Swift.min(Int(remaining * 1000), Int(Int32.max)))
            var descriptor = pollfd(fd: fd, events: Int16(POLLIN), revents: 0)
            let ready = Darwin.poll(&descriptor, 1, Int32(milliseconds))
            if ready < 0 {
                if errno == EINTR {
                    continue
                }
                return false
            }
            if ready == 0 {
                return false
            }
            var byte: UInt8 = 0
            let count = Darwin.recv(fd, &byte, 1, 0)
            if count == 0 {
                return true
            }
            if count < 0 {
                if errno == EINTR {
                    continue
                }
                return true
            }
        }
    }
}

final class SilentPeer: @unchecked Sendable {
    let socketPath: String
    private let directoryPath: String
    private let listenFD: Int32
    private let lock = NSLock()
    private var acceptedFD: Int32?
    private var stopped = false
    private let accepted = TestFlag()

    init() throws {
        let directory = "/tmp/tara-silent-\(getpid())-\(UUID().uuidString.prefix(8))"
        let path = directory + "/control.sock"
        self.directoryPath = directory
        self.socketPath = path
        try FileManager.default.createDirectory(atPath: directory, withIntermediateDirectories: true)
        let fd = Darwin.socket(AF_UNIX, SOCK_STREAM, 0)
        guard fd >= 0 else {
            throw FakeBrokerError.socketFailed
        }
        let pathBytes = Array(path.utf8)
        guard pathBytes.count < 104 else {
            Darwin.close(fd)
            throw FakeBrokerError.pathTooLong
        }
        var address = sockaddr_un()
        address.sun_family = sa_family_t(AF_UNIX)
        address.sun_len = UInt8(MemoryLayout<sockaddr_un>.size)
        withUnsafeMutableBytes(of: &address.sun_path) { raw in
            for (index, byte) in pathBytes.enumerated() {
                raw[index] = byte
            }
            raw[pathBytes.count] = 0
        }
        let bound = withUnsafePointer(to: &address) { pointer in
            pointer.withMemoryRebound(to: sockaddr.self, capacity: 1) { socketAddress in
                Darwin.bind(fd, socketAddress, socklen_t(MemoryLayout<sockaddr_un>.size))
            }
        }
        guard bound == 0 else {
            Darwin.close(fd)
            throw FakeBrokerError.bindFailed
        }
        guard Darwin.listen(fd, 16) == 0 else {
            Darwin.close(fd)
            throw FakeBrokerError.listenFailed
        }
        self.listenFD = fd
        Thread.detachNewThread { [weak self] in
            self?.acceptLoop()
        }
    }

    deinit {
        stop()
    }

    func waitForAccept(timeout: TimeInterval = 10.0) async -> Bool {
        await waitFor(timeout: timeout) { self.accepted.isSet }
    }

    func waitForPeerClose(timeout: TimeInterval = 10.0) async -> Bool {
        let deadline = Date().addingTimeInterval(timeout)
        while Date() < deadline {
            if peerClosed() {
                return true
            }
            try? await Task.sleep(nanoseconds: 5_000_000)
        }
        return peerClosed()
    }

    private func peerClosed() -> Bool {
        lock.lock()
        let fd = acceptedFD
        lock.unlock()
        guard let fd else {
            return false
        }
        var buffer = [UInt8](repeating: 0, count: 64 * 1024)
        while true {
            var descriptor = pollfd(fd: fd, events: Int16(POLLIN), revents: 0)
            let ready = Darwin.poll(&descriptor, 1, 0)
            if ready < 0 {
                if errno == EINTR {
                    continue
                }
                return false
            }
            if ready == 0 {
                return false
            }
            let count = buffer.withUnsafeMutableBytes { raw in
                Darwin.recv(fd, raw.baseAddress!, raw.count, Int32(MSG_DONTWAIT))
            }
            if count == 0 {
                return true
            }
            if count < 0 {
                if errno == EINTR {
                    continue
                }
                if errno == EAGAIN || errno == EWOULDBLOCK {
                    return false
                }
                return true
            }
        }
    }

    func stop() {
        lock.lock()
        if stopped {
            lock.unlock()
            return
        }
        stopped = true
        let fd = acceptedFD
        acceptedFD = nil
        lock.unlock()
        if let fd {
            Darwin.close(fd)
        }
        try? FileManager.default.removeItem(atPath: directoryPath)
    }

    private func acceptLoop() {
        defer {
            Darwin.close(listenFD)
        }
        while !shouldStop() {
            var descriptor = pollfd(fd: listenFD, events: Int16(POLLIN), revents: 0)
            let ready = Darwin.poll(&descriptor, 1, 20)
            if ready <= 0 {
                continue
            }
            let clientFD = Darwin.accept(listenFD, nil, nil)
            if clientFD < 0 {
                continue
            }
            lock.lock()
            if stopped {
                lock.unlock()
                Darwin.close(clientFD)
                return
            }
            acceptedFD = clientFD
            lock.unlock()
            accepted.set()
            return
        }
    }

    private func shouldStop() -> Bool {
        lock.lock()
        defer {
            lock.unlock()
        }
        return stopped
    }
}

final class RefusingSocket: @unchecked Sendable {
    let socketPath: String
    private let directoryPath: String
    private let fd: Int32
    private let lock = NSLock()
    private var stopped = false

    init(path: String) throws {
        self.socketPath = path
        self.directoryPath = URL(fileURLWithPath: path).deletingLastPathComponent().path
        try FileManager.default.createDirectory(atPath: directoryPath, withIntermediateDirectories: true)
        let fd = Darwin.socket(AF_UNIX, SOCK_STREAM, 0)
        guard fd >= 0 else {
            throw FakeBrokerError.socketFailed
        }
        let pathBytes = Array(path.utf8)
        guard pathBytes.count < 104 else {
            Darwin.close(fd)
            throw FakeBrokerError.pathTooLong
        }
        var address = sockaddr_un()
        address.sun_family = sa_family_t(AF_UNIX)
        address.sun_len = UInt8(MemoryLayout<sockaddr_un>.size)
        withUnsafeMutableBytes(of: &address.sun_path) { raw in
            for (index, byte) in pathBytes.enumerated() {
                raw[index] = byte
            }
            raw[pathBytes.count] = 0
        }
        let bound = withUnsafePointer(to: &address) { pointer in
            pointer.withMemoryRebound(to: sockaddr.self, capacity: 1) { socketAddress in
                Darwin.bind(fd, socketAddress, socklen_t(MemoryLayout<sockaddr_un>.size))
            }
        }
        guard bound == 0 else {
            Darwin.close(fd)
            throw FakeBrokerError.bindFailed
        }
        self.fd = fd
    }

    deinit {
        stop()
    }

    func stop() {
        lock.lock()
        if stopped {
            lock.unlock()
            return
        }
        stopped = true
        lock.unlock()
        Darwin.close(fd)
        try? FileManager.default.removeItem(atPath: directoryPath)
    }
}

final class FakeBroker: @unchecked Sendable {
    let socketPath: String
    private let directoryPath: String
    private let listenFD: Int32
    private let handler: @Sendable (FakeRequest, FakeConnection) -> Void
    private let concurrentConnections: Bool
    private let log = RequestLog()
    private let lock = NSLock()
    private var stopped = false
    private var didStop = false

    init(
        concurrentConnections: Bool = false,
        handler: @escaping @Sendable (FakeRequest, FakeConnection) -> Void
    ) throws {
        self.handler = handler
        self.concurrentConnections = concurrentConnections
        let directory = "/tmp/tara-\(getpid())-\(UUID().uuidString.prefix(8))"
        let path = directory + "/control.sock"
        self.directoryPath = directory
        self.socketPath = path
        try FileManager.default.createDirectory(atPath: directory, withIntermediateDirectories: true)

        let fd = Darwin.socket(AF_UNIX, SOCK_STREAM, 0)
        guard fd >= 0 else {
            throw FakeBrokerError.socketFailed
        }
        let pathBytes = Array(path.utf8)
        guard pathBytes.count < 104 else {
            Darwin.close(fd)
            throw FakeBrokerError.pathTooLong
        }
        var address = sockaddr_un()
        address.sun_family = sa_family_t(AF_UNIX)
        address.sun_len = UInt8(MemoryLayout<sockaddr_un>.size)
        withUnsafeMutableBytes(of: &address.sun_path) { raw in
            for (index, byte) in pathBytes.enumerated() {
                raw[index] = byte
            }
            raw[pathBytes.count] = 0
        }
        let bound = withUnsafePointer(to: &address) { pointer in
            pointer.withMemoryRebound(to: sockaddr.self, capacity: 1) { socketAddress in
                Darwin.bind(fd, socketAddress, socklen_t(MemoryLayout<sockaddr_un>.size))
            }
        }
        guard bound == 0 else {
            Darwin.close(fd)
            throw FakeBrokerError.bindFailed
        }
        guard Darwin.listen(fd, 16) == 0 else {
            Darwin.close(fd)
            throw FakeBrokerError.listenFailed
        }
        self.listenFD = fd
        Thread.detachNewThread { [weak self] in
            self?.acceptLoop()
        }
    }

    func requests() -> [FakeRequest] {
        log.snapshot()
    }

    func stop() {
        lock.lock()
        if didStop {
            lock.unlock()
            return
        }
        didStop = true
        stopped = true
        lock.unlock()
        try? FileManager.default.removeItem(atPath: directoryPath)
    }

    private func shouldStop() -> Bool {
        lock.lock()
        defer { lock.unlock() }
        return stopped
    }

    private func acceptLoop() {
        defer {
            Darwin.close(listenFD)
        }
        while !shouldStop() {
            var descriptor = pollfd(fd: listenFD, events: Int16(POLLIN), revents: 0)
            let ready = Darwin.poll(&descriptor, 1, 20)
            if ready <= 0 {
                continue
            }
            let clientFD = Darwin.accept(listenFD, nil, nil)
            if clientFD < 0 {
                continue
            }
            if concurrentConnections {
                Thread.detachNewThread { [weak self] in
                    self?.handleConnection(clientFD)
                }
            } else {
                handleConnection(clientFD)
            }
        }
    }

    private func handleConnection(_ fd: Int32) {
        defer {
            Darwin.close(fd)
        }
        let connection = FakeConnection(fd: fd)
        guard let request = connection.readRequest() else {
            return
        }
        log.add(request)
        handler(request, connection)
    }
}
