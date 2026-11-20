import type { Meta, StoryObj } from "@storybook/vue3-vite";
import { expect, fn, userEvent, within } from "storybook/test";
import Button from "../components/ui/button/Button.vue";

type ButtonArgs = InstanceType<typeof Button>["$props"] & { onClick: () => void };

const meta = {
  title: "UI/Button", component: Button, tags: ["autodocs"],
  args: { variant: "default", size: "default", disabled: false, onClick: fn() },
  argTypes: {
    variant: { control: "select", options: ["default", "secondary", "ghost", "outline", "destructive"] },
    size: { control: "select", options: ["default", "sm", "lg"] },
  },
  render: (args) => ({ components: { Button }, setup: () => ({ args }), template: '<Button v-bind="args">Save query</Button>' }),
} satisfies Meta<ButtonArgs>;
export default meta;
type Story = StoryObj<typeof meta>;
export const Primary: Story = {
  play: async ({ canvasElement, args }) => {
    await userEvent.click(within(canvasElement).getByRole("button", { name: "Save query" }));
    await expect(args.onClick).toHaveBeenCalledOnce();
  },
};
export const Secondary: Story = { args: { variant: "secondary" } };
export const Destructive: Story = { args: { variant: "destructive" } };
export const Outline: Story = { args: { variant: "outline" } };
export const Disabled: Story = {
  args: { disabled: true },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).getByRole("button")).toBeDisabled();
  },
};
