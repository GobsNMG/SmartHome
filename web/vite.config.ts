import path from "node:path";
import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

// The SmartHome Go backend embeds ./dist into its binary (//go:embed all:dist),
// so production output goes to dist/. `npm run dev` serves with hot reload and
// proxies /api to a running hub (HUB=http://pi.local:8080 npm run dev).
// Nothing is inlined as a data: URL so fonts and assets obey same-origin CSP.
export default defineConfig({
  plugins: [react(), tailwindcss()],
  resolve: { alias: { "@": path.resolve(import.meta.dirname, "./src") } },
  build: { outDir: "dist", emptyOutDir: true, assetsInlineLimit: 0 },
  server: { proxy: { "/api": process.env.HUB ?? "http://127.0.0.1:8080" } },
});
