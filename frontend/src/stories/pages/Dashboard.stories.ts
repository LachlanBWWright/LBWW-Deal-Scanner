import type { Meta, StoryObj } from "@storybook/vue3-vite";
import { expect, userEvent, within } from "storybook/test";
import App from "../../App.vue";

const meta = {
  title: "Pages/Dashboard", component: App,
  parameters: {
    layout: "fullscreen",
    docs: { description: { component: "The real App.vue and its real tabs, driven by mocked HTTP responses. No VM credentials or live requests." } },
  },
} satisfies Meta<typeof App>;
export default meta;
type Story = StoryObj<typeof meta>;

export const SavedQueries: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(await canvas.findByText("Bot: Connected")).toBeVisible();
    await expect(await canvas.findByText("Mirrorless camera")).toBeVisible();
    await userEvent.type(canvas.getByRole("searchbox"), "does not exist");
    await expect(canvas.getByText("No queries match the current filters.")).toBeVisible();
    await userEvent.clear(canvas.getByRole("searchbox"));
    await expect(canvas.getByText("Mirrorless camera")).toBeVisible();
  },
};
export const QueryEditor: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await canvas.findByText("Mirrorless camera");
    await userEvent.click(canvas.getByRole("button", { name: "Edit query" }));
    const dialog = await within(canvasElement.ownerDocument.body).findByRole("dialog");
    await expect(within(dialog).getByRole("heading", { name: "Update query" })).toBeVisible();
  },
};
export const EmptyQueries: Story = {
  parameters: { dashboardScenario: "empty" },
  play: async ({ canvasElement }) => {
    await expect(await within(canvasElement).findByText("No queries match the current filters.")).toBeVisible();
  },
};
export const Loading: Story = { parameters: { dashboardScenario: "loading" } };
export const ApiUnavailable: Story = {
  parameters: { dashboardScenario: "error" },
  play: async ({ canvasElement }) => {
    await expect(await within(canvasElement).findByRole("alert")).toHaveTextContent("Cannot connect to the API");
  },
};
export const ManualScans: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await canvas.findByText("Testing ON");
    await userEvent.click(canvas.getByRole("button", { name: "Manual scans" }));
    await expect(await canvas.findByRole("heading", { name: "Manual Scan Tester" })).toBeVisible();
    await userEvent.type(canvas.getByPlaceholderText("https://..."), "https://example.com/search/camera");
    await userEvent.click(canvas.getByRole("button", { name: "Run scan" }));
    await expect(await canvas.findByText("Scan completed: 1 notification(s)")).toBeVisible();
  },
};
export const Notifications: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await canvas.findByText("Testing ON");
    await userEvent.click(canvas.getByRole("button", { name: "Notifications" }));
    await expect(await canvas.findByRole("heading", { name: "Notification Tester" })).toBeVisible();
    await userEvent.type(canvas.getByPlaceholderText("Deal title"), "Example camera deal");
    await userEvent.click(canvas.getByRole("button", { name: "Send notification" }));
    await expect(await canvas.findByText("Test notification sent")).toBeVisible();
  },
};
export const Outcomes: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await canvas.findByText("Testing ON");
    await userEvent.click(canvas.getByRole("button", { name: "Outcomes" }));
    await expect(await canvas.findByRole("heading", { name: "Outcomes" })).toBeVisible();
    await userEvent.click(canvas.getByRole("button", { name: "Refresh" }));
    await expect(await canvas.findByText("Example delivery failure")).toBeVisible();
  },
};
export const TestingDisabled: Story = {
  parameters: { dashboardScenario: "testing-disabled" },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await canvas.findByText("Testing OFF");
    await userEvent.click(canvas.getByRole("button", { name: "Manual scans" }));
    await expect(await canvas.findByText("Testing disabled")).toBeVisible();
  },
};

export const CreateQuery: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await canvas.findByText("Mirrorless camera");
    await userEvent.click(canvas.getByRole("button", { name: "+ New" }));
    const dialog = await within(canvasElement.ownerDocument.body).findByRole("dialog");
    await expect(within(dialog).getByRole("heading", { name: "Create saved query" })).toBeVisible();
  },
};
export const DeleteConfirmation: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await canvas.findByText("Mirrorless camera");
    await userEvent.click(canvas.getByRole("button", { name: "Delete query" }));
    const dialog = await within(canvasElement.ownerDocument.body).findByRole("dialog");
    await expect(within(dialog).getByRole("heading", { name: "Delete this saved query?" })).toBeVisible();
  },
};
