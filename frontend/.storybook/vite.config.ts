import vue from "@vitejs/plugin-vue";
import { defineConfig } from "vite";
import { fileURLToPath } from "node:url";

export default defineConfig({
  plugins: [vue()],
  resolve: { alias: [
    { find: /^.*\/api\/client$/, replacement: fileURLToPath(new URL("./api-client.ts", import.meta.url)) },
    { find: "@", replacement: fileURLToPath(new URL("../src", import.meta.url)) },
  ] },
  server: { host: "127.0.0.1" },
});
