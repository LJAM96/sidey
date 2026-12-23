import Foundation
import UserNotifications

/// Local health reminders. No push infrastructure, no background modes:
/// requests scheduled while the app runs still fire later. Covers not
/// just approaching expiry but the states the server reports
/// distinctly — expired, installed-but-unverified, and attention —
/// so the user learns about them from the phone, not only in-app.
enum ExpiryReminders {
    static let enabledKey = "notifyExpiring"

    /// Defaults to on (matching the Settings toggle's @AppStorage
    /// default): an unset preference means enabled, only an explicit
    /// opt-out stored by setEnabled(false) disables reminders.
    static var isEnabled: Bool {
        guard UserDefaults.standard.object(forKey: enabledKey) != nil else { return true }
        return UserDefaults.standard.bool(forKey: enabledKey)
    }

    static func setEnabled(_ enabled: Bool) async {
        UserDefaults.standard.set(enabled, forKey: enabledKey)
        if enabled {
            _ = try? await UNUserNotificationCenter.current()
                .requestAuthorization(options: [.alert, .badge, .sound])
        } else {
            UNUserNotificationCenter.current().removeAllPendingNotificationRequests()
        }
    }

    /// One pending local notification, fully derived from an entry by
    /// the pure `reminderItems(for:)` mapping (unit-testable).
    struct ReminderItem: Sendable, Equatable {
        let id: String
        let title: String
        let body: String
        let delaySeconds: Double
    }

    /// Pure mapping: attention/expired first (fire almost immediately),
    /// then unverified, then expiry countdowns. Capped at 10.
    static func reminderItems(for entries: [RefreshEntry]) -> [ReminderItem] {
        let actionable = entries.filter { $0.health != .healthy && $0.health != .unknown }
        let sorted = actionable.sorted { $0.health.severity > $1.health.severity }
        return sorted.prefix(10).map { entry in
            let title = entry.appName.isEmpty ? entry.bundleID : entry.appName
            let days = entry.daysToExpiry ?? 0
            switch entry.health {
            case .attention, .expired:
                let what = entry.health == .expired ? "has expired" : "needs attention"
                let detail = entry.lastError.isEmpty ? "" : " \(entry.lastError)"
                return ReminderItem(
                    id: "sidey-health-\(entry.id)", title: "Sidey: \(title) \(what)",
                    body: "\(title) \(what).\(detail) Open Sidey to act.", delaySeconds: 60)
            case .unverified:
                return ReminderItem(
                    id: "sidey-health-\(entry.id)", title: "Sidey: \(title) unverified",
                    body: "\(title) is installed but Sidey could not confirm its signing expiry. It will retry automatically; open Sidey for details.",
                    delaySeconds: 60)
            case .expiringSoon, .healthy, .unknown:
                let timing = days < 0 ? "has expired"
                    : days == 0 ? "expires today"
                    : "expires in \(days) days"
                return ReminderItem(
                    id: "sidey-expiry-\(entry.id)", title: "Sidey: profile expiring",
                    body: "\(title) \(timing). Open Sidey to refresh.",
                    delaySeconds: max(60.0, Double(max(days, 0)) * 86_400))
            }
        }
    }

    /// Replace pending reminders with `reminderItems(for:)`.
    static func sync(items: [ReminderItem]) async {
        let center = UNUserNotificationCenter.current()
        guard isEnabled else {
            center.removeAllPendingNotificationRequests()
            return
        }
        let settings = await center.notificationSettings()
        guard settings.authorizationStatus == .authorized
                || settings.authorizationStatus == .provisional else { return }
        center.removeAllPendingNotificationRequests()
        for item in items {
            let content = UNMutableNotificationContent()
            content.title = item.title
            content.body = item.body
            let request = UNNotificationRequest(
                identifier: item.id,
                content: content,
                trigger: UNTimeIntervalNotificationTrigger(timeInterval: item.delaySeconds, repeats: false)
            )
            try? await center.add(request)
        }
    }
}
