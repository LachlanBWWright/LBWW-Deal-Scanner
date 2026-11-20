// Storybook-only connection boundary: never read real hosts, tokens or storage.
import createClient from "openapi-fetch";
import type { paths } from "../src/api/schema";
export type {
  ApiStatus, ApiCommandList, ApiRunScanResponse, ApiTestingCapabilities,
  ApiTestingNotificationResult, ApiTestingNotificationHistory,
  ApiTestingScanResult, ApiTestingScanHistory,
} from "../src/api/client";

export const isVmDevelopment = false;
export const apiClient = createClient<paths>({ baseUrl: "" });
export function getApiClient(): typeof apiClient { return apiClient; }
export function getApiHost(): string { return ""; }
export function getApiSecret(): string { return ""; }
export function getApiHeaders(): Record<string, string> { return {}; }
export function setApiHost(host: string): void { void host; }
export function setApiSecret(secret: string): void { void secret; }
