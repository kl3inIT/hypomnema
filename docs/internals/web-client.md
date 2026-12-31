# Web client and Orca plugin

`web/` is a Vite + React + TypeScript SPA using TanStack Router (file routes under `web/src/routes` and a feature module's `routes/`), TanStack Query,
TanStack Form + zod, TanStack Table, Tailwind CSS, and shadcn/ui on Base UI.

## Embedding and serving (`web/embed.go` + `internal/controlplane/webui`)

- **Embedded in `cmd/hypomnema`.** `make build` builds `web/dist` first and embeds it into the control plane binary
  (a build with only `dist/.gitkeep` serves no UI). In dev, `pnpm dev` proxies `/api`, `/livez`, and `/readyz` to
  `HYPOMNEMA_API_URL`.
- **Caching and security headers.** `webui` serves `assets/*` with immutable long-term caching, `sw.js` with
  `Cache-Control: no-cache`, and SPA fallback `index.html` with a same-origin CSP. View-only share links (`/s/*`) also
  set `X-Robots-Tag: noindex, nofollow` and `no-store`.
- **Server paths never fall back to `index.html`.** Missing assets and server prefixes (`/api`, `/node`, `/livez`,
  `/readyz`) return 404.
- **Selective gzip compression.** HTML/CSS/JS/JSON/SVG responses are gzipped via chi's compressor; SSE streams and
  binary/file downloads are never compressed.

## API contract and data fetching

- **Contract-first generation.** `api/openapi.yaml` generates both Go server/CLI types (`make openapi-generate`) and
  TypeScript client/query helpers (`web/src/api/generated/*.gen.ts` via `make web-api-generate`). Never edit generated
  files by hand; on merge conflicts, resolve `api/openapi.yaml` and regenerate both (`make openapi-check`,
  `make web-api-check`).
- **Generated query options and keys only.** Feature hooks (`use-*.ts`) spread generated `*Options()` / `*Mutation()`
  and invalidate with generated `*QueryKey()` or `everyCall` (`web/src/lib`). Never hand-write query keys.
- **SSE synchronization.** Live views subscribe to `/api/v1/events/stream` with `Last-Event-ID` resumption and
  invalidate affected queries rather than polling.
- **CLI parity.** The web client exposes no control-plane capability that `hypomnema` CLI cannot also perform.

## Layering, primitives, and lint gates

- **Feature-first layout (`web/src/features/<area>`).** Route files stay thin. `web/src/components` holds stateless
  shared UI only; a component moves there only when at least two features outside its owner import it.
- **Feature module** (trial, [decision](../decisions/2026-12-30-module-trial.md)). Its pages
  are in `web/src/features/<area>/routes`, mounted into the route tree by `web/vite.config.ts`; its Integrations tab
  and search words are in `module.ts`, which `web/src/modules.ts` finds by folder; its browser tests are in `tests/`.
  Nothing outside the folder names it. `modules.ts` is the one way shared UI reaches into a feature.
- **Enforced import boundaries.** `web/.oxlintrc.json` forbids import cycles (`import/no-cycle`) and forbids
  `components`, `lib`, and `hooks` from importing `features` or `routes` (`no-restricted-imports`). No barrel files;
  file names are kebab-case.
- **Dead-code gate.** `knip` (`web/knip.jsonc`, run by `make web-check`) fails on unused files, exports, or
  dependencies. Do not export symbols used only in their own file.
- **Primitives and tokens.** Build from `web/src/components/ui` (shadcn) and semantic tokens in `web/src/index.css` —
  never raw Tailwind palette colors or `dark:` overrides, and never restyle primitives from callers
  (`@shadcn/lint`: `no-raw-colors`, `no-restyle`, `no-unknown-classes`, `require-static-classes`). Use `Select`, never
  `NativeSelect` (linted).
- **Registry first (owner, 2026-12-10, issue #2531).** Before a UI part is written by hand, search the shadcn
  registry index (`https://ui.shadcn.com/r/registries.json`; `pnpm dlx shadcn@latest search @<registry> -q <word>`)
  and the registries `web/components.json` names. Take a matching item when its license allows: install it with
  `shadcn add`, keep its notice (a header in the file and an entry in `web/THIRD_PARTY_NOTICES.md`), and adapt it to
  the house theme's tokens. Prefer an item built on Base UI (the `base-nova` style) or on the primitives in
  `web/src/components/ui`; one that pulls in Radix primitives the app does not use is a cost. The PR says which
  registry item each part came from; a part is written by hand only when none fits, and the PR says why. Vendored
  registry items live under `web/src/components/<registry>/` (`reui`, `kibo-ui`), kept as the registry gives them,
  outside oxlint; a change to one is named in its header.
- **Bot-scoped New chat.** General New chat is removed from the sidebar and the pane `+` menu (#2156, owner 2026-12-05);
  a new chat starts only from a Bot (Bot row when it has no chat, Bot row menu "New chat", or Bot page "New chat",
  opening `/?bot=<id>`). Opening `/` without `?bot=` resumes the last place or opens the main Bot's main chat (or
  `/?bot=<main>` when it has none).
- **Unified inline grant cards.** `GrantRequestCard` (`web/src/features/approvals/connection-request-card.tsx`) renders
  inline Bot capability requests for Connections (including personal messaging accounts `telegram`/`whatsapp`/`zalo`
  with a safety note), Skills, and Repositories, sharing `handoffApprovalFocus` with `ApprovalCard`.

- **Apps from MCP servers.** The sidebar's group of that name (`web/src/features/mcp-apps/app-entries.tsx`) lists the
  pages the owner's servers offer (`GET /mcp-app-entries`), each with the client's one icon and its server's label,
  since the title is the server's word. They are data and not code, so they do not go through `modules.ts`. Only a
  press of an entry or of an Open button calls the tool; `/apps/$server/$tool` alone shows what was kept. An approval
  the page's call waits for stands above the page and in the Inbox, as the owner's own.

## Orca plugin (`orca/`)

- `orca/` is a standalone client of the control plane's SSE stream (`GET /events/stream`) and question API, using a
  dedicated owner token stored in Orca's secrets.
- **Parity trap.** Because Orca loads only a plugin's own files, the Work page's "waiting on you" predicate is mirrored
  in `orca/src/waiting.ts`. `web/src/features/work/orca-waiting.test.ts` enforces that the two implementations stay
  identical.

## Verification

- **Before pushing web changes:** run `pnpm --dir web exec vitest related --run <files>`, `pnpm --dir web typecheck`,
  and `pnpm --dir web lint`.
- **Full checks (`make web-check`, `make web-e2e`).** `web-check` runs oxlint, knip, oxfmt, `tsc -b`, and vitest.
  `web-e2e` runs Playwright at desktop and phone viewports against a mocked preview and against a real embedded control
  plane (`web/tests/server.spec.ts` + `web/tests/server`; `web/tests/plugins*` for a plugin's page, after `npm ci` in
  `examples/plugins/hello/server`). UI PRs require desktop and phone screenshots from those
  scenarios in Verification.
