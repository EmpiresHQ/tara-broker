import Darwin
import Foundation

public final class SingleInstanceLock {
    private let path: URL
    private let lock = NSLock()
    private var descriptor: Int32

    public static var defaultURL: URL {
        FileManager.default.homeDirectoryForCurrentUser
            .appendingPathComponent("Library/Application Support/Tara", isDirectory: true)
            .appendingPathComponent("instance.lock")
    }

    public init?(path: URL = SingleInstanceLock.defaultURL) {
        let directory = path.deletingLastPathComponent()
        try? FileManager.default.createDirectory(
            at: directory,
            withIntermediateDirectories: true
        )
        self.path = path
        self.descriptor = -1
        guard let opened = Self.openLock(path: path) else {
            return nil
        }
        self.descriptor = opened
    }

    deinit {
        release()
    }

    public func release() {
        lock.lock()
        defer {
            lock.unlock()
        }
        guard descriptor >= 0 else {
            return
        }
        _ = flock(descriptor, LOCK_UN)
        _ = close(descriptor)
        descriptor = -1
    }

    @discardableResult
    public func reacquire() -> Bool {
        lock.lock()
        defer {
            lock.unlock()
        }
        if descriptor >= 0 {
            return true
        }
        guard let opened = Self.openLock(path: path) else {
            return false
        }
        descriptor = opened
        return true
    }

    private static func openLock(path: URL) -> Int32? {
        let descriptor = open(path.path, O_CREAT | O_RDWR, 0o600)
        guard descriptor >= 0 else {
            return nil
        }
        if flock(descriptor, LOCK_EX | LOCK_NB) != 0 {
            close(descriptor)
            return nil
        }
        return descriptor
    }
}
