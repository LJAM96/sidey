/*
 * Vendored QR renderer for pairing payloads.
 *
 * This is the same davidshimjs/qrcodejs MIT build the legacy dashboard
 * serves from web/vendor/qrcode.min.js. It is loaded as a classic script
 * on first use so the global `QRCode` constructor stays out of the main
 * bundle. See qrcode.LICENSE.
 */
import qrScriptUrl from "../vendor/qrcode.min.js?url";

type QrConstructor = new (
  el: HTMLElement,
  options: { text: string; width: number; height: number; correctLevel: number },
) => unknown;

declare global {
  interface Window {
    QRCode?: QrConstructor;
  }
}

let loading: Promise<void> | null = null;

function loadQrScript(): Promise<void> {
  if (typeof window === "undefined") {
    return Promise.reject(new Error("no browser window"));
  }
  if (window.QRCode) return Promise.resolve();
  if (typeof document === "undefined") {
    return Promise.reject(new Error("no browser document"));
  }
  loading ??= new Promise<void>((resolve, reject) => {
    const script = document.createElement("script");
    script.src = qrScriptUrl;
    script.async = true;
    script.onload = () => resolve();
    script.onerror = () => {
      loading = null;
      reject(new Error("could not load the QR renderer"));
    };
    document.head.appendChild(script);
  });
  return loading;
}

/** Render `text` as a QR code into `el`. Returns false when unavailable. */
export async function renderQr(el: HTMLElement, text: string): Promise<boolean> {
  try {
    await loadQrScript();
  } catch {
    return false;
  }
  const Qr = window.QRCode;
  if (!Qr) return false;
  el.innerHTML = "";
  new Qr(el, { text, width: 180, height: 180, correctLevel: 2 });
  return true;
}
