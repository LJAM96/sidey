import { describe, expect, it } from "vitest";
import {
  activeVersion,
  appVersions,
  buildStoreInstallPayload,
  filterApps,
  friendlyJobError,
  isHttpsUrl,
  isLiveContainerApp,
  liveContainerInstallUrl,
  parseJobResult,
  sideloadPhase,
  sideloadReady,
  slotInfo,
  storeBaseUrl,
  validateIpaFile,
  type StoreApp,
} from "./store";

const apps: StoreApp[] = [
  {
    id: "delta",
    name: "Delta",
    developer: "Riley Testut",
    description: "All-in-one emulator",
    source: "AltStore",
    versions: [
      { version: "2.0", channel: "stable", bundle_id: "com.delta", download_url: "https://example.com/delta.ipa" },
      { version: "2.1b1", channel: "beta", bundle_id: "com.delta", download_url: "https://example.com/delta2.ipa" },
    ],
  },
  {
    id: "livecontainer",
    name: "LiveContainer",
    developer: "Sidey",
    description: "Container runtime",
    source: "Sidey",
    version: "4.0",
    channel: "stable",
    bundle_id: "com.kdt.livecontainer",
    download_url: "https://example.com/lc.ipa",
  },
];

describe("filterApps", () => {
  it("matches name/description/developer case-insensitively", () => {
    expect(filterApps(apps, "delta", "all").map((a) => a.id)).toEqual(["delta"]);
    expect(filterApps(apps, "EMULATOR", "all").map((a) => a.id)).toEqual(["delta"]);
    expect(filterApps(apps, "sidey", "all").map((a) => a.id)).toEqual(["livecontainer"]);
  });

  it("filters by source", () => {
    expect(filterApps(apps, "", "Sidey").map((a) => a.id)).toEqual(["livecontainer"]);
    expect(filterApps(apps, "", "all")).toHaveLength(2);
  });
});

describe("versions", () => {
  it("falls back to synthesised version when none listed", () => {
    const v = appVersions(apps[1]);
    expect(v[0]).toMatchObject({ version: "4.0", channel: "stable" });
  });

  it("activeVersion honours selection and clamps", () => {
    expect(activeVersion(apps[0], {}).version).toBe("2.0");
    expect(activeVersion(apps[0], { delta: 1 }).version).toBe("2.1b1");
    expect(activeVersion(apps[0], { delta: 99 }).version).toBe("2.0");
  });

  it("LiveContainer special-casing", () => {
    expect(isLiveContainerApp(apps[1])).toBe(true);
    expect(isLiveContainerApp(apps[0])).toBe(false);
  });
});

describe("payloads and URLs", () => {
  it("buildStoreInstallPayload names file name-version", () => {
    const p = buildStoreInstallPayload({
      app: apps[0],
      version: appVersions(apps[0])[1],
      deviceId: "dev-1",
      mode: "native",
      appleId: "auto",
    });
    expect(p).toMatchObject({
      name: "Delta-2.1b1",
      download_url: "https://example.com/delta2.ipa",
      device_id: "dev-1",
      mode: "native",
      apple_id: "auto",
    });
  });

  it("isHttpsUrl rejects http and credentialed URLs", () => {
    expect(isHttpsUrl("https://example.com/a.ipa")).toBe(true);
    expect(isHttpsUrl("http://example.com/a.ipa")).toBe(false);
    expect(isHttpsUrl("https://user:pass@example.com/a.ipa")).toBe(false);
    expect(isHttpsUrl("")).toBe(false);
    expect(isHttpsUrl(undefined)).toBe(false);
  });

  it("storeBaseUrl trims saved value else origin", () => {
    expect(storeBaseUrl("https://sidey.example.com///", "http://localhost")).toBe("https://sidey.example.com");
    expect(storeBaseUrl(null, "http://localhost:8080")).toBe("http://localhost:8080");
    expect(storeBaseUrl("  ", "http://localhost:8080")).toBe("http://localhost:8080");
  });

  it("liveContainerInstallUrl double-encodes like legacy", () => {
    const url = liveContainerInstallUrl("https://sidey.example.com", "art/1");
    expect(url.startsWith("livecontainer://install?url=")).toBe(true);
    expect(decodeURIComponent(url.split("url=")[1])).toBe(
      "https://sidey.example.com/api/v1/store/artifacts/art%2F1/install.ipa",
    );
  });
});

describe("slotInfo", () => {
  it("uses portal availability when present", () => {
    expect(slotInfo({ registered_app_id_count: 3, app_id_max_quantity: 10, app_id_available_quantity: 7 })).toEqual({
      used: 3,
      max: 10,
      free: 7,
    });
  });

  it("defaults max to 3 and derives free", () => {
    expect(slotInfo({ registered_app_id_count: 1 })).toEqual({ used: 1, max: 3, free: 2 });
    expect(slotInfo({ registered_app_id_count: 9, app_id_max_quantity: 3 }).free).toBe(0);
  });
});

describe("sideload helpers", () => {
  it("validates .ipa files", () => {
    expect(validateIpaFile({ name: "App.ipa", size: 10 }).ok).toBe(true);
    expect(validateIpaFile({ name: "App.zip", size: 10 }).ok).toBe(false);
  });

  it("ready only with file and device", () => {
    expect(sideloadReady({ name: "a.ipa" }, "dev")).toBe(true);
    expect(sideloadReady(null, "dev")).toBe(false);
    expect(sideloadReady({ name: "a.ipa" }, "")).toBe(false);
  });

  it("phase reduces sign/install states (native)", () => {
    expect(sideloadPhase({ mode: "native", signState: "in_progress" })).toBe("waiting-sign");
    expect(sideloadPhase({ mode: "native", signState: "failed" })).toBe("sign-failed");
    expect(sideloadPhase({ mode: "native", signState: "completed" })).toBe("waiting-install");
    expect(
      sideloadPhase({ mode: "native", signState: "completed", installState: "completed", installVerified: true }),
    ).toBe("done-verified");
    expect(
      sideloadPhase({ mode: "native", signState: "completed", installState: "completed", installVerified: false }),
    ).toBe("done-unverified");
    expect(
      sideloadPhase({ mode: "native", signState: "completed", installState: "dead" }),
    ).toBe("failed");
  });

  it("phase for livecontainer completes at sign/push completion", () => {
    expect(sideloadPhase({ mode: "livecontainer", signState: "completed" })).toBe("done-verified");
    expect(sideloadPhase({ mode: "livecontainer", signState: "pending" })).toBe("waiting-sign");
  });

  it("parseJobResult handles object and JSON-string results", () => {
    expect(parseJobResult({ result: { verified: true } }).verified).toBe(true);
    expect(parseJobResult({ result: '{"verified":true}' }).verified).toBe(true);
    expect(parseJobResult({ result: "not-json" }).verified).toBeUndefined();
    expect(parseJobResult({}).verified).toBeUndefined();
  });
});

describe("friendlyJobError", () => {
  it("maps tunnel, auth and artifact failures to guidance", () => {
    expect(friendlyJobError({ error_details: "rsd tunnel down", error_category: "x" })).toContain("wireless tunnel");
    expect(friendlyJobError({ error_details: "", error_category: "auth" })).toContain("Apple account");
    expect(friendlyJobError({ error_details: "404 not found", error_category: "" })).toContain("Artifact transfer");
    const log = "TUNNEL fd00::1 59538\nRSD CONNECTED os=27.4\nClose the app on the TV.";
    expect(friendlyJobError({ error_details: log, error_category: "install_failed" })).toBe("Install failed: Close the app on the TV.");
    expect(friendlyJobError({ error_details: "boom", error_category: "other" })).toContain("boom");
  });
});
