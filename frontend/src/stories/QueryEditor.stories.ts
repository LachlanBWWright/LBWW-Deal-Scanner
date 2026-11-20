import type { Meta, StoryObj } from "@storybook/vue3-vite";
import { ref, watch } from "vue";
import { expect, fn, userEvent, within } from "storybook/test";
import QueryEditor from "../components/QueryEditor.vue";
import { sampleForm, sampleQuery } from "./fixtures";

const meta = {
  title: "Queries/Editor", component: QueryEditor, tags: ["autodocs"],
  args: {
    selectedType: "cashConverters", form: sampleForm, editingQuery: null, saving: false,
    formFields: [
      { label: "Name", key: "name", type: "text" },
      { label: "Maximum price", key: "maxPrice", type: "number" },
      { label: "Required phrases", key: "requiredPhrases", type: "text" },
      { label: "Excluded phrases", key: "excludePhrases", type: "text" },
    ], onSave: fn(), onReset: fn(),
  },
  render: (args) => ({
    components: { QueryEditor },
    setup() {
      const form = ref({ ...args.form });
      watch(() => args.form, (value) => { form.value = { ...value }; });
      return { args, form };
    },
    template: '<QueryEditor v-bind="args" v-model:form="form" />',
  }),
} satisfies Meta<typeof QueryEditor>;
export default meta;
type Story = StoryObj<typeof meta>;
export const Create: Story = {
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    const name = canvas.getByRole("textbox", { name: "Name" });
    await userEvent.clear(name);
    await userEvent.type(name, "Updated camera query");
    await expect(name).toHaveValue("Updated camera query");
    await userEvent.click(canvas.getByRole("checkbox", { name: "Send notifications as DM only" }));
    await expect(canvas.getByRole("checkbox")).toBeChecked();
    await userEvent.click(canvas.getByRole("button", { name: "Create query" }));
    await expect(args.onSave).toHaveBeenCalledOnce();
  },
};
export const Edit: Story = { args: { editingQuery: sampleQuery } };
export const Saving: Story = {
  args: { saving: true },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).getByRole("button", { name: "Create query" })).toBeDisabled();
  },
};
