import type { Preview } from "@storybook/vue3-vite";
import "../src/style.css";
import { initialize, mswLoader } from "msw-storybook-addon";
import { dashboardHandlers } from "../src/stories/pages/dashboard-api";
import { useTestingConsole } from "../src/composables/useTestingConsole";

initialize({ onUnhandledRequest(request, print) {
  if (new URL(request.url).pathname.startsWith("/api/")) print.error();
} });

const preview: Preview = {
  beforeEach() {
    const state = useTestingConsole();
    state.capabilities.value = null;
    state.notificationHistory.value = [];
    state.scanHistory.value = [];
    state.lastNotificationResult.value = null;
    state.lastScanResult.value = null;
    state.loading.value = false;
    state.sending.value = false;
    state.scanning.value = false;
    state.errorMessage.value = null;
    state.successMessage.value = null;
  },
  loaders: [async (context) => mswLoader({
    ...context,
    parameters: {
    options: { storySort: { order: ["Pages", "Queries", "UI"] } }, ...context.parameters, msw: { handlers: dashboardHandlers(context.parameters.dashboardScenario) } },
  })],
  parameters: {
    options: { storySort: { order: ["Pages", "Queries", "UI"] } },
    layout: "padded",
    controls: { matchers: { color: /(background|color)$/i, date: /Date$/ } },
    backgrounds: { options: { scanner: { name: "Scanner", value: "#0b1222" } } },
  },
  initialGlobals: { backgrounds: { value: "scanner" } },
};
export default preview;
