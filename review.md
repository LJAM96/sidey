# Sidey — codebase and product review

The concept is genuinely good. The implementation is substantially more mature than a typical side project, but I wouldn't call it production-ready yet.

I'd continue developing it. I wouldn't rewrite it. The biggest opportunity is making the functionality you've already built exceptionally reliable and easy to use.

The product I think Sidey should become is a self-hosted app library that keeps your sideloaded apps installed, updated and working without you having to think about it.

That's a compelling proposition.

## 1. Overall assessment

These are my engineering judgements based on the current working tree, including your uncommitted changes.

| Area | Rating | Assessment |
|---|---:|---|
| Product concept | 9/10 | Solves a recurring, frustrating problem |
| Architecture | 8/10 | Sensible separation of responsibilities |
| Go backend | 8/10 | Strong foundations and thoughtful persistence |
| Signing and refresh design | 7/10 | Good model, some important correctness gaps |
| Device communication | 6/10 | Ambitious, with considerable operational complexity |
| Web dashboard | 5/10 | Feature-rich but increasingly difficult to maintain |
| Testing | 6/10 | Good backend integration coverage, significant gaps elsewhere |
| Documentation | 7/10 | Unusually thorough, although parts have drifted |
| Production readiness | 5/10 | Suitable for controlled private testing |
| Overall | 7/10 | A serious project worth finishing |

## 2. Does it actually work?

I ran checks against the current codebase, including creating an isolated PostgreSQL instance to exercise the integration tests.

| Check | Result |
|---|---|
| Go build through test compilation | ✅ Passed |
| Go tests with PostgreSQL | ✅ Passed |
| Go vet | ✅ Passed |
| Python script compilation | ✅ Passed |
| Git diff whitespace checks | ✅ Passed |
| Rust workspace tests | Unverified |
| iOS companion build and tests | Unverified |
| Clean Linux deployment | Unverified |
| Live Apple authentication | Unverified |
| Physical device installation | Unverified |
| Unattended renewal across an expiry cycle | Unverified |

There is an important distinction here. The backend demonstrably works under its automated tests. I haven't established that the complete Apple authentication, provisioning, signing, installation and renewal workflow currently works against real devices.

The repository also contains historical testing evidence and a production readiness assessment, although some of its findings predate your latest implementation.

My verdict is that Sidey is a working implementation with an incompletely proven production workflow.

## 3. What's genuinely good about the code

### The architecture is sensible

Your underlying architecture is one of the strongest aspects of the project.

              Web dashboard / iOS companion
                           │
                    Go control plane
                           │
           ┌───────────────┼────────────────┐
           │               │                │
       PostgreSQL      Scheduler       IPA storage
           │               │                │
           └───────────────┼────────────────┘
                           │
                  Persistent job queue
                           │
               ┌───────────┴───────────┐
               │                       │
         Signing worker          Device service
               │                       │
         Apple services          iPhone / iPad / TV

You've avoided unnecessarily distributing the control plane across numerous services. PostgreSQL coordinates persistent work, and responsibilities are separated where it makes practical sense.

I'd retain this architecture.

### The refresh model is thoughtfully designed

This is particularly impressive.

You've modelled relationships between:

- Original IPA
- Signed derivative
- Apple account
- Target device
- Deployment
- Installation record
- Signing and installation jobs
- Provisioning expiry
- Rollback artifact

That gives you a much stronger foundation than periodically running a signing script against a directory of IPAs.

There are also good engineering decisions around deterministic jobs, retry handling, leases, transactional updates and retaining the previous application version.

Relevant code includes:

- Job lifecycle
- Installation records
- Refresh orchestration
- Scheduler
- Update handling

### You've considered real operational problems

Several features demonstrate that you've thought about how this behaves outside an ideal development environment:

- Stale wireless tunnels
- Device connectivity
- Failed signing attempts
- Two-factor authentication
- Automatic renewal before expiry
- Optional application updates
- Recovery using previous artifacts
- Persistent pairing records
- Backup and deployment packaging
- ARM64 and AMD64 deployment targets

These are the right problems to be solving.

## 4. The most important problems I found

### P0 — Sidey can report a successful installation when the app is missing

This is the clearest concrete correctness bug I found.

In tvos-install.py:60–64, the installer checks whether the application is present after installation.

If it isn't present, it prints MISSING and returns normally.

The device service then accepts the successful process exit and reports verified: true.

See sidey-device.py:775 and sidey-device.py:983.

That means the dashboard can show a successful installation despite the application being absent.

Fix: Require a structured verification result containing the observed bundle identifier, version, build and provisioning expiry. Missing or mismatched information must prevent the job from being marked verified.

This should apply consistently across every supported platform.

### P0 — Refresh can record an assumed expiry as verified

In jobs.go:698–725, a completed refresh without a reported provisioning expiry falls back to an assumed seven-day validity period.

It can subsequently update the installation record's verification timestamp.

The fallback is intentional and covered by an existing test, but I think the behaviour is wrong for a production product.

An estimated expiry could cause Sidey to schedule the next renewal too late while displaying a healthy application.

I'd introduce explicit states:

| State | Meaning |
|---|---|
| Verified | Installation and profile expiry confirmed |
| Installed, unverified | Installation returned successfully but confirmation is incomplete |
| Unknown | Current device state cannot be established |
| Attention required | User intervention is necessary |
| Expired | Confirmed provisioning expiry has passed |

The scheduler should never silently convert an estimate into verified state.

### P0 — Scheduled Apple TV refresh appears incorrectly routed

The scheduler creates refresh jobs containing device identifiers and artifact information, but its normal and emergency job parameters omit the platform.

The device service defaults a missing platform to ios.

That creates an apparent path where an Apple TV renewal is dispatched through the iOS refresh orchestration. The newly added Apple TV network target information also needs to survive scheduled dispatch.

I'd cover this with an integration test starting from a due tvOS deployment and ending with the actual device-service command selection.

Until that's proven, I'd label Apple TV support experimental.

### P1 — The dashboard has outgrown its implementation

web/index.html is currently 3,149 lines containing markup, styling, API interaction, state management, polling and rendering.

There are also overlapping representations of device state.

For example, renderMyPhone selects the first iOS device and the first matching refresh record, whereas renderDeviceApps groups multiple applications and devices.

That can give the user a misleading summary when several apps are installed.

I'd replace these overlapping representations with one consistent model of device and application health.

### P1 — The most important background processes lack sufficient direct tests

The Go test output shows no package-local tests for:

- Scheduler
- Jobs
- Retention
- Storage
- Authentication
- Audit

Some behaviour is exercised by the API integration suite, which is good. The remaining gap is particularly significant for scheduling and job recovery.

The Python CI job also primarily proves that scripts compile. It doesn't establish that the device orchestration works.

I'd prioritise tests for:

- Offline devices returning shortly before expiry.
- A restart halfway through signing.
- A restart halfway through installation.
- Simultaneous refresh requests.
- Failed verification following a successful install command.
- Expired job leases.
- Signing failure during an automatic update.
- Refreshing several applications on one device.
- Apple TV dispatch.
- Preservation of application data.

### P1 — Recovery needs to be demonstrated

The repository still contains a pending restart and locked-device scenario.

For Sidey, recovery is part of the core product.

A user will reasonably expect their applications to survive a server restart, connection failure or temporary Apple service problem without losing data.

I'd require a clean-host restoration exercise before declaring the first stable release.

### P2 — Documentation and implementation have drifted apart

The architecture document describes Rust device providers and a Go tvOS helper, while much of the current device orchestration is implemented in Python and shell.

The supported platforms document still describes early-phase targets.

There is also no top-level README.

You have plenty of documentation. What you need now is a clear distinction between the current implementation, proven functionality and future plans.

———

# 5. Is the concept commercially or practically worthwhile?

Yes, particularly as a self-hosted product for technically inclined Apple users.

The strongest part of the proposition is persistent, unattended application management.

The experience should eventually be:

1. Install Sidey on an always-on host.
2. Pair your devices.
3. Connect your signing account.
4. Choose your applications.
5. Forget about signing until Sidey genuinely needs your attention.

That last step is the product.

### The features I'd build the identity around

| Feature | Product value |
|---|---|
| Automatic renewal | Removes recurring maintenance |
| Self-hosting | Gives users control over their installation infrastructure |
| Wireless deployment | Makes everyday management convenient |
| Application library | Keeps original IPAs organised |
| Automatic updates | Reduces manual release checking |
| Rollback | Makes application updates less stressful |
| Multiple devices | Creates a single management interface |
| Apple TV | Potentially valuable differentiation |
| Native companion | Makes recovery and monitoring convenient |

The biggest strategic risk is dependence on Apple authentication and device communication behaviour that you don't control.

Design for those integrations to occasionally fail. Make failures diagnosable, recoverable and visible before an application expires.

I would keep Sidey focused on private self-hosting initially. A centrally hosted service handling other people's signing credentials and device relationships would introduce substantially different operational obligations.

## 6. What a polished Sidey should look like

I'd simplify the product considerably from the user's perspective.

### Dashboard

The home screen should immediately answer three questions.

- Are my apps working?
- Will they continue working?
- Do I need to do anything?

Something along these lines, using illustrative data:

 SIDEY                                            Settings

 All your apps are healthy
 3 applications across 2 devices

 ┌─────────────────────────────────────────────────────┐
 │ Luke's iPhone                            Connected  │
 │                                                     │
 │  LiveContainer       5 days left     Auto-renew on  │
 │  Example App         6 days left     Auto-renew on  │
 │                                                     │
 │  Next automatic refresh    Tomorrow at 03:00        │
 └─────────────────────────────────────────────────────┘

 ┌─────────────────────────────────────────────────────┐
 │ Living Room Apple TV                     Connected  │
 │                                                     │
 │  Example TV App      4 days left     Auto-renew on  │
 └─────────────────────────────────────────────────────┘

 Recent activity

 ✓  LiveContainer renewed                 12 minutes ago
 ✓  Backup completed                        3 hours ago
 ✓  Application update installed             Yesterday

Everything technical should be accessible through progressive disclosure.

### Navigation

I'd reduce it to five primary destinations.

| Destination | Purpose |
|---|---|
| Overview | Health, upcoming renewals and attention required |
| Library | Installed applications, available applications and versions |
| Devices | Pairing, connectivity and device management |
| Activity | Human-readable history and troubleshooting |
| Settings | Accounts, notifications, backups and advanced configuration |

Jobs, agents, signing certificates and raw logs belong in advanced views.

### Onboarding

This could make an enormous difference to adoption.

Build a guided setup flow:

 Welcome to Sidey
        ↓
 Check server configuration
        ↓
 Connect Apple account
        ↓
 Pair your first device
        ↓
 Verify wireless connectivity
        ↓
 Install your first application
        ↓
 Confirm automatic renewal
        ↓
 You're all set

Every step should include a real confirmation check, clear recovery instructions and the ability to resume.

### Notifications

This is where the native companion could become particularly useful.

Examples:

- Three apps renewed successfully.
- Your iPhone hasn't connected for two days. Renewal is due tomorrow.
- Apple requires you to sign in again.
- An update failed. Your existing version is still installed.
- Your backup hasn't completed in seven days.

Users shouldn't have to open the dashboard to discover an impending expiry.

———

# 7. What I'd change technically

## Keep Go and PostgreSQL

I wouldn't replace either.

The control plane already has a sensible foundation. Focus on improving domain boundaries, testability and consistency.

## Modernise the frontend

I'd consider using Svelte 5, TypeScript and Vite, compiled into static assets embedded in the Go binary.

That would retain straightforward deployment while making the frontend considerably easier to maintain.

Suggested structure:

web/
  src/
    components/
    features/
      overview/
      library/
      devices/
      activity/
      onboarding/
      settings/
    api/
    stores/
    types/
    styles/

I wouldn't introduce a separate frontend server or require Node.js in production.

## Consolidate device orchestration

The project currently spans Go, Rust, Python, shell, Swift and JavaScript.

There are legitimate reasons for several of those languages, but the boundaries need to become clearer.

| Technology | Recommended responsibility |
|---|---|
| Go | Control plane, scheduling, durable workflow management |
| Rust | Existing native signing and device integration components |
| Python | Device integration where required by upstream libraries |
| Shell | Installation and packaging |
| Swift | Native companion |
| TypeScript | Dashboard |

I'd gradually remove business decisions from shell wrappers and standardise communication between workers.

## Establish a single installation contract

Every provider should return the equivalent of:

{
  "status": "verified",
  "device_id": "...",
  "bundle_identifier": "com.example.app",
  "version": "1.4.2",
  "build": "142",
  "profile_expiry_at": "...",
  "signed_artifact_id": "...",
  "verified_at": "..."
}

The control plane should validate that result before advancing renewal dates.

This would eliminate several of the current inconsistencies.

## Add operational visibility

I'd add an internal health dashboard covering:

- Last successful renewal
- Applications approaching expiry
- Device connectivity
- Signing worker availability
- Queue age
- Failed background jobs
- Backup freshness
- Storage utilisation
- Authentication status

Expose metrics for users who already run monitoring infrastructure, while keeping the built-in experience sufficient on its own.

———

# 8. My recommended production roadmap

I'd pause major feature development temporarily.

| Phase | Focus | Estimated effort |
|---|---|---:|
| 1 | Correctness and verification | 1–2 weeks |
| 2 | Device reliability and recovery | 2–3 weeks |
| 3 | Automated testing and release infrastructure | 1–2 weeks |
| 4 | Dashboard redesign and onboarding | 2–4 weeks |
| 5 | Native companion polish and notifications | 1–2 weeks |
| 6 | Private beta and endurance testing | 3–4 weeks |

These are rough estimates for one focused developer, with opportunities for overlap. Apple integration issues could extend them.

### Phase 1 — Make the system trustworthy

- [ ] Fix false-positive Apple TV verification.
- [ ] Remove assumed expiry from verified renewal results.
- [ ] Correct platform routing for scheduled refresh.
- [ ] Standardise worker completion results.
- [ ] Confirm application data survives renewal.
- [ ] Add regression tests for every corrected failure.

### Phase 2 — Make it recover automatically

- [ ] Test locked and sleeping devices.
- [ ] Test server and device restarts.
- [ ] Test interrupted signing and installation.
- [ ] Test extended periods offline.
- [ ] Improve recovery messages.
- [ ] Perform a complete backup and restore exercise.
- [ ] Independently review credential handling and deployment security.

### Phase 3 — Make releases repeatable

- [ ] Exercise the scheduler against PostgreSQL in CI.
- [ ] Add Python behavioural tests.
- [ ] Add dashboard end-to-end testing.
- [ ] Add iOS companion build and test coverage to CI.
- [ ] Produce versioned deployment artifacts.
- [ ] Test upgrades from previous database versions.
- [ ] Publish an accurate compatibility matrix.

### Phase 4 — Make it delightful

- [ ] Rebuild the dashboard around application health.
- [ ] Implement guided onboarding.
- [ ] Simplify account and device management.
- [ ] Add consistent loading, empty and error states.
- [ ] Improve mobile layouts and accessibility.
- [ ] Replace technical job output with understandable activity.
- [ ] Write a polished README and installation guide.

## 9. My release criteria for Sidey 1.0

I wouldn't declare 1.0 based on feature completeness alone.

I'd require the following evidence.

| Requirement | Acceptance criteria |
|---|---|
| Automatic renewal | Three consecutive real renewal cycles without intervention under normal conditions |
| Installation verification | Zero false confirmations in failure testing |
| Data preservation | Existing app data survives every tested renewal |
| Connectivity recovery | Automatic recovery after temporary disconnection |
| Restart recovery | Interrupted jobs recover without duplicate installations |
| Backup restoration | A clean host resumes management successfully |
| Upgrade safety | Previous release upgrades without losing state |
| Error handling | Every actionable failure gives the user a recovery path |
| Installation | A new user can follow the documented setup without developer assistance |
| Platform support | Each advertised platform has current physical-device evidence |

Anything that doesn't meet these requirements can remain explicitly experimental.

———

# 10. Where I think Sidey could ultimately go

Once the core is reliable, there are some genuinely interesting opportunities.

### Near term

- Scheduled update windows.
- One-click rollback.
- Application version pinning.
- Per-device application libraries.
- Proactive expiry notifications.
- Guided device repair and re-pairing.
- A simple server diagnostics tool.
- Automated deployment backups.

### Longer term

- NAS-friendly installation packages.
- Remote device nodes.
- Multiple household devices.
- A polished Apple TV management experience.
- Curated application sources.
- Application compatibility history.
- Native macOS management.
- iOS widgets showing application health.
- A documented API for home automation integrations.

I'd resist expanding into all of these simultaneously.

## My honest conclusion

You have already built a considerable amount of the difficult infrastructure. The persistent job system, signing orchestration, installation tracking and renewal relationships give Sidey a credible foundation.

The project is at the point where another ten features would add less value than making the existing five most important workflows completely dependable.

If this were my project, my next milestone would be Sidey 0.9 — Reliability Beta. I'd spend the next development cycle proving installation, automatic renewal, update, rollback and recovery on real devices.

Then I'd give the dashboard and companion app a proper product design pass.

The ambition should be that someone installs Sidey, sets it up once, and six months later realises they haven't had to think about application signing since.

That's a product worth building.

———

I reviewed the current working tree and ran the checks described above. I made no source-code changes. This was a targeted engineering and product review, not an exhaustive audit of every file or a live production certification.
