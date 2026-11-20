import type { Meta, StoryObj } from "@storybook/vue3-vite";
import { expect, fn, userEvent, within } from "storybook/test";
import QueryList from "../components/QueryList.vue";
import { sampleQuery, sampleResults } from "./fixtures";

const meta = {
  title: "Queries/Saved queries", component: QueryList, tags: ["autodocs"],
  args: { filteredQueries: [sampleQuery], searchResults: sampleResults, editingQueryId: null, editingQueryType: null, onEdit: fn(), onDelete: fn() },
  parameters: { layout: "padded", docs: { description: { component: "Sample data only. Edit and delete emit actions without calling an API." } } },
} satisfies Meta<typeof QueryList>;
export default meta;
type Story = StoryObj<typeof meta>;
export const WithLatestResult: Story = {
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByText("Mirrorless camera with kit lens")).toBeVisible();
    await userEvent.click(canvas.getByRole("button", { name: "Edit query" }));
    await expect(args.onEdit).toHaveBeenCalledWith(sampleQuery);
  },
};
export const Empty: Story = { args: { filteredQueries: [], searchResults: [] } };
export const NoResultsYet: Story = { args: { searchResults: [] } };
export const Editing: Story = { args: { editingQueryId: sampleQuery.id, editingQueryType: sampleQuery.type } };
export const LongName: Story = { args: { filteredQueries: [{ ...sampleQuery, name: "A long saved query name to check wrapping and truncation on narrow screens — camera body, lens and accessories" }] } };
export const DeleteAction: Story = {
  play: async ({ canvasElement, args }) => {
    await userEvent.click(within(canvasElement).getByRole("button", { name: "Delete query" }));
    await expect(args.onDelete).toHaveBeenCalledWith(sampleQuery);
  },
};
