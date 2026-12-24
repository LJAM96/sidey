# NOTICE

Third party material used by Sidey. Full licence register: see LICENSING.md and UPSTREAM.md at the repository root. Pinned upstream commits: see third_party/versions.lock.

The repository includes the following upstream source:

- [isideload](https://github.com/nab138/isideload), MIT. See [the vendored license](isideload/LICENSE). Sidey vendors 0.6.4 (commit aa13fece, 14 December 2026) with local changes: headless 2FA prompts, tvOS device types and requests, signed-app metadata, LiveContainer source seeding, and per-provider sign-in state.
- [atvloadly](https://github.com/bitxeno/atvloadly), AGPL-3.0. See [the vendored license](atvloadly/LICENSE).
- [webmuxd](https://github.com/hack-different/webmuxd), MIT, [commit 02f25f7](https://github.com/hack-different/webmuxd/tree/02f25f70370385f261438f2e0cde903f4c22ad7f). The vendored WebUSB bundle and [license](../web/vendor/webmuxd.LICENSE) ship with the dashboard.
- The packaged Sidey device service installs [pymobiledevice3](https://github.com/doronz88/pymobiledevice3) from PyPI. See the upstream GPL-3.0 license and the [locked dependencies](../packaging/systemd/requirements.lock).

GatePass is a reference for prompt, refresh and tvOS behavior. The release package uses Sidey's own worker and device-service code and the vendored dependencies above.
