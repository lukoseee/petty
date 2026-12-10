import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

// The backend serves JSON under /api and the Keycloak redirects under /auth.
// In dev, Vite proxies both so the session cookie and the OAuth callbacks
// share the frontend's origin.
export default defineConfig({
  plugins: [react(), tailwindcss()],
  server: {
    port: 5173,
    strictPort: true,
    proxy: {
      "/api": {
        target: process.env.VITE_API_PROXY_TARGET ?? "http://localhost:8787",
        changeOrigin: false,
      },
      "/auth": {
        target: process.env.VITE_API_PROXY_TARGET ?? "http://localhost:8787",
        changeOrigin: false,
      },
    },
    allowedHosts: ["pettyy.uk"],
  },
});
