import SwiftUI

@MainActor
@Observable
final class HomeModel {
    enum State {
        case loading
        case loaded
        case failed(String)
    }

    var state: State = .loading
    var serverOnline = false
    var devices: [DeviceItem] = []
    var activeJobs: [JobItem] = []
    var pendingUpdates: [UpdateEntry] = []
    var authFailures: [JobItem] = []
    /// Set after a successful load; rows read these, never recompute in body.
    var expiring: [RefreshEntry] = []
    var attention: [RefreshEntry] = []
    var unverified: [RefreshEntry] = []
    var health: HealthSummary = HealthSummary.summarize([])
    private var loadGen = 0

    /// Pure classification shared by load() and tests: no networking.
    /// `attention` includes expired apps (action required, not just
    /// "expiring"); `unverified` is installed-but-unconfirmed.
    static func classify(_ entries: [RefreshEntry]) -> (expiring: [RefreshEntry], attention: [RefreshEntry], unverified: [RefreshEntry]) {
        let expiring = entries
            .filter { ($0.daysToExpiry ?? .max) <= 7 }
            .sorted { ($0.daysToExpiry ?? .max) < ($1.daysToExpiry ?? .max) }
        let attention = entries.filter { $0.health == .attention || $0.health == .expired }
        let unverified = entries.filter { $0.health == .unverified }
        return (expiring, attention, unverified)
    }

    var signingPrompt: APIClient.SigningPrompt?

    func checkSigningPrompt(session: SessionStore) async {
        signingPrompt = try? await session.client().signingPrompt()
    }

    func load(session: SessionStore) async {
        loadGen += 1
        let gen = loadGen
        // Stale-while-revalidate: keep the last good lists on screen and
        // let .refreshable show its own spinner.
        if case .loaded = state {
            // keep stale lists visible
        } else {
            state = .loading
        }
        do {
            let client = try session.client()
            async let online = client.health()
            async let devices = client.devices()
            async let entries = client.refreshCalendar()
            async let jobs = client.jobs()
            async let updates = client.updates()
            let (o, d, e, j, u) = try await (online, devices, entries, jobs, updates)
            guard gen == loadGen else { return }
            serverOnline = o
            self.devices = d
            self.activeJobs = j.filter(\.isActive)
            self.authFailures = j.filter(\.isRecentlyFailedAuth)
            self.pendingUpdates = u
            let classified = Self.classify(e)
            self.expiring = classified.expiring
            self.attention = classified.attention
            self.unverified = classified.unverified
            self.health = HealthSummary.summarize(e)
            state = .loaded
            await ExpiryReminders.sync(items: ExpiryReminders.reminderItems(for: e))
        } catch {
            guard gen == loadGen else { return }
            // Preserve stale lists on failure when we have them.
            if case .loaded = state {
                return
            }
            state = .failed((error as? LocalizedError)?.errorDescription ?? error.localizedDescription)
        }
    }
}

struct HomeView: View {
    @Environment(SessionStore.self) private var session
    @State private var model = HomeModel()
    @State private var showing2FA = false
    @State private var twoFACode = ""
    @State private var twoFAMessage: String?
    @State private var successTick = 0
    @State private var submitting = false

    var body: some View {
        NavigationStack {
            content
                .navigationTitle("Sidey")
                .toolbar {
                    ToolbarItem(placement: .primaryAction) {
                        Button {
                            Task { await model.load(session: session) }
                        } label: {
                            Label("Refresh", systemImage: "arrow.clockwise")
                        }
                    }
                }
                .refreshable {
                    await model.load(session: session)
                }
                .task {
                    await model.load(session: session)
                }
                .task {
                    while !Task.isCancelled {
                        await model.checkSigningPrompt(session: session)
                        do { try await Task.sleep(for: .seconds(4)) } catch { break }
                    }
                }
                .sheet(isPresented: $showing2FA) {
                    NavigationStack {
                        Form {
                            if let prompt = model.signingPrompt {
                                Section(prompt.method == "sms" ? "Text message" : "Apple verification") {
                                    if prompt.method != "choose_method" {
                                        TextField("Six-digit code", text: $twoFACode)
                                            .keyboardType(.numberPad)
                                            .textContentType(.oneTimeCode)
                                            .autocorrectionDisabled()
                                        Button("Submit code") { respond(prompt, answer: twoFACode) }
                                            .disabled(twoFACode.count != 6)
                                        Button("Resend code") { respond(prompt, answer: "r") }
                                    }
                                    Button("Use trusted device") { respond(prompt, answer: "d") }
                                    ForEach(prompt.numbers ?? []) { phone in
                                        Button("Text number ending in \(phone.lastTwoDigits)") {
                                            respond(prompt, answer: "p\(phone.id)")
                                        }
                                    }
                                    Button("Cancel Apple sign-in", role: .destructive) {
                                        respond(prompt, answer: "cancel")
                                    }
                                }
                                .disabled(submitting)
                            } else {
                                Text("Waiting for the signing worker.")
                            }
                            if let twoFAMessage {
                                Section { Text(twoFAMessage).foregroundStyle(.secondary) }
                            }
                        }
                        .navigationTitle("Apple Verification")
                        .navigationBarTitleDisplayMode(.inline)
                        .sensoryFeedback(.success, trigger: successTick)
                        .toolbar {
                            ToolbarItem(placement: .cancellationAction) {
                                Button("Done") { showing2FA = false }
                            }
                        }
                    }
                }
        }
    }

    private var healthDotKind: StatusDot.Kind {
        switch model.health.worst {
        case .healthy: .ok
        case .expiringSoon, .unknown: .idle
        case .unverified: .warn
        case .expired, .attention: .bad
        }
    }

    private func respond(_ prompt: APIClient.SigningPrompt, answer: String) {
        submitting = true
        Task {
            defer { submitting = false }
            do {
                try await session.client().submit2FA(prompt: prompt, answer: answer)
                twoFACode = ""
                twoFAMessage = "Response sent."
                successTick += 1
            } catch {
                twoFAMessage = error.localizedDescription
            }
            await model.checkSigningPrompt(session: session)
        }
    }

    @ViewBuilder
    private var content: some View {
        switch model.state {
        case .loading:
            ProgressView("Contacting server…")
                .frame(maxWidth: .infinity, maxHeight: .infinity)
        case .failed(let message):
            InlineError(message: message) {
                Task { await model.load(session: session) }
            }
        case .loaded:
            List {
                if model.signingPrompt != nil {
                    Section {
                        Button {
                            showing2FA = true
                        } label: {
                            Label("Respond to Apple verification", systemImage: "person.badge.key.fill")
                        }
                        .tint(.orange)
                    }
                }
                Section("Server") {
                    HStack {
                        LabeledContent("Status", value: model.serverOnline ? "Online" : "Unreachable")
                        StatusDot(kind: model.serverOnline ? .ok : .bad)
                    }
                    HStack {
                        LabeledContent("App health", value: model.health.headline)
                        StatusDot(kind: healthDotKind)
                    }
                    .accessibilityElement(children: .combine)
                    .accessibilityLabel("App health: \(model.health.headline)")
                    LabeledContent("Devices", value: "\(model.devices.count)")
                    LabeledContent("Updates available", value: "\(model.pendingUpdates.count)")
                }

                if !model.attention.isEmpty {
                    Section("Needs attention") {
                        ForEach(model.attention) { e in
                            let title = e.appName.isEmpty ? e.bundleID : e.appName
                            let detail = !e.lastError.isEmpty ? e.lastError
                                : e.health == .expired ? "Provisioning profile expired — refresh now."
                                : e.lastResult
                            HStack(alignment: .top) {
                                VStack(alignment: .leading, spacing: 4) {
                                    Text(title)
                                        .font(.headline)
                                    Text(detail)
                                        .font(.caption)
                                        .foregroundStyle(.secondary)
                                        .lineLimit(3)
                                }
                                Spacer()
                                StatusDot(kind: .bad)
                            }
                            .accessibilityElement(children: .combine)
                            .accessibilityLabel("\(title), needs attention, \(detail)")
                        }
                    }
                }

                if !model.unverified.isEmpty {
                    Section("Installed, unverified") {
                        ForEach(model.unverified) { e in
                            let title = e.appName.isEmpty ? e.bundleID : e.appName
                            let detail = e.lastError.isEmpty
                                ? "Installed, but bundle/expiry confirmation incomplete. Sidey will retry."
                                : e.lastError
                            HStack(alignment: .top) {
                                VStack(alignment: .leading, spacing: 4) {
                                    Text(title)
                                        .font(.headline)
                                    Text(detail)
                                        .font(.caption)
                                        .foregroundStyle(.secondary)
                                        .lineLimit(3)
                                }
                                Spacer()
                                StatusDot(kind: .warn)
                            }
                            .accessibilityElement(children: .combine)
                            .accessibilityLabel("\(title), installed but unverified")
                        }
                    }
                }

                Section("Expiring soon") {
                    if model.expiring.isEmpty {
                        Text("Nothing expiring within 7 days.")
                            .foregroundStyle(.secondary)
                    } else {
                        ForEach(model.expiring) { e in
                            let title = e.appName.isEmpty ? e.bundleID : e.appName
                            HStack {
                                VStack(alignment: .leading) {
                                    Text(title)
                                        .font(.headline)
                                    Text(e.deviceName)
                                        .font(.caption)
                                        .foregroundStyle(.secondary)
                                }
                                Spacer()
                                ExpiryBadge(days: e.daysToExpiry)
                            }
                            .accessibilityElement(children: .combine)
                            .accessibilityLabel("\(title) on \(e.deviceName)")
                        }
                    }
                }

                if !model.activeJobs.isEmpty {
                    Section("Active jobs") {
                        ForEach(model.activeJobs) { job in
                            VStack(alignment: .leading, spacing: 4) {
                                Text("\(job.jobType) · \(job.state)")
                                    .font(.headline)
                                if job.progress > 0 {
                                    ProgressView(value: Double(job.progress), total: 100)
                                        .accessibilityLabel("\(job.jobType) progress")
                                        .accessibilityValue("\(job.progress) percent")
                                }
                            }
                        }
                    }
                }

                Section("Devices") {
                    if model.devices.isEmpty {
                        Text("No devices registered.")
                            .foregroundStyle(.secondary)
                    } else {
                        ForEach(model.devices) { d in
                            let title = d.name.isEmpty ? d.udid : d.name
                            HStack {
                                VStack(alignment: .leading) {
                                    Text(title)
                                        .font(.headline)
                                    Text("\(d.platform) · \(d.osVersion)")
                                        .font(.caption)
                                        .foregroundStyle(.secondary)
                                }
                                Spacer()
                                StatusDot(kind: d.isPaired ? .ok : .idle)
                            }
                            .accessibilityElement(children: .combine)
                            .accessibilityLabel("\(title), \(d.isPaired ? "paired" : "not paired")")
                        }
                    }
                }
            }
        }
    }
}
