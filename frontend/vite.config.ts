import { defineConfig } from "vite";
import vue from "@vitejs/plugin-vue";
import path from "node:path";

const apiTarget =
  process.env.VITE_API_TARGET ??
  `http://127.0.0.1:${process.env.API_PORT ?? "3000"}`;

export default defineConfig({
  plugins: [
    vue(),
    {
      name: "protect-vm-api-proxy",
      configureServer(server) {
        if (!process.env.DEALSCANNER_API_SECRET) return;
        server.middlewares.use((request, response, next) => {
          if (!request.url?.startsWith("/api")) return next();
          const origin = request.headers.origin;
          if (request.headers["sec-fetch-site"] === "cross-site" ||
              (origin && origin !== `http://${request.headers.host}`)) {
            response.statusCode = 403;
            response.end("Cross-origin access to the VM dev proxy is forbidden.");
            return;
          }
          next();
        });
      },
    },
  ],
  resolve: {
    alias: {
      "@": path.resolve(__dirname, "./src"),
    },
  },
  server: {
    proxy: {
      "/api": {
        target: apiTarget,
        configure(proxy) {
          proxy.on("proxyReq", (request) => {
            if (process.env.DEALSCANNER_API_SECRET) {
              request.setHeader("X-API-SECRET", process.env.DEALSCANNER_API_SECRET);
            }
          });
        },
      },
      "/docs": apiTarget,
      "/openapi.json": apiTarget,
    },
  },
});
