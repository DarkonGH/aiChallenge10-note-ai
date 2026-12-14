import { fileURLToPath, URL } from "node:url";
import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

export default defineConfig({
  plugins: [react()],
  resolve: {
    alias: {
      "@noteai/client-ts": fileURLToPath(
        new URL("../../packages/client-ts/src/index.ts", import.meta.url),
      ),
    },
  },
  server: {
    port: 5173,
    proxy: {
      "/api": "http://127.0.0.1:8095",
      "/healthz": "http://127.0.0.1:8095",
    },
    fs: { allow: ["../.."] },
  },
  build: {
    outDir: "dist",
    sourcemap: false,
  },
});
