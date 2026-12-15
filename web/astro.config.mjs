// Parcel dashboard: a static Astro build embedded in the parceld binary
// (internal/web/static). The server's CSP allows no inline script or style,
// so stylesheets are always external and the app mounts from a bundled
// module (scripts/check-csp.mjs fails the build if anything is inlined).
// Preact's JSX is compiled by Vite from tsconfig (jsxImportSource); no
// island runtime is needed.
//
// `npm run dev` serves on :4321 and forwards /api to a local parceld on
// :7070 (override with PARCEL_DEV_API).
import { defineConfig } from "astro/config";
import tailwindcss from "@tailwindcss/vite";

// spaFallback serves the app for client-side routes like /apps/web in dev,
// as parceld does in production.
const spaFallback = {
  name: "parcel-spa-fallback",
  configureServer(server) {
    server.middlewares.use((req, _res, next) => {
      const url = req.url || "/";
      if (req.method === "GET" && !url.startsWith("/api/") && !url.startsWith("/@") && !url.startsWith("/node_modules/") && !/\.[a-z0-9]+(\?|$)/i.test(url) && req.headers.accept?.includes("text/html")) req.url = "/";
      next();
    });
  },
};

export default defineConfig({
  output: "static",
  outDir: "../internal/web/static",
  build: { inlineStylesheets: "never", assets: "assets" },
  vite: {
    plugins: [tailwindcss(), spaFallback],
    build: { assetsInlineLimit: 0 },
    server: { proxy: { "/api": process.env.PARCEL_DEV_API || "http://127.0.0.1:7070" } },
  },
  devToolbar: { enabled: false },
  server: { port: 4321 },
});
