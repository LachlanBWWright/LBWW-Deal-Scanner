import type { Meta, StoryObj } from "@storybook/vue3-vite";
import Badge from "../components/ui/badge/Badge.vue";

const meta = {
  title: "UI/Badge", component: Badge, tags: ["autodocs"],
  args: { variant: "outline" },
  argTypes: { variant: { control: "select", options: ["default", "secondary", "outline", "success", "warning", "destructive"] } },
  render: (args) => ({ components: { Badge }, setup: () => ({ args }), template: '<Badge v-bind="args">Scanner status</Badge>' }),
} satisfies Meta<typeof Badge>;
export default meta;
type Story = StoryObj<typeof meta>;
export const Neutral: Story = {};
export const Connected: Story = { args: { variant: "success" } };
export const Pending: Story = { args: { variant: "warning" } };
export const Failed: Story = { args: { variant: "destructive" } };
