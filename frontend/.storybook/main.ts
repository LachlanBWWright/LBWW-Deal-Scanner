import type { StorybookConfig } from "@storybook/vue3-vite";
import { fileURLToPath } from "node:url";

const config: StorybookConfig = {
  staticDirs: ["./public"],
  stories: ["../src/**/*.stories.ts"],
  addons: ["@storybook/addon-docs", "@storybook/addon-a11y"],
  framework: { name: "@storybook/vue3-vite", options: { docgen: "vue-component-meta" } },
  // Deliberately do not inherit the application's credential-bearing VM proxy.
  core: {
    disableTelemetry: true,
    builder: {
      name: "@storybook/builder-vite",
      options: { viteConfigPath: fileURLToPath(new URL("./vite.config.ts", import.meta.url)) },
    },
  },
};
export default config;
