# Vue dashboard

## Component development with Storybook

Run **Storybook** from T3, or:

```bash
pnpm --dir frontend install --frozen-lockfile
pnpm --dir frontend run storybook
```

Open http://127.0.0.1:6010. Stories include button and status badge variants,
empty/populated/editing query lists, and interactive create/edit/saving forms.
The Controls panel edits component props; Actions records emitted edit, delete,
save and reset events. Interaction stories check clicks, form updates and
saving/disabled states when opened. The Accessibility panel checks each story.

**Pages / Dashboard** renders the actual `App.vue`, its navigation and all four
real tabs: saved queries/editor, manual scans, notifications, and outcomes.
Page stories cover populated/empty queries, loading, API failure, and testing
disabled. Their play functions exercise searching, opening the editor, running a
mock scan, sending a mock notification, and loading outcomes.

MSW intercepts the actual fetch/OpenAPI requests using fictional fixtures.
Handlers and shared testing-console state reset for each story. The Storybook
Vite config substitutes an API connection module that never reads localStorage,
environment credentials, or a real host. Unmocked API routes return a local 501
response. No VM or backend is needed. The worker is generated automatically by
the Storybook scripts into an ignored directory; it is not part of the Vue app
build. Page stories live in `src/stories/pages/Dashboard.stories.ts`, and their
HTTP fixtures live alongside them in `dashboard-api.ts`.

Add stories next to components or under `src/stories`, using the `*.stories.ts`
filename pattern. Import global styles once in `.storybook/preview.ts`.
Use `satisfies Meta<typeof Component>` and `StoryObj<typeof meta>` for typed args.
Interaction helpers come from `storybook/test`.

```bash
pnpm --dir frontend run typecheck
pnpm --dir frontend run lint
pnpm --dir frontend run build-storybook
```

The static build goes to ignored `frontend/storybook-static/`. It can be served
as a standalone site. Storybook is a development dependency and is not included
in the production dashboard bundle. No hosted visual-testing service is configured.

## Boot Vue from T3

- **Vue → live VM** starts Vue on port 5173 with the live API over SSH.
- **Vue (frontend only)** starts Vite on port 5174, without starting a backend.
  It uses the normal API settings/local proxy. The separate port lets it run
  alongside the live-VM dashboard.
- **Local frontend + Go** starts both local services.

The two frontend actions open their preview automatically. Install dependencies
with the T3 **Install frontend dependencies** action first on a fresh checkout.

## Live VM development

See [the development scripts](../scripts/README.md#develop-the-vue-dashboard-against-the-live-vm)
for the separate `scripts/dev-dealvm.sh` workflow. That dashboard edits live data;
Storybook does not.
