# NeoDesk console (web-ui)

The web console's frontend: Svelte 5 (runes), SvelteKit 3 as a single-page
app (adapter-static, `ssr = false`), Vite 8, TypeScript (strict). The Go
server (`neodesk-server`) carries the build in its binary and serves it
with the JSON API.

The app lives at the root: its pages have the console's addresses
(`/devices`, `/settings?tab=auth`). The build writes `routes.json` next to
`index.html` (`vite-plugins/routes.ts`), and the server answers an address
no page has with 404. `ND_UI_BASE=/path` builds it for another base.

## Commands

Dependencies live in a Docker volume, not on the host. From the repo root:

```sh
# install (once, or after package.json changes)
docker run --rm -v "$PWD/web-ui:/w" -v nd-webui-nm:/w/node_modules -w /w node:22-bookworm npx -y npm@11.6.2 ci
# any script
docker run --rm -v "$PWD/web-ui:/w" -v nd-webui-nm:/w/node_modules -w /w node:22-bookworm npm run <script>
```

Scripts: `build`, `check` (svelte-check, fails on warnings), `check:fast`
(the same check with TypeScript 7 and a cache in `.svelte-kit`,
experimental), `lint` (ESLint and Prettier), `format`, `test` (Vitest),
`e2e` (Playwright), `dev` (Vite on :5173, proxies the API and the server's
own addresses to the Go server's console on :5000; set
`ND_BACKEND=http://host.docker.internal:5000` in a container).
`check:fast` is for local work; CI runs the full `check`.

## Layout

```
src/
  app.html               loads /console-boot.js (theme, language, a11y before paint)
  routes/
    +layout.ts           ssr = false, trailingSlash = 'never'
    +layout.svelte       global CSS
    (console)/           pages behind sign-in, inside the shell
    (public)/            login, portal, downloads (no session)
  lib/
    api/                 client.ts (request, api, ApiError) and one file per area
    i18n/                i18n.svelte.ts (t, tf, plural, switchLanguage), format.ts (dates, numbers)
    state/               shared state as .svelte.ts modules with $state
    shell/               the console in the kit's frame (Console.svelte), its search, bell and menu data
    brand/               brand.css: NeoDesk's fonts, chart series and logo colours for the kit's tokens
    util/                pure helpers (icons.ts, links.ts)
    kit-host.ts          setupNeoDeskKit(): what NeoDesk hands the kit
  kit/                   the shared UI kit, a git submodule (see below)
```

Imports inside the app use `#lib/...` with the file extension
(`#lib/api/client.ts`, `#lib/ui/Button.svelte`). There is no barrel file.

## The shared UI kit

The components (`#lib/ui/...`), the styles (`#lib/styles/...`), the i18n
runtime and formats, and the console's frame (rail, entry list, top bars,
the phone layout, search, the bell, the account menu, Help) are
neo-stk/ui, which NeoPBX uses too. It is the git submodule `web-ui/kit`,
pinned to a commit. The `imports` map in `package.json` sends the import
paths into it, so they read as before; `node kit/scripts/imports.mjs`
says when the map misses a kit file, and `--write` fixes it.

- A component, token or frame change goes into neo-stk/ui first, with
  its test and playground page. Then a pull request here moves the
  submodule (Dependabot opens one each day the kit has changed).
- A checkout without the submodule gets it at the first `npm run dev`,
  build or test; if it can't, the error says what to run:
  `git submodule update --init web-ui/kit`.
- Never run `npm install` inside `kit/`: the kit uses this app's packages.
- To try a kit branch here: `git -C kit fetch origin <branch>` and
  `git -C kit checkout FETCH_HEAD`, then `git submodule update kit` to go
  back to the pinned commit.
- NeoDesk's data goes in through `src/lib/kit-host.ts` (setupKit) and the
  props and snippets `shell/Console.svelte` hands the kit's `Frame`.
  Components only NeoDesk has live with their feature: `devices/OsIcon`,
  `devices/Platform`, `devices-area/ConnectionDiagram`,
  `remote/terminal/Terminal`, `settings/SettingsPage`.

## Rules

These come from the owner's design rules (IMPLEMENT-PROMPT-UI.md,
.ui-rework/GUIDE.md) and the rewrite brief. They are checked by lint,
svelte-check, the unit tests and the e2e suite.

Svelte:

- Runes only: `$state`, `$derived`, `$effect`, `$props`, `$bindable`.
  No `export let`, no stores. Shared state is a class with `$state`
  fields in a `.svelte.ts` module.
- `$effect` only for talking to the outside (DOM APIs, timers, sockets).
  Derive values with `$derived`.
- Event attributes (`onclick`), snippets (`{#snippet}` / `{@render}`),
  never `on:click` or slots.

Text:

- No visible string literals in markup; lint rejects them. Use `t('key')`
  for existing keys, `tf('key', 'English fallback')` for keys added since
  the last container restart. New keys go to all 26 languages in
  `neodesk-server/console/static/files/lang`; German says du
  (`console/i18n` TestGermanSaysDu checks it). The kit's keys are listed in
  `kit/src/lib/kit/strings.json`, and `tests/unit/kit/kit-boundary.test.ts`
  fails when one is missing in a language.
- Everything from users or devices is text: `{value}`, never `{@html}`
  (lint rejects it). Icons are `<Icon name="...">`.

Styles:

- Tokens only (`var(--text)`, `var(--space-3)`, the kit's `styles/tokens.css`),
  no new colours or sizes. The look is the kit's ("Flat": one primary
  button per view, everything else a text button, notices without boxes).
- No `!important`. No `style="..."` attributes in markup; only computed
  geometry, as `style:width={px}`.
- Logical properties (`margin-inline-start`, `inset-inline-end`,
  `text-align: start`) so right-to-left works.
- `:global()` only to style a child component's root or markup a snippet
  passed in, and scoped under the component's own class.
- Motion 150 ms or less (`var(--motion)`), none under reduced motion
  (the token is 0 then).

Components (the kit's `src/lib/ui/`, see above):

- Every control has an accessible name. Icon-only buttons are
  `IconButton` with a `label`, only for close, row menu, copy, chevron.
- Popups (menus, dropdowns) register with `openPopup()` from
  `ui/popups.svelte.ts`: only one is open at a time.
- Focus: Escape closes the top dialog, sheet or menu and focus goes back
  to what opened it.
- A component's tests are in the kit. A page's tests here test what the
  page does with them. A test must fail when the behaviour it covers is
  broken; check that before relying on it.

API:

- One file per area in `lib/api/` with typed functions and valibot
  schemas for responses (`api(schema, path, opts)`). Keep request and
  response shapes as the server has them.
- The client adds the CSRF token to writes, retries reads, and turns 401
  into a sign-in redirect and 403 into a plain sentence.

Permissions:

- `can('device.ban')` from `state/session.svelte.ts` hides what would fail.
  The server checks every request; never use `can()` to widen anything.

Storage:

- `readPref`/`writePref` from `util/storage.ts` for per-browser
  preferences only. The kit's keys start with `neodesk_`
  (`neodesk_accessibility`, which /console-boot.js reads too). Never
  tokens or secrets.
