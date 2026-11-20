import { delay, http, HttpResponse, type RequestHandler } from "msw";
import type { ApiStatus, ApiTestingCapabilities, ApiTestingScanResult, ApiTestingNotificationResult } from "../../api/client";
import { sampleQuery, sampleResults } from "../fixtures";

const startedAt = "2026-01-15T10:30:00Z";
const finishedAt = "2026-01-15T10:30:02Z";
const status: ApiStatus = {
  api: { startedAt, port: 3000 },
  bot: { status: "ready", connected: true, lastReadyAt: startedAt, lastError: null },
  scanner: { status: "running", loopRunning: true, lastRun: { mode: "loop", startedAt, finishedAt: null, durationMs: null, error: null } },
  commands: ["agentprompt", "cashsearch"],
};
const capabilities: ApiTestingCapabilities = {
  testingEnabled: true, discordConnected: true, notificationProviders: ["Discord"],
  availableQueryTypes: ["cashConverters", "ebay", "gumtree", "salvos"],
  availableScannerTypes: ["cashConverters", "ebay", "gumtree", "salvos"],
};
const scan: ApiTestingScanResult = {
  id: "demo-scan", startedAt, finishedAt, durationMs: 2000,
  items: [{ source: "cashConverters", title: "Mirrorless camera with kit lens", url: "https://example.com/items/camera", price: 450, imageUrl: null, passedFilters: true, filterReason: null }],
  notifications: [{ source: "cashConverters", title: "Mirrorless camera with kit lens", url: "https://example.com/items/camera", price: 450 }],
  errors: [], notificationsPublished: false,
};
const delivery: ApiTestingNotificationResult = {
  id: "demo-notification", startedAt, finishedAt, durationMs: 120,
  outcomes: [{ provider: "Discord", status: "sent", reason: null }], error: null,
};

// Fresh handler state per story: mutations and history never leak between views.
export function dashboardHandlers(scenario: unknown): RequestHandler[] {
  let queries = scenario === "empty" ? [] : [{ ...sampleQuery }];
  const scans: ApiTestingScanResult[] = [scan];
  const notifications: ApiTestingNotificationResult[] = [delivery, { ...delivery, id: "demo-failed", outcomes: [{ provider: "Discord", status: "failed", reason: "Example: user has DMs disabled" }], error: "Example delivery failure" }];
  return [
    http.get("*/api/status", async () => {
      if (scenario === "loading") await delay("infinite");
      if (scenario === "error") return HttpResponse.json({ error: "Example API unavailable" }, { status: 503 });
      return HttpResponse.json(status);
    }),
    http.get("*/api/testing/capabilities", async () => {
      if (scenario === "loading") await delay("infinite");
      return HttpResponse.json({ ...capabilities, testingEnabled: scenario !== "testing-disabled" });
    }),
    http.get("*/api/queries", async () => {
      if (scenario === "loading") await delay("infinite");
      if (scenario === "error") return HttpResponse.json({ error: "Example API unavailable" }, { status: 503 });
      return HttpResponse.json({ queries });
    }),
    http.get("*/api/search-results", () => HttpResponse.json({ results: scenario === "empty" ? [] : sampleResults })),
    http.post("*/api/queries", () => {
      queries = [...queries, { ...sampleQuery, id: "demo-created", name: "New sample query" }];
      return HttpResponse.json({ success: true });
    }),
    http.put("*/api/queries", () => HttpResponse.json({ success: true })),
    http.delete("*/api/queries", () => { queries = []; return HttpResponse.json({ success: true }); }),
    http.get("*/api/testing/runs", () => HttpResponse.json({ results: scenario === "empty" ? [] : scans })),
    http.get("*/api/testing/notifications", () => HttpResponse.json({ results: scenario === "empty" ? [] : notifications })),
    http.post("*/api/testing/scans/run", async () => { await delay(250); scans.unshift({ ...scan }); return HttpResponse.json(scan); }),
    http.post("*/api/testing/notifications", async () => { await delay(250); notifications.unshift({ ...delivery }); return HttpResponse.json(delivery); }),
    http.all(/\/api(?:\/|$)/, () => HttpResponse.json({ error: "This API route has no Storybook fixture" }, { status: 501 })),
  ];
}
