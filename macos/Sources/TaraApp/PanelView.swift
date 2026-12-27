import AppKit
import CoreImage
import CoreImage.CIFilterBuiltins
import SwiftUI
import TaraControl

@MainActor
struct PanelView: View {
    @ObservedObject var store: ModelStore

    private var model: MenuBarViewModel {
        store.model
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            if model.brokerRunning {
                if model.rows.isEmpty {
                    Text("No services")
                        .foregroundColor(.secondary)
                }
                ForEach(model.rows, id: \.service) { row in
                    ServiceRowView(row: row, model: model)
                }
                if let message = model.statusMessage {
                    Text(message)
                        .font(.caption)
                        .foregroundColor(.red)
                }
            } else {
                Text(model.statusMessage ?? "The broker is not running.")
                    .foregroundColor(.secondary)
            }

            if showsUpdateSection {
                VStack(alignment: .leading, spacing: 4) {
                    updateStatusView
                    updateActionView
                }
            }

            if let note = model.updateNote {
                Text(note)
                    .font(.caption)
                    .foregroundColor(.secondary)
            }

            if let message = model.notificationsMessage {
                VStack(alignment: .leading, spacing: 4) {
                    Text(message)
                        .font(.caption)
                        .foregroundColor(.secondary)
                    Button("Open Notification Settings") {
                        model.openNotificationSettings()
                    }
                    .controlSize(.small)
                }
            }

            let snapshot = model.login
            if shouldShowLogin(snapshot) {
                Divider()
                LoginPanelView(snapshot: snapshot, model: model)
            }

            if let restartError = model.restartError {
                Text(restartError)
                    .font(.caption)
                    .foregroundColor(.red)
            }

            Divider()
            Button("Open dashboard") {
                model.openDashboard()
            }
            .buttonStyle(.link)

            Button("Restart broker") {
                Task {
                    await model.restartBroker()
                }
            }
            .buttonStyle(.link)

            HStack {
                Spacer()
                Button("Quit") {
                    NSApplication.shared.terminate(nil)
                }
                .controlSize(.small)
            }
        }
        .padding(14)
        .frame(width: 360)
    }

    private var showsUpdateSection: Bool {
        if case .finished = model.updatePhase {
            return false
        }
        return model.hasUnfinishedUpdate || model.isUpdating || model.availableVersion != nil
    }

    @ViewBuilder
    private var updateStatusView: some View {
        switch model.updatePhase {
        case let .running(step, installedVersion):
            if let installedVersion {
                Text("Installed version \(installedVersion).")
                    .font(.caption)
                    .foregroundColor(.secondary)
            }
            Text("Updating: \(step.title)")
                .font(.caption)
        case let .failed(failure, installedVersion):
            if let installedVersion {
                Text("Installed version \(installedVersion).")
                    .font(.caption)
                    .foregroundColor(.secondary)
            }
            Text(failure.message)
                .font(.caption)
                .foregroundColor(.red)
        case let .waitingForFormula(installedVersion):
            Text("Homebrew does not have the release yet (installed version \(installedVersion)).")
                .font(.caption)
                .foregroundColor(.secondary)
        case .idle:
            if let record = model.updateRecord {
                Text("The update to \(record.targetVersion) is unfinished.")
                    .font(.caption)
                    .foregroundColor(.secondary)
            } else if let version = model.availableVersion {
                Text("Version \(version) is available")
                    .font(.caption)
                    .foregroundColor(.secondary)
            }
        case .finished:
            EmptyView()
        }
    }

    @ViewBuilder
    private var updateActionView: some View {
        switch model.updatePhase {
        case .running:
            EmptyView()
        case .failed, .waitingForFormula:
            Button("Retry") {
                Task {
                    await model.retryUpdate()
                }
            }
        case .idle:
            if model.hasUnfinishedUpdate {
                Button("Retry") {
                    Task {
                        await model.retryUpdate()
                    }
                }
            } else if model.availableVersion != nil {
                Button("Update") {
                    Task {
                        await model.startUpdate()
                    }
                }
            }
        case .finished:
            EmptyView()
        }
    }

    private func shouldShowLogin(_ snapshot: LoginAttemptSnapshot) -> Bool {
        switch snapshot.phase {
        case .starting, .pending, .failed:
            return true
        case .idle, .done, .ended:
            return false
        }
    }
}

private struct ServiceRowView: View {
    let row: ServiceRow
    let model: MenuBarViewModel

    var body: some View {
        HStack(spacing: 8) {
            Circle()
                .fill(row.kind == .connected ? Color.green : Color.clear)
                .overlay(
                    Circle()
                        .stroke(row.kind == .connected ? Color.green : Color.secondary, lineWidth: 1.5)
                )
                .frame(width: 10, height: 10)
            Text(row.title)
                .fontWeight(.medium)
            Spacer()
            Text(row.text)
                .foregroundColor(row.kind == .connected ? .secondary : .primary)
            switch row.action {
            case let .login(method, binding):
                Button("Log in") {
                    model.startLogin(service: row.service, method: method, binding: binding)
                }
            case .openDashboard:
                Button("Open dashboard") {
                    model.openDashboard()
                }
            case .none:
                EmptyView()
            }
        }
    }
}

private struct LoginPanelView: View {
    let snapshot: LoginAttemptSnapshot
    let model: MenuBarViewModel

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            Text(title)
                .font(.headline)
            switch snapshot.phase {
            case let .failed(message):
                Text(message)
                    .foregroundColor(.red)
                HStack {
                    Button("Login details") {
                        model.openLoginDetails()
                    }
                    Button("Dismiss") {
                        model.cancelLogin()
                    }
                }
            case .starting:
                Text("Starting login...")
                    .foregroundColor(.secondary)
                Button("Cancel") {
                    model.cancelLogin()
                }
            case .pending:
                promptView
                Button("Cancel") {
                    model.cancelLogin()
                }
            case .idle, .done, .ended:
                EmptyView()
            }
        }
    }

    @ViewBuilder
    private var promptView: some View {
        if let prompt = snapshot.prompt {
            switch prompt {
            case let .qrLink(link):
                QRCodeView(text: link)
                    .id(link)
            case let .qrPNG(encoded):
                if let data = Data(base64Encoded: encoded), let image = NSImage(data: data) {
                    Image(nsImage: image)
                        .interpolation(.none)
                        .resizable()
                        .scaledToFit()
                        .frame(width: 240, height: 240)
                } else {
                    Text("Cannot draw the QR code")
                        .foregroundColor(.secondary)
                }
            case let .compare(code):
                Text(code)
                    .font(.system(size: 44, weight: .bold, design: .monospaced))
                Text("Compare this code with your phone")
                    .font(.callout)
                    .foregroundColor(.secondary)
            case .openDashboard:
                Text("This login has to be finished on the dashboard.")
                Button("Open dashboard") {
                    model.openDashboard()
                }
            }
        } else {
            Text("Waiting for the login...")
                .foregroundColor(.secondary)
        }
    }

    private var title: String {
        if let service = snapshot.service,
           let row = model.rows.first(where: { $0.service == service }) {
            return row.title
        }
        return snapshot.service ?? "Login"
    }
}

private struct QRCodeView: View {
    let text: String

    var body: some View {
        if let image = QRCodeRenderer.image(for: text) {
            Image(nsImage: image)
                .interpolation(.none)
                .resizable()
                .scaledToFit()
                .frame(width: 240, height: 240)
        } else {
            Text("Cannot draw the QR code")
                .foregroundColor(.secondary)
        }
    }
}

private enum QRCodeRenderer {
    private static let context = CIContext()

    static func image(for text: String, side: CGFloat = 240) -> NSImage? {
        guard let data = text.data(using: .utf8) else {
            return nil
        }
        let filter = CIFilter.qrCodeGenerator()
        filter.message = data
        filter.correctionLevel = "M"
        guard let output = filter.outputImage else {
            return nil
        }
        let width = max(output.extent.width, 1)
        let scale = max(1, floor(side / width))
        let scaled = output.transformed(by: CGAffineTransform(scaleX: scale, y: scale))
        guard let cgImage = context.createCGImage(scaled, from: scaled.extent) else {
            return nil
        }
        return NSImage(cgImage: cgImage, size: NSSize(width: side, height: side))
    }
}
