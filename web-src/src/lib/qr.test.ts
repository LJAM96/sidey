import { afterEach, describe, expect, it, vi } from "vitest";
import { renderQr } from "./qr";

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("renderQr", () => {
  it("clears the container and uses the global QRCode constructor", async () => {
    const calls: Array<{ el: unknown; options: unknown }> = [];
    class FakeQr {
      constructor(el: unknown, options: unknown) {
        calls.push({ el, options });
      }
    }
    vi.stubGlobal("window", { QRCode: FakeQr });
    const el = { innerHTML: "stale" } as unknown as HTMLElement;

    await expect(renderQr(el, '{"v":2,"code":"abc"}')).resolves.toBe(true);
    expect(el.innerHTML).toBe("");
    expect(calls).toHaveLength(1);
    expect(calls[0].options).toMatchObject({
      text: '{"v":2,"code":"abc"}',
      width: 180,
      height: 180,
    });
  });

  it("returns false when there is no browser document", async () => {
    vi.stubGlobal("window", undefined);
    await expect(renderQr({} as HTMLElement, "payload")).resolves.toBe(false);
  });
});
