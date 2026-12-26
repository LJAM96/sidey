import { describe, expect, it, vi } from "vitest";
import {
  addStoreSource,
  autoUpdateCatalogSource,
  buildAutoUpdatePayload,
  buildLcInstallPayload,
  buildP12PushPayload,
  connectGithub,
  downloadCertificate,
  installLiveContainer,
  normalizeGithubRepo,
  p12ExportMessage,
  p12Filename,
  p12PushMessage,
  p12TargetDevices,
  pushP12,
  removeGithubSource,
  saveGithubSource,
  setAutoUpdate,
  validateGithubSource,
  type CertFetcher,
} from "./livecontainer";
import type { Fetcher, FetchResponse } from "./accounts";

function fakeResponse(overrides: Partial<FetchResponse> = {}): FetchResponse {
  return {
    ok: true,
    status: 200,
    json: async () => ({}),
    text: async () => "",
    ...overrides,
  };
}

describe("normalizeGithubRepo (mirrors server)", () => {
  it("strips prefix, trailing slash, lowercases", () => {
    expect(normalizeGithubRepo("https://github.com/Owner/Repo/")).toBe("owner/repo");
    expect(normalizeGithubRepo("  Owner/My-App ")).toBe("owner/my-app");
  });
});

describe("validateGithubSource", () => {
  it("accepts owner/repo + ipa pattern", () => {
    expect(validateGithubSource("owner/repo", "App-*.ipa").ok).toBe(true);
    expect(validateGithubSource("https://github.com/Owner/Repo/", "app.ipa")).toMatchObject({
      ok: true,
      repository: "owner/repo",
    });
  });

  it("rejects bad repo and non-ipa patterns", () => {
    expect(validateGithubSource("noslash", "app.ipa").ok).toBe(false);
    expect(validateGithubSource("owner/repo", "app.zip").ok).toBe(false);
    expect(validateGithubSource("", "app.ipa").ok).toBe(false);
    expect(validateGithubSource("owner/.", "app.ipa").ok).toBe(false);
    expect(validateGithubSource("-bad/repo", "app.ipa").ok).toBe(false);
  });
});

describe("buildAutoUpdatePayload", () => {
  it("attaches catalog source only when enabling with a repository", () => {
    expect(buildAutoUpdatePayload({ enabled: true, repository: "o/r", assetPattern: "*.ipa" })).toEqual({
      enabled: true,
      catalog_source: { repository: "o/r", asset_pattern: "*.ipa" },
    });
    expect(buildAutoUpdatePayload({ enabled: true })).toEqual({ enabled: true, catalog_source: null });
    expect(
      buildAutoUpdatePayload({ enabled: false, repository: "o/r", assetPattern: "*.ipa" }),
    ).toEqual({ enabled: false, catalog_source: null });
  });
});

describe("autoUpdateCatalogSource (legacy suggestedRepo rule)", () => {
  it("suggests the catalog source when no GitHub source is configured", () => {
    expect(
      autoUpdateCatalogSource({
        github_repository: "",
        catalog_github_repository: "owner/repo",
        catalog_github_asset_pattern: "App-*.ipa",
      }),
    ).toEqual({ repository: "owner/repo", assetPattern: "App-*.ipa" });
  });

  it("omits catalog_source when an explicit GitHub source exists", () => {
    expect(
      autoUpdateCatalogSource({
        github_repository: "owner/custom",
        catalog_github_repository: "owner/repo",
        catalog_github_asset_pattern: "App-*.ipa",
      }),
    ).toEqual({});
    expect(autoUpdateCatalogSource({})).toEqual({
      repository: undefined,
      assetPattern: undefined,
    });
  });
});

describe("p12 helpers", () => {
  it("filename sanitizes label, disposition wins", () => {
    expect(p12Filename("Luke's iPhone!", null)).toBe("Luke_s_iPhone_.p12");
    expect(p12Filename(undefined, null)).toBe("certificate.p12");
    expect(p12Filename("x", 'attachment; filename="cert final.p12"')).toBe("cert final.p12");
  });

  it("targets exclude tvOS", () => {
    const devices = [
      { id: "1", platform: "ios" },
      { id: "2", platform: "tvos" },
      { id: "3", platform: "tvOS" },
    ];
    expect(p12TargetDevices(devices).map((d) => d.id)).toEqual(["1"]);
  });

  it("messages mirror legacy copy", () => {
    expect(p12PushMessage({ password: "pw", filename: "c.p12" })).toContain("pw");
    expect(p12PushMessage({ job_id: "j1" })).toContain("j1");
    expect(p12ExportMessage("pw")).toContain("Yours".replace("Yours", "LiveContainer"));
  });
});

describe("API calls", () => {
  it("installLiveContainer posts device+account", async () => {
    const fetcher = vi.fn(async () => fakeResponse()) as unknown as Fetcher;
    await installLiveContainer("dev-1", "auto", fetcher);
    const [path, init] = (fetcher as any).mock.calls[0];
    expect(path).toBe("/api/v1/admin/livecontainer/install");
    expect(JSON.parse(init.body)).toEqual(buildLcInstallPayload("dev-1", "auto"));
  });

  it("pushP12 posts ids and returns data", async () => {
    const fetcher = vi.fn(async () =>
      fakeResponse({ json: async () => ({ password: "pw", filename: "c.p12" }) }),
    ) as unknown as Fetcher;
    const out = await pushP12("acc-1", "dev-1", fetcher);
    expect(out.password).toBe("pw");
    const body = JSON.parse((fetcher as any).mock.calls[0][1].body);
    expect(body).toEqual(buildP12PushPayload("acc-1", "dev-1"));
  });

  it("setAutoUpdate PATCHes encoded deployment id", async () => {
    const fetcher = vi.fn(async () => fakeResponse()) as unknown as Fetcher;
    await setAutoUpdate("dep/1", { enabled: true, catalog_source: null }, fetcher);
    const [path, init] = (fetcher as any).mock.calls[0];
    expect(path).toBe("/api/v1/admin/deployments/dep%2F1/auto-update");
    expect(init.method).toBe("PATCH");
  });

  it("github source PUT/DELETE hit the right endpoints", async () => {
    const fetcher = vi.fn(async () => fakeResponse()) as unknown as Fetcher;
    await saveGithubSource("dep-1", "o/r", "*.ipa", fetcher);
    await removeGithubSource("dep-1", fetcher);
    expect((fetcher as any).mock.calls[0][1].method).toBe("PUT");
    expect((fetcher as any).mock.calls[1][1].method).toBe("DELETE");
  });

  it("addStoreSource posts url+name trimmed", async () => {
    const fetcher = vi.fn(async () => fakeResponse()) as unknown as Fetcher;
    await addStoreSource(" https://example.com/source.json ", " My Source ", fetcher);
    const body = JSON.parse((fetcher as any).mock.calls[0][1].body);
    expect(body).toEqual({ url: "https://example.com/source.json", name: "My Source" });
  });

  it("downloadCertificate derives filename + password header", async () => {
    const fetcher: CertFetcher = async () =>
      ({
        ok: true,
        status: 200,
        headers: {
          get: (n: string) =>
            n === "Content-Disposition"
              ? 'attachment; filename="my cert.p12"'
              : n === "X-P12-Password"
                ? "pw123"
                : n === "Content-Type"
                  ? "application/octet-stream"
                  : null,
        },
        blob: async () => new Blob(["p12"]),
        json: async () => ({}),
      }) as any;
    const out = await downloadCertificate("acc-1", "Label", fetcher);
    expect(out.filename).toBe("my cert.p12");
    expect(out.password).toBe("pw123");
    expect(await out.blob.text()).toBe("p12");
  });

  it("downloadCertificate surfaces JSON errors", async () => {
    const fetcher: CertFetcher = async () =>
      ({
        ok: false,
        status: 500,
        headers: { get: () => "application/json" },
        blob: async () => new Blob([]),
        json: async () => ({ error: "no cert yet" }),
      }) as any;
    await expect(downloadCertificate("acc-1", "L", fetcher)).rejects.toThrow("no cert yet");
  });
});

describe("connectGithub", () => {
  const reply = (body: unknown, ok = true) => ({ ok, status: ok ? 200 : 422, json: async () => body }) as unknown as Response;
  const start = { user_code: "WDJB-MJHT", verification_uri: "https://github.com/login/device", interval: 5 };

  it("waits as long as asked, survives a dropped connection and returns the result", async () => {
    const answers = [
      () => reply(start),
      () => reply({ pending: true, interval: 10 }),
      () => { throw new TypeError("offline"); },
      () => reply({ configured: true, login: "me" }),
    ];
    const waits: number[] = [];
    const codes: string[] = [];
    const result = await connectGithub(" Iv23 ", (c) => codes.push(c.user_code), () => true,
      async () => answers.shift()!(), async (s) => void waits.push(s));
    expect(result?.login).toBe("me");
    expect(codes).toEqual(["WDJB-MJHT"]);
    expect(waits).toEqual([5, 10, 10]);
  });

  it("reports a refusal and stops when no longer active", async () => {
    const refused = [reply(start), reply({ error: "declined" }, false)];
    await expect(connectGithub("x", () => {}, () => true, async () => refused.shift()!, async () => {})).rejects.toThrow("declined");
    let active = true;
    const result = await connectGithub("x", () => (active = false), () => active, async () => reply(start), async () => {});
    expect(result).toBeNull();
  });
});
