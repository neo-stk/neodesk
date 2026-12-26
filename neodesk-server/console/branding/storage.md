# Where the branding lives

## Two stores, one set of fields

The branding is kept in two stores, which the server does not copy into
each other:

| | Console appearance (this package) | Client branding (the server) |
|---|---|---|
| What it is | How the web console, its mails and its public pages look: name, description, logos, icon, theme, colours, wallpapers, sign-in page, custom CSS | What the NeoDesk apps show: company name, phone, e-mail, website, accent colour, support contact, a logo, an app icon, colours |
| Storage | table `branding_config` (one row per setting), profiles in `branding_profiles` | keys `branding_company_name`, `branding_phone`, `branding_email`, `branding_website`, `branding_accent_color`, `branding_support_contact`, `branding_colors`, `branding_logo`, `branding_icon`, `branding_revision` in `server_config` |
| Written by | `SaveBranding`, `ResetBranding` (Node: `services/brandingService.js`) | `POST /api/branding` of the Go API (`handleSaveBranding` in `api/branding_handlers.go`) |
| Read by | the console and its pages, `/css/branding.css`, the mails, `/api/nd/server-info` (name) | `GET /api/branding` of the Go API, enrollment, pairing, the heartbeat of RustDesk clients |
| Revision | `Service.Revision()`, a hash of the rows in effect | `branding_revision`, written at every save and at a switch of the mode |

Settings, Branding is the one place a hoster edits both, in custom mode.
Each field exists once on that page, and a field both stores have writes
to both. The browser does that: the tab's one Save sends the appearance
to `POST /api/settings/branding` and then the client part to
`POST /api/client-branding` (`AppearanceForm` in
`web-ui/src/lib/settings/appearance-form.svelte.ts`).

| Field | Console appearance | Client branding |
|---|---|---|
| Product name | `app_name` | `company_name` |
| Short description | `app_description` | |
| Logo for light backgrounds | `logo_type`, `logo_url` and the other logo settings | `logo`, when the picked file is PNG, JPEG or WebP of at most 512 KiB |
| Logo for dark backgrounds | `logo_dark_url` | |
| Square icon | `icon_url` | `icon`, when the picked file is a PNG of at most 512 KiB |
| Logo for mails | `mail_logo_url` | |
| Accent colour | `colors.accent_blue` | `accent_color` |
| Phone, e-mail, website, support contact | | `phone`, `email`, `website`, `support_contact` |
| Footer text | `footer_text` | |

- The name and the accent go to the client branding when they change on
  the page. A save of other fields leaves the client's own values alone,
  so a server that had given its clients another name than its console
  keeps it until the name is saved again; the page says so under the
  name and the accent while they differ.
- A new logo goes to the clients too when it fits the client branding's
  limits (`brandingMaxLogoBytes` and `allowedLogoMimes` in
  `api/branding_handlers.go`). Otherwise the clients keep their logo and
  the row says so. There is no other way left to set the clients' logo.
  When the logo was a picture and is none any more (NeoDesk's own, a
  text, an icon or SVG code again), the save removes the clients' logo
  too (`clear_logo`).
- The square icon works the same way, with the client branding's own
  limit: a PNG of at most 512 KiB (`validateBrandingIcon`, which checks
  the file's PNG signature too, not only the type the caller names).
  Remove picture and Save remove it from the client branding as well
  (`clear_icon`). The clients get it in `GET /api/branding`, enrollment
  and pairing as `"icon": {"mime": "image/png", "data_base64": "..."}`,
  left out when there is none and in NeoDesk mode. There is no URL form.
- The other colours of the console stay on the Appearance tab. The
  accent colour applies in every theme, not only with the custom one
  (`brandAccentCSS`), and the palettes `/console-boot.js` sends carry it.
  The light and the dark theme each show it in a shade that reads as
  text there (`readableAccent`): the stored colour when it has 4.5:1 on
  the theme's second surface, else the nearest darker shade on the light
  theme and the nearest lighter one on the dark theme, with black or
  white text on it. The custom theme shows the stored colours as they
  are, and the settings page reports their contrast for that theme only
  (`SettingsReadability`).
- A write past the settings page, such as `POST /api/branding` of the API
  or a restored backup, changes one store only.

The three pictures next to the logo are settings of the console
appearance, uploads stored as the logo is
(`POST /api/settings/branding/upload-logo?for=<setting>`, see Files):

| Setting | Types | Used by |
|---|---|---|
| `logo_dark_url` | the logo's | the console's menu, the sign-in page and the remote pages while the page is dark; without one the logo |
| `icon_url` | PNG, SVG | `/branding/favicon.svg`, which every page names as its icon; without one `favicon_svg`, then the NeoDesk mark |
| `mail_logo_url` | PNG, JPEG, GIF | `MailLogo`, the logo in the head of every mail; without one the uploaded logo |

A PNG icon of at most 512 KiB is the NeoDesk apps' app icon too
(`icon` of the client branding, see above); an SVG or a larger PNG is the
console's only, and the row says the clients keep their icon.

## The branding mode

A server is in one of two modes (package `brandmode`):

| Mode | What is shown |
|---|---|
| `neodesk`, the default | NeoDesk's name, logo and colours everywhere. What the hoster stored stays stored and is not applied. |
| `custom` | What the hoster stored. A field left empty is the NeoDesk default of that field. Every mail and every page a customer sees carries the "Powered by NeoDesk" badge. |

The mode is the row `branding_mode` of `server_config`. It lives there,
and not in `branding_config`, because `server_config` is the one table
both sides read: the API server answers `GET /api/branding` without the
console, also on a server whose console is switched off, and the console
works on the server's database and reads `server_config` in many places.
Only the console writes it (`Service.SetMode`), from the mode control of
Settings, Branding: `branding_mode` next to the settings in
`POST /api/settings/branding`. A save of the settings never changes the
mode, and neither does a save of the client branding.

Who obeys it:

- Console appearance: `Service.GetBranding` returns the settings in
  effect, which every page, stylesheet and mail reads. In NeoDesk mode
  they are `DefaultBranding()`. `Service.StoredBranding` returns what is
  stored, for the settings page, the export and a backup.
- Client branding: `loadBrandingConfig` in `api/branding_handlers.go`
  returns `defaultBrandingConfig()` in NeoDesk mode, with revision "0",
  which tells a NeoDesk app there is nothing of the server's own to
  apply. `GET /api/branding/stored` (admin) returns what is stored.
  The answer names the mode (`mode`) and says whether a NeoDesk app
  must show the badge (`powered_by`, the server's decision). The same
  object goes out with enrollment and pairing. Its ETag is made of the
  revision, the mode and the badge, because the last two can change
  without a save of the client branding; a custom server whose client
  branding was never saved sends revision "1", so a client does not take
  it for a server without branding.
- The mail footer's contact falls back to the client branding's company,
  e-mail and website only in custom mode (`mail.Service.Contact`).

Two settings are no part of a brand and apply in both modes: `theme_mode`
(light, dark and "as the visitor's system" are all NeoDesk's palettes)
and `appearance_schema_version`. The custom theme is the hoster's
colours: while it is the stored theme, NeoDesk mode shows the system
theme, and the Appearance tab offers only the other three there.

A server gets its mode at the first load after the upgrade
(`Service.loadMode`): `custom` when its stored branding differs from the
defaults in anything that is part of a brand, in either store (a name, a
logo, a colour, a contact, a switched-off "powered by" line), `neodesk`
otherwise. So nothing looks different after the upgrade, except that a
custom server that had switched the "powered by" line off shows it again. A
server whose console never ran has no row; the API server then decides the
same way from the client branding alone, at every read.

Nothing guesses from the name "NeoDesk" any more whether a server is
branded. A stock RustDesk client gets `display-name` in custom mode
whenever a product name is stored.

### The badge and its gate

In custom mode every mail and every page a customer sees carries the
"Powered by NeoDesk" badge; in NeoDesk mode none does
(`Service.PoweredBy`). Whether a server may hide it is decided in one
place, package `gate` (`gate.HidePoweredBy`), which answers no for every
server today.

`show_powered_by` and `agent_show_powered_by` are the two stored switches from
before the mode. They switch the line "Powered by NeoDesk" with the
version on the sign-in page and in the console's menu, and the same
line on the public download page. Their rows and values stay. In NeoDesk
mode the line is NeoDesk's own and on, as on a server that never touched
the switches. In custom mode, while the gate is closed, both are treated
as on, and `SaveBranding` drops an attempt to turn one off. The settings
in effect (`GetBranding`) hold that answer instead of the stored value,
and routes send it; the browser never decides. On a server that may hide
the badge the stored switches count again, for the line and for the
badge. The bootstrap carries the gate's answer as
`branding.can_hide_powered_by`, so the settings page can show the switches on
a server that may use them, and `/console-boot.js` carries `powered_by`,
the answer for the badge.

## `branding_config`

`key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at` (text
`YYYY-MM-DD HH:MM:SS` on SQLite, `TIMESTAMPTZ` on PostgreSQL). Created by
`store.Migrate`. Not shared with the signal server.

- One row per setting that was ever saved. A missing row means the
  default. `ResetBranding` deletes every row.
- Every value is text. `colors` is a JSON object of the colours that were
  given, `login_slides` a JSON list of cleaned slides.
- `appearance_schema_version` is written as "2" by every save.
- Rows whose key is no setting are ignored when loading. (A row named
  like something every JavaScript object has, such as `constructor`,
  becomes a key of the settings object. No save writes such a row.)
- Saves are one transaction: `INSERT ... ON CONFLICT(key) DO UPDATE`,
  with `updated_at` set to the database's current time.
- On a SQLite file from before 3.0 the table has no `updated_at` column
  and cannot get one (BUGS D17). Loading works there, the revision is the
  current time, and every save fails.

## The cache and the revision

`LoadBranding` reads all rows over the defaults and the mode, and keeps
the stored settings and the settings in effect until the next load. It runs at start and at the end of every `SaveBranding`
and `ResetBranding`. `GetBranding` never reads the database.

The cache is the one copy every route reads; every write of the
settings goes through this service and reloads it. Rows written into
`branding_config` past the service show at the next write or start. The
restore of a full backup is such a writer (BUGS BR14), as it was in Node.

While the Node console still runs behind the Go one, it keeps its own
cache, filled once at its start. The routes it still answers that read
the branding (`GET /api/remote/login-info`, `guest-info`) show the
settings of that moment until the remote routes move (BUGS BR17).

The revision is:

| State | Revision |
|---|---|
| before the first load | `0` |
| rows exist (Node) | `MAX(updated_at)` as text, with everything but letters, digits, `.`, `_`, `-` removed. SQLite: `2026-11-10010551`. PostgreSQL: the time as JavaScript prints a date, `TueNov102026010551GMT0000CoordinatedUniversalTime` |
| no rows, no readable time, or the load failed | the current time in milliseconds, base 36 |

The Go console's revision is eight hex digits of a hash of the rows in
effect (`modeRevision`): all rows in custom mode, only the rows that apply
in every mode in NeoDesk mode.

On PostgreSQL the Node text depends on the time zone of the process, as it did
in Node. For zones other than UTC Node printed the zone's long English
name ("Central European Standard Time"); Go has no such names, so
`Options.ZoneName` can supply one and the zone's abbreviation is used
otherwise. The revision is only compared for change, never parsed.

## `branding_profiles`

`id, name UNIQUE, description, data, is_active, created_at, updated_at`.
`data` is the JSON of a theme: what `ExportPreset` returns when the
profile is made from the current settings, or `{version: "1.0", type:
"neodesk-theme", branding: ...}` when the caller sends settings.
`is_active` is 1 for the profile applied last.

The list is sorted by name: without regard to ASCII case on SQLite, by
the collation of the database on PostgreSQL.

## Files

| What | Where (Node) | Option |
|---|---|---|
| Logo, dark logo, icon, mail logo and background pictures: `logo-<16 hex><ext>` (2 MB), `bg-<16 hex><ext>` (8 MB) | `<DATA_DIR>/uploads`, served as `/uploads/` | `UploadsDir` |
| Installed fonts: `<name>/font.css`, `<name>/<name>-<weight>.woff2` or `<name>/<name>.ttf`, `<name>/meta.json` for uploads | `<console>/public/fonts`, served as `/fonts/` | `FontsDir` |
| An uploaded font before it is installed: `font-upload-<ms>.ttf` or `.woff2` | `<console>/data/tmp` | `TempDir` |
| Optional list of more font families for the search | `<console>/data/google-fonts-cache.json` | `FontCacheFile` |
| Built-in themes | `<console>/themes/*.json` | `ThemesDir` |
| Built-in palettes | `<console>/config/theme-palettes.json` | `PalettesFile` |
| Default favicon | `<console>/public/favicon.svg` | `FaviconFile` |

An uploaded picture stays until something removes it: a new logo
replaces the old file of its setting unless that is in use elsewhere
(`RemovePreviousPicture`), Delete in
the background library removes a background nothing uses
(`DeleteBackground`), and Reset with "also delete uploaded pictures"
removes every logo and background no saved profile uses
(`RemoveUnusedPictures`). A picture is in use when the stored settings or
a saved profile name `/uploads/<name>` anywhere (`PicturesInUse`).

`<console>` is the folder of the Node console (`web-nodejs`). Fonts and
the temporary folder sit in the program's folder, not in the data
folder; an install that replaces the program folder on update loses its
fonts (BUGS BR8).
