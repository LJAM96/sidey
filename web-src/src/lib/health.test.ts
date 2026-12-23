import { describe, expect, it } from "vitest";
import {
  deploymentHealth,
  onboardingSteps,
  summarizeHealth,
  worstOf,
} from "./health";
import type { RefreshEntry } from "./types";

const NOW = new Date("2026-12-16T12:00:00Z");

function entry(partial: RefreshEntry): RefreshEntry {
  return {
    deployment_id: "dep-1",
    device_name: "Phone",
    udid: "u1",
    platform: "ios",
    profile_expiry_at: "2026-12-30T12:00:00Z", // 14 days out (healthy)
    verification_state: "verified",
    last_refresh_result: "ok",
    app_name: "Apollo",
    bundle_identifier: "com.example.apollo",
    ...partial,
  };
}

describe("deploymentHealth", () => {
  it("verified future expiry is healthy", () => {
    expect(deploymentHealth(entry({}), NOW).level).toBe("healthy");
  });

  it("unverified states surface distinctly", () => {
    expect(
      deploymentHealth(entry({ verification_state: "installed_unverified" }), NOW).level,
    ).toBe("unverified");
    expect(
      deploymentHealth(entry({ last_refresh_result: "unverified" }), NOW).level,
    ).toBe("unverified");
  });

  it("expired beats unverified, attention beats expired", () => {
    expect(
      deploymentHealth(
        entry({
          profile_expiry_at: "2026-12-15T12:00:00Z",
          verification_state: "installed_unverified",
        }),
        NOW,
      ).level,
    ).toBe("expired");
    expect(
      deploymentHealth(
        entry({
          profile_expiry_at: "2026-12-15T12:00:00Z",
          last_refresh_result: "attention",
        }),
        NOW,
      ).level,
    ).toBe("attention");
  });

  it("missing expiry is unknown", () => {
    expect(
      deploymentHealth(entry({ profile_expiry_at: null, verification_state: "unknown" }), NOW).level,
    ).toBe("unknown");
  });
});

describe("summarizeHealth", () => {
  it("counts and headlines", () => {
    const s = summarizeHealth(
      [
        entry({}),
        entry({ verification_state: "installed_unverified" }),
        entry({ profile_expiry_at: "2026-12-15T12:00:00Z" }),
        entry({ last_refresh_result: "failed" }),
      ],
      NOW,
    );
    expect(s).toMatchObject({ total: 4, healthy: 1, unverified: 1, expired: 1, attention: 1 });
    expect(s.headline).toContain("need attention");
    expect(worstOf(s)).toBe("attention");
  });

  it("empty is no-apps headline", () => {
    expect(summarizeHealth([], NOW).headline).toBe("No apps installed yet");
  });
});

describe("onboardingSteps", () => {
  it("fresh setup: only server done", () => {
    const steps = onboardingSteps(
      { serverLive: true, accountCount: 0, devices: [], refRows: [] },
      NOW,
    );
    expect(steps.map((s) => s.key)).toEqual([
      "server",
      "account",
      "pair",
      "wireless",
      "install",
      "renew",
    ]);
    expect(steps.filter((s) => s.done).map((s) => s.key)).toEqual(["server"]);
  });

  it("complete setup: all done", () => {
    const steps = onboardingSteps(
      {
        serverLive: true,
        accountCount: 1,
        devices: [
          { pairing_status: "paired", last_connected_at: "2026-12-16T11:59:00Z" },
        ],
        refRows: [entry({ next_refresh_due_at: "2026-12-20T00:00:00Z" })],
      },
      NOW,
    );
    expect(steps.every((s) => s.done)).toBe(true);
  });
});
