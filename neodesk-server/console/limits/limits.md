# The console's rate limiters

Every limiter counts in fixed windows per key, in memory. A request is
refused with 429 when its count in the window is above the maximum. All
answers a limiter counted carry `RateLimit-Policy`, `RateLimit-Limit`,
`RateLimit-Remaining` and `RateLimit-Reset`; a refused one also
`Retry-After`. When several limiters count one request, the client sees
the headers of the last one.

`W` is `RATE_LIMIT_WINDOW_MS` (default 60000). "Address" is the client's
address under `TRUST_PROXY`, else the `X-Forwarded-For` header as sent,
else `unknown`. "User" is the id of the signed-in user. A "signed-in
read" is a GET or HEAD with a session.

## Limiters of the console port

| `Set` field | Node name | Window | Maximum (variable, default) | Key | Skips | 429 text |
|---|---|---|---|---|---|---|
| `API` | `apiLimiter` | `W` | `RATE_LIMIT_MAX`, 100 | address | signed-in reads, GET and HEAD of poll paths and of paths below `/api/dashboard/` and `/api/panel/`, GET and HEAD of settings read paths and profile pictures, `POST /api/desktop/layout` | Too many requests. Please try again later. |
| `SessionRead` | `sessionReadLimiter` | `W` | `PANEL_READ_RATE_LIMIT_MAX`, 600 | `session-read:<user>` | everything that is not a signed-in read | Too many requests. Please slow down. |
| `Widget` | `widgetLimiter` | 60 s | `WIDGET_RATE_LIMIT_MAX`, 600 | address | signed-in reads | Too many widget requests. Please slow down. |
| `PanelRead` | `panelReadLimiter` | `W` | `PANEL_READ_RATE_LIMIT_MAX`, 600 | `panel-read:<user>`, signed out the address | everything that is not a GET or HEAD | Too many panel read requests. Please slow down. |
| `TelemetryKey` | `telemetryKeyLimiter` (Go only) | `W` | 600, or `RATE_LIMIT_MAX` when it is higher | address | everything but `GET /api/telemetry/key` | Too many requests. Please try again later. |
| `Sealed` | `sealedLimiter` (Go only) | `W` | 600, or `RATE_LIMIT_MAX` when it is higher | address | nothing | Too many requests. Please try again later. |
| `PanelPreference` | `panelPreferenceLimiter` | 60 s | `PANEL_PREFERENCE_RATE_LIMIT_MAX`, 30 | `pref:<user>`, signed out the address | nothing | Too many layout save requests. Please slow down. |
| `ViewerPage` | `rdClientPageLimiter` | 60 s | `VIEWER_PAGE_RATE_LIMIT_MAX` (or the old `RDCLIENT_PAGE_RATE_LIMIT_MAX`), 120 | address | nothing | Too many remote page requests. Please slow down. |
| `Login` | `loginLimiter` | `W` | `LOGIN_RATE_LIMIT_MAX`, 5 | address | nothing | Too many login attempts. Please try again in a minute. |
| `TOTPVerify` | `totpVerifyLimiter` | `W` | `LOGIN_RATE_LIMIT_MAX`, 5 | address | nothing | Too many verification attempts. Please try again in a minute. |
| `PasswordChange` | `passwordChangeLimiter` | 5 min | 3, fixed | `password:<user>`, signed out the address | nothing | Too many password change attempts. Please try again later. |
| `Upload` | `uploadLimiter` | 60 s | `UPLOAD_RATE_LIMIT_MAX`, 30 | address | nothing | Too many upload requests. Please try again later. |
| `FileAccess` | `fileAccessLimiter` | 60 s | `FILE_ACCESS_RATE_LIMIT_MAX`, 120 | address | nothing | Too many file requests. Please try again later. |
| `Register` | `registerLimiter` | 60 s | `ND_REGISTER_RATE_LIMIT_MAX`, 20 | address | nothing | Too many registration requests. Please slow down. |
| `Invitation` | `invitationLimiter` (Go only) | 15 min | 20, fixed | address | nothing | Too many invitation requests. Please try again later. |
| `recordings` | `recordingLimiter` (Go only) | 60 s | 240, fixed | device token or recording, and address | everything but `POST /api/record` with a bearer token and `PUT /api/recordings/{id}/upload/{pos}` | Too many requests. Please try again later. |
| `recordings` | `recordingAddressLimiter` (Go only) | 60 s | 6000, fixed | address | everything but `POST /api/record` with a bearer token and `PUT /api/recordings/{id}/upload/{pos}` | Too many requests. Please try again later. |

Every 429 body is `{"success":false,"error":"<text>"}`, with
`"code":"recording_busy"` for a recording upload.

A variable that is not a number, or zero, gives the default. Text after
the digits is ignored (`7.9` and `7abc` are 7). A negative maximum refuses
every request.

## In front of every route: `Set.AppLevel()`

A recording upload passes the two `recordings` limiters first: the apps'
(`POST /api/record`) and the browser viewer's
(`PUT /api/recordings/{id}/upload/{pos}`). With the right to its recording it
passes none of those below; without it, it counts against them like any other
request. The right is a live device token for the apps' uploads. For the
viewer's it is the session of the account the recording is of, or the upload
token of a guest link's recording. It is looked up after the two have counted.
An upload that came through the client API port was counted there
(`wanRecordingLimiter`, `wanRecordingAddressLimiter`) and isn't counted again.
One in an envelope counts here before it is opened and not against `Sealed`, but
for one without a live token.

Node mounted these in `server.js` (step 11 of the pipeline) with
`app.use(path, limiter)`: the path itself and everything below it, in any
letter case. A request passes them in this order. Each limiter counts a
request once, also when the request is under two of its mounts or meets
the limiter again on its route. The first limiter that refuses ends the
request.

| Order | Mounted at | Limiter |
|---|---|---|
| 1 | `/api/` | `SessionRead` |
| 2 | each poll path (below) | `Widget` |
| 3 | each settings read path (below) | `PanelRead` |
| 4 | `/api/panel`, `/api/dashboard` | `Widget` |
| 5 | `/api/desktop/layout` | `PanelPreference` |
| 6 | `/api/telemetry/key` | `TelemetryKey` |
| 7 | `/api/` | `API` |

An API request in an envelope (`X-NeoDesk-Envelope: 1`) passes `Sealed`
before it is opened, and these limiters after it, as its sender's.

Poll paths: `/api/stats`, `/api/server/status`, `/api/server/bandwidth`,
`/api/devices`, `/api/audit/conn`, `/api/dashboard/client-config`,
`/api/dashboard/activity`, `/api/registrations/count`,
`/api/network/targets`, `/api/tickets/stats`, `/api/cdap/devices`,
`/api/users`, `/api/audit-log`, `/api/system/info`,
`/api/docker/containers`, `/api/settings/restart-status`,
`/api/folders`, `/api/tags`,
`/api/device-groups`, `/api/nd/notifications`.

Settings read paths: `/api/settings/` followed by `audit`, `info`,
`restart/pending`, `device-scope`, `connection-mode`, `public-endpoints`,
`branding`, `appearance`, `branding/backgrounds`, `branding/export`,
`branding/profiles`, `themes`, `fonts`, `fonts/local`, `backup/stats`,
`updates/channel`, `updates/last-result`, `updates/server-binary/status`,
`backup/retention`, `enrollment`, `client-sessions`, `ldap`, `oidc`,
`email/smtp`.

What that adds up to:

- A signed-in person's GET or HEAD below `/api`: `SessionRead` only, plus
  `PanelRead` on the settings read paths and `PanelPreference` on
  `/api/desktop/layout`.
- Anything else below `/api` (writes, and everything without a session):
  `API` per address, unless `API` skips it. Requests at or below a poll
  path, `/api/panel` or `/api/dashboard` also count against `Widget`.
- The mounts match below the path too, the skips of `API` only the exact
  path: `GET /api/devices/7` without a session counts against `Widget`
  and `API`, `GET /api/devices` against `Widget` alone.
- Paths below two read paths count once against `PanelRead`:
  `/api/settings/branding/backgrounds`, `/branding/export`,
  `/branding/profiles` and `/api/settings/fonts/local`. Writes below a
  read path do not count against it.
- `GET /api/dashboard/<anything>` without a session counts against
  `Widget`.
- The mounts match in any letter case, the path lists of the skips do
  not: `GET /API/devices` counts against `Widget` and `API`. The skips
  read the path as sent: `GET /api//devices` counts against `API`.

## On routes: `Limiter.Middleware`

Paths are as written in the Node route file; the tickets and file
transfer routers are mounted below a prefix. "First" means the limiter
runs before the sign-in check, so requests without a session count too.

| Limiter | Routes (Node file) | Position |
|---|---|---|
| `Login` | `POST /api/auth/login` (`auth.routes.js`) | first |
| `TOTPVerify` | `POST /api/auth/totp/verify` (`auth.routes.js`) | first |
| `PasswordChange` | `POST /api/auth/password` (`auth.routes.js`) | after the sign-in check |
| `PanelRead` | `GET /api/users/avatars`, `GET /api/users/:id/avatar` (`avatars.routes.js`) | after the sign-in check |
| `ViewerPage` | `GET /api/remote/login-info`, `/api/remote/guest-info`, `/api/remote/desk`, `/api/remote/viewer/:deviceId`, `/remote-cdap/:deviceId`, `/remote-desktop/:deviceId` (`remote.routes.js`) | first |
| `ViewerPage` | `GET /api/guest/access-links/validate`, `GET /api/guest/access-links/peers`, `POST /api/guest/mesh/devices/:id/desktop` (`guest.routes.js`) | first |
| `ViewerPage` | `POST /api/mesh/devices/:id/desktop`, `GET /api/mesh/share/validate` (`meshcentral.routes.js`) | first |
| `Upload` | `POST /transfer` (`fileTransfer.routes.js`), `POST /api/panel/languages/:code/fix` (`languages.routes.js`) | first |
| `Upload` | `POST /`, `DELETE /:id`, `POST /:id/comments`, `POST /:id/attachments` (`tickets.routes.js`) | first |
| `Upload` | `PUT /api/users/me/avatar` (Go console only) | after the sign-in check |
| `FileAccess` | `GET /transfers/:id/download` (`fileTransfer.routes.js`), `GET /api/panel/languages`, `GET /api/panel/languages/:code/missing` (`languages.routes.js`) | first |
| `FileAccess` | `GET /:id/attachments`, `GET /attachments/:aid` (`tickets.routes.js`), `GET /downloads/generic-agent/:tag/:name` (`phase4_5.routes.js`) | first |
| `API` | `GET /api/logs/recent`, `GET /api/database/stats` (`system.routes.js`). `Set.AppLevel()` has counted them against `API` already, so the route does not count them again | first |

These routes pass `Set.AppLevel()` before, so `POST /api/auth/login`
counts against `API` and `Login`, and the client sees the headers of
`Login`.

## The client API port: `WANStack`

All count in windows of 60 s. `wanDeviceLimiter` and
`wanAddressBookLimiter` count per device and address, `wanAuditLimiter`
too for a post that names a device, the others per address (`unknown`
without one).

A request names a device when its path is `/api/heartbeat`, `/api/sysinfo`,
`/api/sysinfo_ver` or `/api/audit/conn`, `/api/audit/file`,
`/api/audit/alarm` and its JSON body has a device ID (`id`, else
`uuid`), or when it carries a bearer token (`Authorization: Bearer ...`).
Sign-in and enrollment paths (`/api/login`, `/api/logout`,
`/api/login-options`, `/api/oidc/*`, `/api/auth/oidc/callback`,
`/api/devices/register*`, `/api/devices/deploy`, `/api/pairing/*`,
`/api/nd/register-*`, `/api/device-password/answer`) name none.

| Name | Maximum | Applies to | 429 body |
|---|---|---|---|
| `wanGlobalLimiter` | 60 | every request to a listed path that names no device, but `GET /api/oidc/auth-query`, `GET /api/telemetry/key` and the update files of Companions and NeoDesk Headless | `{"error":"Too many requests"}` |
| `wanAddressCeiling` | 6000 | every request that names a device, all devices of the address together | `{"error":"Too many requests"}` |
| `wanDeviceLimiter` | 60 | every request that names a device, per device and address, but the address book entry API | `{"error":"Too many requests"}` |
| `wanAddressBookLimiter` | 600 | the address book entry API (`/api/ab/settings`, `/api/ab/shared/profiles`, `/api/ab/peers` and the paths with a book's GUID) with a bearer token, per device and address: the apps send one request per entry or tag they change | `{"error":"Too many requests"}` |
| `wanCompanionUpdateLimiter` | 3000 | `GET /api/companion-update/...` (an update's manifest, signature and package) or `GET /api/headless-update/...`, that names no device, both together per address and outside the 60: installed Companions name no device there, and those behind one office address check at about the same time after start-up | `{"error":"Too many requests"}` |
| `wanTelemetryKeyLimiter` | 600 | `GET /api/telemetry/key` that names no device, per address and outside the 60: without the server's key an app seals nothing | `{"error":"Too many requests"}` |
| `wanRecordingLimiter` | 240 | `POST /api/record` with a bearer token, per token and address. With a live device token the upload counts against this and the next limiter only | `{"success":false,"error":"Too many requests","code":"recording_busy"}` |
| `wanRecordingAddressLimiter` | 6000 | the same uploads, all computers of the address together | `{"success":false,"error":"Too many requests","code":"recording_busy"}` |
| `wanSignInPollLimiter` | 180 | `GET /api/oidc/auth-query`, which the desktop app asks every second during a browser sign-in | `{"error":"Too many requests"}` |
| `wanAuditLimiter` | 20 | POST below `/api/audit/`, per device and address when it names a device | `{"error":"Audit rate limit exceeded"}` |
| `wanLoginLimiter` | 5 | `/api/login`, `/api/logout` | `{"error":"Too many requests, please try again later"}` |

They run in this order, after the path list (a 404 or 405 is not counted)
and before the JSON rule and the body limit. The body of a heartbeat,
sysinfo call or audit post is read before them, to find the device; a body that is too
large or broken names no device and is answered after them as before.

The server's API port serves the update files itself, outside `WANStack`
(`listen.UpdateFiles`). There every request for them counts against a
`wanCompanionUpdateLimiter` of that port, also one with a bearer token.

A request with `X-NeoDesk-Envelope: 1` may have its path's limit times 4/3 plus
4096 bytes, so its content still has the path's own limit.

A heartbeat with an envelope (`neodesk_envelope`) may have 700,000 bytes,
which carries the 512,000 bytes of telemetry and results the server takes;
one without has 8192. Of a longer one the first 8192 bytes name the device,
and the rest is read after the limiters. At most 32 of these are in memory at
once, 8 of one address; one more gets 503 `{"error":"Too many large requests"}`.

A recording upload (`POST /api/record`) needs a live device token before its
body is read. At most 128,000,000 bytes of these are in memory at once,
64,000,000 of one address and 32,000,000 of one device. The client API port,
the API port and the console's port share this room, also with the browser
viewer's uploads, where a recording counts like a device. One more waits up to
15 seconds for room and then gets 503
`{"success":false,"error":"Too many large requests","code":"recording_busy"}`
with `Retry-After`, a piece of the viewer's 503
`{"success":false,"error":"<text>"}`.

An upload in an envelope has 5,337,430 bytes at most, which carry 4,000,000 of
the recording: opening one takes several times that in memory. Once it has
arrived it waits up to 10 seconds for a turn (`Openings`), and then gets the
same 503. Four are opened at once, three of one address and one of one device. The turn
ends when the piece is open, before it is stored.
