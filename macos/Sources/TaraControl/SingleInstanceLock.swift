import Darwin
import Foundation

public final class SingleInstanceLock {
    private let descriptor: Int32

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
        let descriptor = open(path.path, O_CREAT | O_RDWR, 0o600)
        guard descriptor >= 0 else {
            return nil
        }
        if flock(descriptor, LOCK_EX | LOCK_NB) != 0 {
            close(descriptor)
            return nil
        }
        self.descriptor = descriptor
    }

    deinit {
        close(descriptor)
    }
}
