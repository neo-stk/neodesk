# Companion protocol for quick support

What NeoDesk Companion sends to the console and what it gets
back. The client (neo-stk/neodesk-client, `src/onboard/support.rs` and
`src/onboard/caller.rs`) and this package keep to this file.

## Routes

All routes are on the console's address (`https://<console host>`), take
and answer JSON, and need no console session or CSRF token. Every route
but the redeem needs `Authorization: Bearer <session token>`; a token of a
session that ended, or none, gets `401 {"success":false,"error":"invalid_session"}`.
The feedback routes are the exception: they take the token for a day
after the end (below, "Feedback after the session").

| Route | Body | What it does |
|---|---|---|
| `POST /api/support/redeem` | `{code}` | Spends the support code; answers the session token, the supporter's name, how to reach the server and whether the app may offer to stay (below, "Keeping the app after the session"). |
| `POST /api/support/session/device` | `{device_id, uuid, hostname, platform, version}` | The device the app runs on. A refused device is `403 {"error":"device_refused","reason":...}` (docs/failure-reasons.md). |
| `POST /api/support/session/consent` | `{allowed, grants?}` | The person's answer in the quick support window. |
| `POST /api/support/session/password` | `{password}` | The one-time password for the supporter, kept in memory. |
| `GET /api/support/session` | none | The session's state; the app polls it every few seconds. |
| `POST /api/support/session/end` | `{}` | The app closed. |
| `POST /api/support/session/caller` | `{session, secret}` | Whether a connection that came without the password is a signed-in helper (below). |
| `GET /api/support/session/feedback` | none | The feedback form, and whether the session has an answer (below). |
| `POST /api/support/session/feedback` | `{answers}` | The person's answers to the feedback form (below). |

The helper's viewer has one route of its own here, with the console
session of a signed-in account: `POST /api/support/devices/{id}/caller`
(below, "What the helper's viewer learns").

## How the person sees who helps

The redeem answer's `company` is the console's product name from its
branding. An admin sets it freely, so it can read like any company or
address. The server's own name is the host of the console address the app
talks to: the host of the link it opened, or of the console it was set up
with. No answer of these routes carries a name that replaces it, and
branding never changes the console address in the links, the file names
and `console`. The app must show that host next to the company on every
screen of the session ("Link from desk.example.com"), never the company
alone. The page of the link (`/s/<code>`) shows the address the browser
loaded it from in its header, next to the company.

The answers about a caller (the four routes below that end in `/caller` and
that an app asks) are signed with the server's key when the request brings a
nonce: `docs/signed-answers.md`.

## The caller check (A271)

The person at the computer may accept a connection by click instead of
the one-time password only when the server vouches that the connection is
the browser viewer of a signed-in console helper. Every other connection
needs the password. The app never trusts what the connection says about
itself (its ID, its name); it asks the server.

### When the app asks

The app asks once per incoming connection, when all of these hold:

- the person allowed quick support (the session's status is `allowed`),
- the connection came through the relay (the device got signal's
  RequestRelay for it),
- its first login request has no password, and
- the console's address is HTTPS (A273). On a console reached over plain
  HTTP the app does not ask, and quick support takes only the one-time
  password.

`session` is the relay session's UUID: `RequestRelay.uuid` as signal sent
it to the device, which the device used to reach the relay. The caller
does not choose what the device sends here: it is the relay session the
device itself joined.

`secret` is the caller secret of the relay session (below, "The caller
secret"), which the controller put into its LoginRequest
(`nd_caller_secret`). The UUID travels in plain text, so it is not proof
on its own.

### What the server checks

The server vouches when all of these hold, else it refuses:

| Check | Refusal `reason` |
|---|---|
| The app's request came over HTTPS, as the console tells it from the connection or a trusted proxy (`TRUST_PROXY`, `X-Forwarded-Proto`) | `not_https` |
| The quick support session is `allowed` and names its device | `session_state` |
| The relay session runs, to the session's device, from the console's browser viewer (`panel-web-remote`), for a console account and a signed-in browser session of it | `session_not_open` |
| The request carries the session's caller secret (checked in constant time, before the claim, so a wrong guess doesn't spend the real caller's claim) | `no_secret`, `wrong_secret` |
| Both sides met on the relay at most 60 seconds ago | `too_late` |
| The server has not vouched for this relay session before | `already_used` |
| The account exists, is not disabled, has Connect to devices (`device.connect`) and the device is in its scope | `no_permission` |

Signal issues a relay ticket for the browser viewer only with the panel's
proof of the signed-in account, the relay pairs exactly two sides on one
ticket, and a used UUID is not issued again. So a relay session that
passes these checks is the helper's viewer and nothing else.

### Answers

The server vouches:

```
200
{"success":true,"vouched":true,"device_id":"523456781","session":"<the relay session's UUID>","helper":"Olga Operator","helper_avatar":"data:image/jpeg;base64,/9j/4AAQ..."}
```

`helper` is the helper's first and last name as the console knows them,
else their user name. `helper_avatar` is the helper account's console picture as
`data:image/png;base64,...` (a picture with see-through parts) or
`data:image/jpeg;base64,...`, scaled down to at most 96 by 96 pixels and
at most 48,000 bytes of text, the `data:` prefix included; the apps
refuse a longer one. It is left out when
the account has no picture or it can't be made that small (a WebP picture
among them, which the server does not decode). The audit log gets a `quick_support_caller` entry
about the helper before the answer goes out; when it can't be written the
answer is `500 {"error":"audit_failed"}` and nobody is vouched for.

The server does not vouch:

```
409
{"success":false,"error":"not_vouched","reason":"session_not_open"}
```

A refusal for `no_permission` writes a `quick_support_caller_refused`
entry about the account. A bad body is `400 {"error":"invalid_body"}`.

### What the app does with the answer

The app offers accepting by click only for a `200` whose `vouched` is
`true`, whose `device_id` is its own ID, whose `session` is the relay
session it asked about and whose `helper` is not empty. It shows the
person `helper` as the name and "From the NeoDesk web console" under it.

Anything else means no click: a `409`, a `404` (a server without this
route), a `401`, any other status, a body it can't read, an answer that
names another device or relay session, no answer within 5 seconds, or a
connection that did not come through the relay. The connection then
needs the password as before, and the connection manager window names
the caller unknown and offers only Decline.

A server without this route keeps working with the app: the helper
connects with the password the app handed over. A client without the
check keeps working with this server; the server only answers when asked.

### Trust

The answer comes over the channel the app already hands the one-time
password over: the console's address from the link, with certificate
checks. Over plain HTTP someone on the way could fake it, so neither side
uses it there (A273): the app does not ask, and the server answers
`not_https`.

## What the helper's viewer learns (A273)

The computer does not tell the viewer why it offers no Allow; the console
knows what it told the app. The viewer of a helper whose quick support
session runs on the device asks, after it sent its login without a
password, at 2, 5 and 10 seconds:

```
POST /api/support/devices/{id}/caller
{"session": "<the viewer's relay session UUID>"}

200
{"success": true, "state": "not_allowed_yet", "app_https": true}
```

The account needs Connect to devices and an open quick support session on
the device (`404 {"error": "no_session"}` otherwise). `app_https` is
whether the app's last request came over HTTPS; it is left out when the
console has not heard from the app since it started (the app polls every
few seconds). `state` is what the console told the app about this relay
session:

| `state` | The viewer |
|---|---|
| `vouched` | keeps waiting: the person sees Allow |
| `not_allowed_yet` | fails with `consent_not_allowed`: the person has not clicked Allow in the quick support window yet |
| `not_https` | fails with `consent_needs_https` |
| `refused` | keeps waiting (any other refusal; the person sees Decline) |
| `not_asked` | with `app_https` false: `consent_needs_https`; otherwise asks again, and at the last check fails with `consent_needs_update`: an app that never asks is too old to accept by click |

The texts are in `docs/failure-reasons.md`. The console keeps the states
in memory for 10 minutes.

## Feedback after the session

When a session the person allowed has ended, the app may ask the person
the console's feedback questions. An admin sets the form up in the
console (Settings, Quick support) and reads the answers there. Both
routes take the session token.

### When the token works

| The session | Feedback routes | The other routes |
|---|---|---|
| `allowed` | work | work |
| `ended` after it was `allowed`, at most 24 hours ago | work | `401 invalid_session` |
| `ended` after it was `allowed`, more than 24 hours ago | `401 invalid_session` | `401 invalid_session` |
| never `allowed`: `opened` or `asking`, `declined`, or `ended` before Allow | `409 {"success":false,"error":"wrong_state"}` (for 24 hours after the end, then `401`) | as before |

The routes count against the console's rate limits like the other app
routes. A call to them does not count as the app calling in: an open
session still needs its polls of `GET /api/support/session`.

### The form

```
GET /api/support/session/feedback

200
{"success":true,
 "form":{"questions":[
    {"id":"q1","kind":"rating","label":"How was the help?","required":true},
    {"id":"q2","kind":"text","label":"Anything else?","required":false,"long":true},
    {"id":"q3","kind":"choice","label":"Which part?","required":false,"options":["Mail","Printer"]},
    {"id":"q4","kind":"yesno","label":"Solved?","required":false}]},
 "given":false}

404
{"success":false,"error":"feedback_off"}
```

`404 feedback_off`: feedback is switched off or the form has no
questions. The app asks nothing then.

The questions come in the order the person sees them; there are at most
10. Each has:

| Field | |
|---|---|
| `id` | A short text, stable for the question: it stays through edits and moves, and an id never names another question later. |
| `kind` | `rating` (1 to 5 stars), `text`, `choice` (one of `options`) or `yesno`. |
| `label` | The question as the admin typed it, at most 200 characters. |
| `required` | Whether the person must answer it. |
| `long` | Only on `text`: a field of several lines instead of one. |
| `options` | Only on `choice`: 2 to 8 texts, each at most 200 characters, none twice. |

`given` is true when the session has an answer already; the app shows no
form then. The form is the form at the moment of the request; an admin
may change it between the GET and the POST.

### The answers

```
POST /api/support/session/feedback
{"answers":{"q1":5,"q2":"Thanks","q3":"Printer","q4":true}}

200
{"success":true}

400
{"success":false,"error":"invalid_answers"}

409
{"success":false,"error":"already_given"}
```

`answers` maps question ids to answers: a whole number from 1 to 5 for
`rating`, text of at most 2000 characters for `text`, one of the
`options` exactly for `choice`, `true` or `false` for `yesno`. A question
left out, `null`, a text of only spaces and an empty choice count as not
answered.

The server checks the answers against the form as it is when the POST
arrives. `400 invalid_answers` when an id is no question of the form, a
value is of the wrong type, a rating is outside 1 to 5, a choice is not
one of the options, a text is over 2000 characters, or a required
question is not answered. The app may read the form again and ask anew.
`404 feedback_off` when the form was switched off in between.

A session takes one answer: a second POST is `409 already_given`. The
console keeps each answer with the questions as they were asked, so a
later edit of the form does not change old answers, and with the
session's device ID and computer name, the helper, the person's name and
email from the session, when the session started and ended, and when the
answer came.

## Keeping the app after the session

After a session, the app may offer the person to keep NeoDesk on the
computer: NeoDesk Companion, installed with its service, which
enrolls the computer on this server. Whether it may is the console's
setting "Offer to install after quick support" (Settings, Quick support;
on unless an admin turned it off). The redeem answer says so:

```
POST /api/support/redeem
{"code":"K7Q2-M9XD"}

200
{"success":true,"session_token":"...","session":{...},"supporter":"Olga Operator",
 "company":"NeoDesk","server":{...},"console":"https://support.example.com",
 "receiver_offer":{"allowed":true,
                   "admission":"3f9c0d...<48 hex digits>",
                   "expires_at":"2026-11-28T14:05:00Z"}}
```

With the setting off, or when the console could not make an admission,
`receiver_offer` is `{"allowed":false,"admission":null,"expires_at":null}`
and the app offers nothing. The member keeps its name from before the
app became NeoDesk Companion: installed apps read it.

`admission` is a one-time secret that admits one computer on this server
without a join request, also in managed and locked enrollment mode, as a
single-use enrollment token without a folder would. It works for 24 hours
(`expires_at`, RFC 3339 in UTC) on the server that answered the redeem
and on no other; its first use spends it, whether it admitted the
computer or not. The server keeps only its SHA-256. In open mode the
server takes the computer anyway; the app may send the admission there
too.

The installed app sends it once, with its first registration:

```
POST /api/devices/register
{"device_id":"523456781","uuid":"...","hostname":"ANA-LAPTOP","platform":"windows",
 "version":"1.4.7","public_key":"...","admission":"3f9c0d..."}

200  {"status":"approved","device_id":"523456781","device_token":"...",...}
403  {"status":"rejected","device_id":"523456781","error":"admission_rejected",
      "message":"The admission of the quick support session is invalid, expired, or already used"}
```

A registration that carries an enrollment token (`token`) is admitted by
the token, and the admission is not looked at. A refused admission is not
queued for approval: the app tells the person the server did not take
the computer and keeps quick support as it was.

### The other fields of the registration

| Field | |
|---|---|
| `token` | An enrollment token (Devices, Add, Device tokens; the MSI's `TOKEN`): a token for one computer or a rollout token for many (below). In open, managed and locked mode a valid one admits the computer; it lands in the token's folder and organization, whose policies then apply. A wrong one is refused in managed and locked mode and changes nothing in open mode. |
| `group` | A folder (device group) by id or by name in any case (the MSI's `GROUP`), at most 128 bytes. It counts only when a valid `token` admits the computer, and a token with a folder of its own puts the computer there instead. An unknown group is ignored. |
| `admission` | The redeem answer's admission, above. |

### Rollout tokens

A rollout token (`kind: "rollout"` in `POST /api/tokens`, "For many
computers" in the console) admits computers until it expires, reaches
its limit (`max_uses`, 1 to 100000) or is revoked. Both the limit and the
expiry (`expires_in`, at most a year) are required. A token for one
computer is unchanged: it binds to the first computer that joins with it.

- Each computer that joins with a rollout token gets its own
  `device_token`, bound to it, as with a token for one computer. The
  rollout token is never bound to a computer and never works as a
  device's credential.
- Taking a place is atomic: of two registrations at once for the last
  place, one gets it. A computer that is already on the server takes no
  place when it registers again.
- Revoking it stops new joins and leaves the computers that joined alone.
- `rustdesk --deploy --token` takes places of it the same way.

In managed and locked mode a rollout token that admits no more computers
is refused in the shape of a refused enrollment token, with its own code:

```
403  {"status":"rejected","device_id":"523456781","error":"rollout_token_used_up",
      "message":"All the computers the rollout token allows have joined",...}
```

| `error` | |
|---|---|
| `rollout_token_expired` | Its expiry has passed. |
| `rollout_token_revoked` | An admin revoked it. |
| `rollout_token_used_up` | As many computers as its limit joined. |

In open mode it changes nothing, as any token that doesn't admit: the
server takes the computer without the token's folder and organization.

## The unattended caller check (A279)

An installed Companion lets a relayed caller in without someone at the
computer clicking Allow only when the server vouches for the caller and
the Companion's own copy of the rule agrees. The rule, its precedence and
the shared test vectors are in `policy/unattended` (the vectors are
`policy/unattended/testdata/rule-vectors.json`, which the client copies
unchanged); the wire contract is UNATTENDED-CONTRACT.md in the lead's
notes.

```
POST /api/nd/unattended/caller
Authorization: Bearer <device token>
X-Device-Id: <device id>
{"session": "<relay uuid>", "secret": "<caller secret>"}
```

The route is on the console and on the API port, like
`GET /api/nd/device-policy`. The device token must be live and bound to
the device the request names (`RequireDeviceToken`,
`RequireTokenDeviceMatch`): no token is `401`, another device's id is
`403 {"error":"Device ID mismatch"}`, and a banned or soft-deleted
device's token is `401 {"error":"Invalid or unbound access token"}`.
`session` is `RequestRelay.uuid` as signal sent it to the device; a bad
body is `400 {"error":"invalid_body"}`.

The server checks, in this order, and the first that fails refuses:

| Check | Refusal `reason` |
|---|---|
| The request came over HTTPS, as the console tells it from the connection or a trusted proxy (`TRUST_PROXY`, `X-Forwarded-Proto`) | `not_https` |
| The relay session runs and goes to the token's device | `session_not_open` |
| The request carries the session's caller secret, compared in constant time with the hash on the ticket, before the claim | `no_secret`, `wrong_secret` |
| Both sides met on the relay at most 60 seconds ago | `too_late` |
| Nobody asked about this relay session before; the claim is shared with the quick support check, so one session is vouched once whichever route asks | `already_used` |
| The relay ticket names an account: the console's browser viewer (`panel-web-remote`) with a console session (`via: console`), or a desktop app signed in with a client session token (`via: desktop`). A guest's bridge and a desktop app that isn't signed in name none | `no_account` |
| The account exists, is not disabled, its role has Connect to devices and it sees the device (device groups and grants) | `no_permission` |
| The rule allows it now, with the device's current organization policy (`connection.mode`, `security.allowed_operators`) and access policy | `ask_always`, `not_enabled`, `outside_schedule`, `operator_not_allowed` |

Signal names the account on the ticket on every path that makes one:
RequestRelay, and the device's own RelayResponse after a punch that falls
back to the relay, which carries the account that punch request named.
The account comes from the session's own request only: never from an
older pending entry of the same address, and never from the address a
device's RelayResponse names. A RelayResponse without an id counts for a
pending session only when it comes from that session's target; on a
relay node, central refuses a second ticket of the same UUID for another
account or console session.

### The caller secret

A relay UUID travels in plain text (RequestRelay to the device, the
device's RelayResponse, UDP from signal), and a relay node sees every
UUID it carries. So when signal issues a ticket that names an account, it
mints a one-time secret (32 random bytes, base64url) and keeps only its
SHA-256 on the ticket (in memory, in Valkey for a cluster, on central for
a relay node's ticket). The secret goes to the initiator only, in the
`nd_caller_secret` field (1001) of the RelayResponse signal sends it, and
only over a channel that is authenticated and encrypted: a TCP connection
or WebSocket that did the secure handshake with the server key, or the
console's bridge of a browser whose upgrade came over HTTPS (the bridge's proof
says so, as the console's TRUST_PROXY setting reads it). UDP, plain TCP
and plain WebSocket connections get none, and signal clears any value a device
put into its own RelayResponse. The secret goes to the connection the
request came on and to no other: the answer to a RequestRelay, or, for a
ticket the device's RelayResponse makes, the connection the pending
entry of the punch recorded; a connection that holds the address later
gets the answer without it. A guest's bridge names the account that made
the link but no console session, and its ticket gets no secret, so a
guest is never vouched for. A retry of an active ticket gets a new
secret, and only that one counts.

The controller copies the secret into its LoginRequest
(`nd_caller_secret`, 1001), which travels inside the encrypted peer
connection; the console's web viewer does (web-ui
`lib/remote/client`), and the desktop app's change is in hbb_common
(same field numbers). The device sends it on as `secret`. An older
controller sends none and gets the Allow prompt.

Vouched:

```
200
{"success":true,"vouched":true,"device_id":"523456781","session":"<relay uuid>",
 "helper":"Olga Operator","helper_username":"olga",
 "helper_avatar":"data:image/png;base64,...","via":"console"}
```

`helper` is the account's name as the console shows it (first and last
name, else the username), `helper_avatar` its picture, left out when it
has none, as in the quick support answer. Refused:

```
409
{"success":false,"error":"not_vouched","reason":"outside_schedule"}
```

A refusal by the rule (the last row of the table) comes after every check
of the account, so it also names the caller, for the prompt that asks the
person for Allow. It vouches for nobody:

```
409
{"success":false,"error":"not_vouched","reason":"outside_schedule",
 "confirmed":true,"device_id":"523456781","session":"<relay uuid>",
 "helper":"Olga Operator","helper_username":"olga","helper_avatar"?,
 "via":"console"}
```

The audit log, each entry about the account (`target_user_id`), with the
account as the actor when it still exists:

| Action | When | Details |
|---|---|---|
| `unattended_session_started` | Before the `200`; when it can't be written the answer is `500 {"error":"audit_failed"}` and nobody is vouched for | `Unattended session to device <id> started; helper=<name> (<username>); via=console\|desktop; relay_session=<uuid>` |
| `unattended_session_ended` | When the relay ends a vouched session | `Unattended session to device <id> ended; helper=...; started=<RFC 3339>; duration_s=<seconds>; relay_session=<uuid>` |
| `unattended_caller_refused` | A refusal once the relay session named an account (`too_late`, `already_used`, `no_permission` and the rule's reasons) | `Unattended session to device <id> refused; helper=...; reason=<reason>; relay_session=<uuid>` |

The end entry needs the relay and the console in one process: a session
the relay of another instance ends, or one that outlives a restart, gets
none.

The Companion lets the caller in without Allow only for a `200` whose
`vouched` is `true`, whose `device_id` is its own ID and whose `session`
is the relay session it asked about, when its own rule with
`helper_username` as the caller allows it too. Anything else, no answer
within 5 seconds included, means the Allow prompt as before.

## The name of a caller with the device password (#673)

A NeoDesk app that let a relayed caller in with the device's password
(the one the console stored and handed the browser viewer, or one typed)
can ask the server who it is, to name the person in its connection bar
instead of "Someone unknown":

```
POST /api/nd/session/caller
Authorization: Bearer <device token>
{"session": "<relay session uuid>", "secret": "<caller secret from the login>"}
```

The checks are those of the unattended caller check without the rule: a
live relay session to the token's device, opened less than a minute ago
by the browser viewer of a console session or NeoDesk Desktop signed in
to NeoDesk, the caller secret, an enabled account, HTTPS, and one claim
per relay session (shared with the other caller routes). The answer lets
nobody in; the caller is in already.

```
200 {"success": true, "confirmed": true, "device_id", "session",
     "helper": "Olga Operator", "helper_username": "e2e_operator",
     "helper_avatar"?, "via": "console" | "desktop"}
409 {"error": "not_confirmed", "reason": "not_https" | "session_not_open" |
     "no_secret" | "wrong_secret" | "too_late" | "already_used" | "no_account"}
```

On 409 the app keeps calling the caller unknown. No audit entry: the use
of the stored password is in the log already.

An app that is about to ask the person at the computer for Allow asks the
same question with `"prompt": true` in the body, when its rule can't let
the caller in without Allow (`ask_always`, unattended access off, outside
the schedule). The caller isn't in yet, so the account also needs Connect
to devices and has to see the device; otherwise the answer is `409` with
reason `no_permission`.

## Shell and file callers (A281 to A284)

NeoDesk's service-only package on a server without a desktop has nobody
at the computer to click Allow. It says what it is in its signed
heartbeat (`product_sku: "neodesk-headless"`, with `shell_user` and
`shell_root`), and asks this route about a relayed terminal or file
session without a password, with the same token rules and caller secret
as the unattended check above:

```
POST /api/nd/shell/caller
Authorization: Bearer <device token>
X-Device-Id: <device id>
{"session": "<relay uuid>", "secret": "<caller secret>", "kind": "terminal" | "files"}
```

Another `kind` is `400 {"error":"invalid_body"}`. The checks, in order:

| Check | Refusal `reason` |
|---|---|
| HTTPS, the live relay session to the token's device, the caller secret, the first 60 seconds, one claim (shared with the unattended and quick support checks), an account on the ticket | as for the unattended check |
| The device's last signed heartbeat names the service-only package, or a managed Mac proved that it asks at the login window (below) | `not_headless` |
| The organization's `security.shell_login` is not `device_password` (then the device asks its password) | `password_login` |
| A managed Mac: each of its organizations has `security.allow_shell_signed_out` | `signed_out_off` |
| terminal: `security.allow_shell` is not false; files: `features.allow_file_transfer` is not false | `shell_off`, `files_off` |
| The account exists, is not disabled, has Open a shell on devices (both kinds: files act with the shell account's rights) and sees the device | `no_permission` |
| The account's client features leave terminal (terminal) or file transfer (files) on | `feature_off` |
| The account is in the organization's and the device's allowed operators, where those have names | `operator_not_allowed` |
| The device has a shell user (the console's, else the one it was joined with) | `no_shell_user` |
| A managed Mac: the shell user is not root, or the Mac allows root | `root_not_allowed` |

A managed Mac at its login window sends `"signed_out": true` and asks
twice. The first question gets `409 {"error":"proof_required",
"challenge":"..."}` and claims nothing; the second one brings `challenge`
and `proof`, the signature of the Mac's background service
(docs/root-channel.md, "While nobody is signed in"). Without an approved
key of that service the reason is `no_approved_key`, for a wrong or late
proof `proof_invalid`; both leave the session unclaimed.

Session approval and the schedule don't apply: they are about a person
at the computer. Vouched:

```
200
{"success":true,"vouched":true,"device_id":"723456781","session":"<relay uuid>",
 "kind":"terminal","helper":"Ada Admin","helper_username":"ada","via":"console",
 "run_as":"ops"}
```

The device runs the shell as `run_as`, and does a file session in a
helper process that starts as `run_as` (its uid, gid and groups) before it
opens any path; a helper that can't start that way refuses the session and
never falls back to root. The device takes root only when it was joined to
take root. The server writes
`shell_session_started` (files: `headless_files_started`) before it
answers (a failed write is `500 audit_failed`), marks the connection
session with the kind and the account, and writes `shell_session_ended`
(`headless_files_ended`) with `duration_s` when the relay ends the
session. Every refusal with an account is `shell_caller_refused`.

The browser's bridge (`/ws/rendezvous`) goes by the same table when an
account without Connect to devices asks for files: the request goes on to
the device only when the server would vouch for it. A managed Mac counts as
at its login window while it is online and its background service said no
longer than seven minutes ago that nobody is signed in (`shell.signed_in` of
its requests, docs/root-channel.md of the client). It says so every five
minutes and at once when that changes. Without that word somebody is signed
in, and the request is refused. The Mac still looks itself and proves it when
the session opens.

The device gets the account the console set, and the organization's
settings, in the `shell` block of `GET /api/nd/device-policy`:

```
"shell": {"user": "deploy", "allowed": true, "login": "account", "files_allowed": true}
```

`user` is empty when the console set none; the device then keeps the one
it was joined with.
