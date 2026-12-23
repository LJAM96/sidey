import { svelte } from "@sveltejs/vite-plugin-svelte";
import { defineConfig } from "vite";

// Built output is committed under web/v2/ and embedded in the Go binary
// (webassets.Sub serves it at /v2/). The legacy dashboard remains at "/"
// until feature parity is reached — see MIGRATION.md. CI rebuilds and
// fails if the committed assets drift from the sources.
export default defineConfig({
  base: "/v2/",
  plugins: [svelte()],
  build: {
    outDir: "../web/v2",
    emptyOutDir: true,
  },
});
