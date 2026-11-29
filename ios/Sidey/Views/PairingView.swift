import SwiftUI
import UIKit
import VisionKit

/// The dashboard issues version 2 pairing codes. Version 1 payloads carry a previously issued token.
struct PairingPayload {
    let url: String?
    let token: String
    var isCode = false

    static func parse(_ string: String) -> PairingPayload? {
        let trimmed = string.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return nil }
        if trimmed.hasPrefix("{") {
            guard let data = trimmed.data(using: .utf8),
                  let dict = try? JSONSerialization.jsonObject(with: data) as? [String: Any]
            else { return nil }
            if dict["v"] as? Int == 2, let code = dict["code"] as? String, !code.isEmpty {
                return PairingPayload(url: dict["url"] as? String, token: code, isCode: true)
            }
            if let token = dict["token"] as? String, !token.isEmpty {
                return PairingPayload(url: dict["url"] as? String, token: token)
            }
            return nil
        }
        return PairingPayload(url: nil, token: trimmed)

    }
}

struct PairingView: View {
    @Environment(SessionStore.self) private var session
    @Environment(DiscoveryService.self) private var discovery
    @Environment(\.dismiss) private var dismiss
    @State private var urlField = ""
    @State private var tokenField = ""
    @State private var showToken = false
    @State private var useIssuedToken = false
    @State private var error: String?
    @State private var scanning = false
    @State private var successTick = 0
    @State private var pairing = false

    /// Camera scanning is unavailable on some devices (and when denied);
    /// the manual form below is always the fallback.
    static var canScan: Bool {
        DataScannerViewController.isSupported && DataScannerViewController.isAvailable
    }

    var body: some View {
        Form {
            Section("Scan") {
                if Self.canScan {
                    Button("Scan Pairing QR") {
                        scanning = true
                    }
                } else {
                    Text("Camera scanning isn't available — enter the details manually below.")
                        .font(.callout)
                        .foregroundStyle(.secondary)
                }
            }
            Section("Nearby servers") {
                if discovery.found.isEmpty {
                    Text(discovery.browsing
                         ? "Looking for Sidey servers on this network…"
                         : "No Sidey servers found on this network.")
                        .font(.callout)
                        .foregroundStyle(.secondary)
                        .accessibilityLabel(discovery.browsing
                            ? "Looking for Sidey servers"
                            : "No Sidey servers found")
                }
                ForEach(discovery.found) { server in
                    Button {
                        urlField = "https://" + server.host
                        error = nil
                    } label: {
                        LabeledContent {
                            badge(for: server)
                        } label: {
                            Text(server.name)
                            Text(server.displayHost)
                                .font(.caption)
                                .foregroundStyle(.secondary)
                        }
                    }
                    .disabled(pairing)
                    .accessibilityLabel("Connect to \(server.name) at \(server.displayHost)")
                    .accessibilityHint(badgeHint(for: server))
                }
                if pairing {
                    ProgressView("Pairing…")
                        .accessibilityLabel("Pairing in progress")
                }
            }
            Section("Manual entry") {
                Toggle("Use existing device token", isOn: $useIssuedToken)
                TextField("Server URL", text: $urlField)
                    .keyboardType(.URL)
                    .autocorrectionDisabled()
                    .textInputAutocapitalization(.never)
                    .accessibilityLabel("Server URL")
                Group {
                    if showToken {
                        TextField("Pairing code or token", text: $tokenField)
                    } else {
                        SecureField("Pairing code or token", text: $tokenField)
                    }
                }
                .autocorrectionDisabled()
                .textInputAutocapitalization(.never)
                .accessibilityLabel("Pairing code or token")
                Button(showToken ? "Hide Token" : "Show Token") {
                    showToken.toggle()
                }
                .font(.callout)
                Button("Save Pairing") {
                    guard let payload = PairingPayload.parse(tokenField) else {
                        fail("Enter a pairing code from the web dashboard.")
                        return
                    }
                    save(url: payload.url ?? urlField, token: payload.token, redeem: payload.isCode || (payload.url == nil && !useIssuedToken))
                }
                .disabled(tokenField.isEmpty || pairing)
            }
            if let error {
                Section {
                    Text(error)
                        .foregroundStyle(.red)
                        .font(.caption)
                }
            }
        }
        .navigationTitle("Pair Server")
        .navigationBarTitleDisplayMode(.inline)
        .sensoryFeedback(.success, trigger: successTick)
        .sheet(isPresented: $scanning) {
            NavigationStack {
                QRScannerView { code in
                    scanning = false
                    guard let payload = PairingPayload.parse(code) else {
                        error = "That QR code is not a Sidey pairing code."
                        announce(error ?? "Invalid code.")
                        return
                    }
                    save(url: payload.url ?? urlField, token: payload.token, redeem: payload.isCode)
                }
                .navigationTitle("Scan QR Code")
                .navigationBarTitleDisplayMode(.inline)
                .toolbar {
                    ToolbarItem(placement: .cancellationAction) {
                        Button("Cancel") { scanning = false }
                    }
                }
                .accessibilityLabel("QR code scanner")
                .accessibilityHint("Point the camera at the pairing code, or cancel and enter details manually.")
            }
        }
        .onAppear {
            if urlField.isEmpty {
                urlField = session.serverURLString
            }
        }
        .task {
            // Browse while visible (LAN Bonjour) plus a re-probe of
            // remembered hosts (tailnet path — no mDNS there).
            discovery.startBrowsing()
            await discovery.reprobe(
                hosts: session.allKnownHosts,
                savedURL: session.baseURL,
                session: .shared
            )
        }
        .onDisappear {
            discovery.stopBrowsing()
        }
    }

    private func badgeKind(for server: FoundServer) -> String {
        if server.serverID == nil { return "Unverified" }
        return session.isKnownServer(id: server.serverID) ? "Known" : "New"
    }

    @ViewBuilder
    private func badge(for server: FoundServer) -> some View {
        let kind = badgeKind(for: server)
        Text(kind)
            .font(.caption)
            .foregroundStyle(kind == "New" ? .orange : .secondary)
            .accessibilityHidden(true)
    }

    private func badgeHint(for server: FoundServer) -> String {
        switch badgeKind(for: server) {
        case "Known": return "Previously paired server. Fills the server address."
        case "Unverified": return "Older server without identity. Manual pairing may be needed."
        default: return "New server. Get a pairing code from its dashboard."
        }
    }

    /// Shows an error in the form and announces it (single choke point so
    /// `@State error` is never ambiguous inside catch scopes).
    private func fail(_ message: String) {
        error = message
        announce(message)
    }

    private func save(url: String, token: String, redeem: Bool) {
        guard !pairing else { return }
        error = nil
        guard let endpoint = SessionStore.secureServerURL(url), !token.isEmpty else {
            fail("Enter the HTTPS server URL and a pairing code from its dashboard.")
            return
        }
        pairing = true
        Task {
            defer { pairing = false }
            do {
                let credential = redeem
                    ? try await APIClient.enroll(baseURL: endpoint, code: token)
                    : token
                _ = try await APIClient(baseURL: endpoint, token: credential).devices()
                session.save(urlString: endpoint.absoluteString, token: credential)
                await session.checkConnection()
                successTick += 1
                dismiss()
            } catch {
                fail(error.localizedDescription)
            }
        }
    }

}

struct QRScannerView: UIViewControllerRepresentable {
    var onCode: (String) -> Void

    func makeCoordinator() -> Coordinator {
        Coordinator(onCode: onCode)
    }

    func makeUIViewController(context: Context) -> DataScannerViewController {
        let vc = DataScannerViewController(
            recognizedDataTypes: [.barcode(symbologies: [.qr])],
            qualityLevel: .balanced,
            recognizesMultipleItems: false,
            isHighFrameRateTrackingEnabled: false,
            isPinchToZoomEnabled: true,
            isGuidanceEnabled: true,
            isHighlightingEnabled: true
        )
        vc.delegate = context.coordinator
        try? vc.startScanning()
        return vc
    }

    func updateUIViewController(_ uiViewController: DataScannerViewController, context: Context) {}

    final class Coordinator: NSObject, DataScannerViewControllerDelegate {
        let onCode: (String) -> Void
        private let lock = NSLock()
        private var done = false

        init(onCode: @escaping (String) -> Void) {
            self.onCode = onCode
        }

        func dataScanner(_ scanner: DataScannerViewController, didAdd addedItems: [RecognizedItem], allItems: [RecognizedItem]) {
            lock.lock()
            guard !done else { lock.unlock(); return }
            done = true
            lock.unlock()
            for item in addedItems {
                if case .barcode(let code) = item, let payload = code.payloadStringValue {
                    // Delegate fires off the main actor; hop back for UI state.
                    DispatchQueue.main.async { self.onCode(payload) }
                    return
                }
            }
        }
    }
}
