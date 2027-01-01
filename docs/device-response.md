# Device response actions: the wire format

The same text is in the client repository at `docs/device-response.md`; a
change to one is a change to both.

The contract between the NeoDesk server and the NeoDesk client for the five
response actions: end running sessions, block new sessions,
lock the screen, message the user, isolate from the network. It also covers
the nudge over the signal connection. The server side is in
neo-stk/neodesk; the client side in neo-stk/hbb_common (the nudge
message) and neo-stk/neodesk-client. This file is the whole contract: a
client built from it alone must work with the server.

Version 8, 2026-12-30.

Words: "device" is the NeoDesk client on one
computer (Desktop, Companion with `companion=Y`, Headless). "Sealed answer"
is the heartbeat answer the server seals to the response key the device
signed (`neodesk_envelope`), as for `telemetry_commands` today. "Verified
heartbeat" is a heartbeat inside the device's signed `neodesk_envelope`.

## 1. Two kinds of action

| Kind | Actions | How it travels | How the result comes back |
|---|---|---|---|
| One-shot | end sessions, lock the screen, message the user | a typed command in `telemetry_commands` (section 3) | the command's result in the telemetry `results` (section 4) |
| Lasting | block new sessions, isolate from the network | the desired state `response_state` in every sealed answer (section 5) | `response_report` in every verified heartbeat (section 6) |

Lasting actions are a state with a revision, not commands: the device
applies the newest revision it gets, so "release isolation" works even when
the device missed the isolate and any number of changes in between. A
release is a revision with the state switched off.

## 2. Capabilities

A device lists what it can do in the `capabilities` of its verified
identity (the heartbeat field `capabilities`, as with `wazuh_agent_v1`). One
per action, so a platform that can't isolate can still lock:

| Capability | Means the device |
|---|---|
| `response_end_sessions_v1` | runs `response.end_sessions` (3.1) and reports a typed result |
| `response_lock_screen_v1` | runs `response.lock_screen` (3.2) |
| `response_message_v1` | runs `response.message` (3.3) |
| `response_block_sessions_v1` | applies `response_state.block_sessions` (5.1) |
| `response_isolate_v1` | applies `response_state.isolation` (5.2) |
| `heartbeat_nudge_v1` | takes the nudge (section 7) |

A device lists a capability only where it can carry it out with the rights
it runs with: isolation and screen lock need the privileged process
(the Windows service as SYSTEM, root on Linux and macOS). A build that lists
`response_isolate_v1` must implement every rule of 5.2, including the
roll-back. Desktops on Linux and macOS don't list
`response_block_sessions_v1`: the signed-in person owns what would enforce
it, so the server blocks on its side alone there (5.1). On a Mac the
Companion lists `response_lock_screen_v1` and `response_isolate_v1` for its
background service, which gets `response.lock_screen` and `response_state`
over its own channel and sends `response_report` there
(docs/root-channel.md); the app shows the message window (the system's
alert). NeoDesk Desktop on a Mac lists the message window only. On Linux a system
without nftables doesn't list `response_isolate_v1` (5.2). On a Linux desktop
the message window is zenity's, or kdialog's where zenity is missing, in
the signed-in person's session; a desktop with neither doesn't list
`response_message_v1`, and NeoDesk Headless never lists it. A Linux desktop
its server manages lists `response_lock_screen_v1` and `response_isolate_v1`
for its background service, as the Companion on a Mac does. Without that, it
lists the lock for the signed-in person's own session and no isolation.

What the server does for a device that lacks one:

- **End sessions** without `response_end_sessions_v1`: the server sends
  the legacy `disconnect` list (3.1, "Old clients"). Every NeoDesk and
  RustDesk client obeys it. Never refused for lack of the capability.
- **Block new sessions** without `response_block_sessions_v1`: the block
  is enforced on the server alone (the signal server brokers no session,
  the relay pairs none). The API answer and the console say
  `device_enforced: false`. An installed NeoDesk app takes no connection by IP
  address anyway, since it can't be encrypted. RustDesk, and NeoDesk Desktop
  when it isn't installed, still take one, and it isn't blocked.
- **Lock, message, isolate** without their capability: the request is
  refused at once with HTTP 409 and the code `capability_missing`, naming
  the capability. Nothing is queued.
- The server reads capabilities from the last verified identity. A
  background service (docs/root-channel.md) says for itself what it takes: an
  approved one whose last request brought a `response_report` takes the
  isolation and the lock, also while the app doesn't list them. A device
  whose capability disappears (downgrade) while a command waits gets the
  command withdrawn (result `withdrawn`, see 4.3).

## 3. One-shot commands

They are entries of `telemetry_commands` in the sealed answer, in the
existing shape:

```json
{"id": 4711, "command": "response.lock_screen", "args": { … }, "expires_at": "2026-12-07T10:15:00.000Z"}
```

`id` is the transport id the device reports the result under (section 4).
`args` is always an object with these common members, then the command's
own:

| Member | Type and limits |
|---|---|
| `v` | 1. Another number: refuse `invalid_command`. |
| `action_id` | 32 lower-case hex digits, random. The at-most-once key (3.4). |
| `device_id` | The device's NeoDesk id. Not its own: refuse `wrong_device`. |
| `key_fp` | The device's signing key fingerprint (3.5). Not its own: refuse `wrong_key`. |
| `issued_at` | RFC 3339 UTC with milliseconds, server time. |
| `expires_at` | Same format. Equals the command's `expires_at`. |
| `server_time` | Same format: the server's clock when it built this answer (3.4). |
| `it_name` | The name the device shows as the sender: the device's organization in NeoDesk, else the server's company name from its branding, else empty. Plain text, at most 64 characters, no control or format characters (Unicode categories Cc and Cf). The device shows "your IT" with it ("your IT (Example Ltd)"), or "your IT" alone when it is empty. Who did it is never sent; it is in the server's audit log. |

These commands come only from inside the sealed answer. The client already
keeps `telemetry_commands` in `SEALED_ONLY`; a plain answer's copy is
dropped, as today.

### 3.1 `response.end_sessions`

Ends every incoming session on the device: remote control, view only, file
transfer, terminal, port forward, camera, and the shell sessions of
Headless, also when they run in a session host process. Not the device's
own outgoing sessions (where it is the controller).

Own `args`: none in version 1. Expiry: 5 minutes after `issued_at`.

Result data (4.1): `ended` (integer, sessions ended), `kinds` (list of the
kinds ended: `remote`, `view`, `file`, `terminal`, `port_forward`,
`camera`, `shell`). `done` with `ended: 0` when there was nothing to end.

Old clients (without `response_end_sessions_v1`): the server stores the
`conns` list of each heartbeat (the client's own connection ids, `[i32]`,
which every client sends while it has connections, as often as every 3
seconds). For an end-sessions action it puts `"disconnect": [<those ids>]`
into the answer of the device's next heartbeat. For a device that signs its
heartbeats (the server has seen a verified heartbeat from it; every client
registers a key with the signal server, so a key alone doesn't say it),
only verified heartbeats count:
the server reads `conns` from them alone, sends `disconnect` only in the
answer to one, and only one of them finishes the action. For a client that
never signed, plain heartbeats count, and the result says `verified:
false`. The
client's existing handler (`sync.rs`, `rsp.remove("disconnect")`) ends them.
The server takes it as done when a later heartbeat no longer lists any of
those ids, and as failed (`still_connected`) when after 30 seconds one is
still listed. A device with an empty `conns` list is done at once
(`ended: 0`). A new client that lists the capability gets only the typed
command, never `disconnect`.

### 3.2 `response.lock_screen`

Locks every signed-in user's session on the device (Windows:
`LockWorkStation` in each interactive session; macOS: the login window for
the console user; Linux: `loginctl lock-sessions`, or the session's own
screen saver interface). Running sessions of NeoDesk are not ended by it.

Own `args`: none. Expiry: 5 minutes after `issued_at`.

Result data: `locked` (integer, sessions locked). Refused `no_user_session`
when nobody is signed in. Failed `lock_unconfirmed` when the device was told
to lock but no session reported whether it did (4.3).

### 3.3 `response.message`

Shows a window to the signed-in user with a title, a text and one button
("OK" in the device's language). The window stays on top until the user
presses the button, has no close button that would dismiss it without the
press, and names the sender as "your IT" with `it_name` (3). On Windows it
is the system's message box, shown from the service; its close button
counts as the press.

Own `args`:

| Member | Type and limits |
|---|---|
| `title` | 1 to 80 characters, plain text, no control or format characters (Unicode categories Cc and Cf, which hold the bidi overrides and zero-width characters). |
| `text` | 1 to 2000 characters, plain text; line breaks (`\n`) allowed, no other control and no format characters. No markup, no links made clickable. |
| `wait_seconds` | How long the window waits for the press, 60 to 86400; default 3600. |

Expiry (delivery): 60 minutes after `issued_at`. The server checks every
limit before queueing; the device checks again and refuses
`invalid_command` when one is broken.

The result comes in two steps:

1. When the window is shown: status `running` (4.2) with data
   `{"shown_at": "…"}`. The server keeps the command open for
   `wait_seconds` plus 5 minutes and doesn't hand it out again.
2. When the user presses the button: `done` with
   `{"shown_at": "…", "confirmed_at": "…"}`. When `wait_seconds` pass
   without the press, the device closes the window and reports status
   `timeout` with `{"shown_at": "…"}`.

Several users signed in: the window goes to the session on the physical
console first, else to the first active session; `confirmed_at` is that
user's press. Refused `no_user_session` when nobody is signed in.

### 3.4 At most once, expiry, replay

- The device keeps the `action_id`s it has run, with their `expires_at`,
  on disk next to its config (a few KiB, readable by the privileged
  process only), at least until `expires_at` plus 24 hours. A command whose
  `action_id` it has seen is not run again: the device repeats the result
  it gave the first time (or `running` while a message window is open).
  The server hands a command out again until it has a result (`pending`
  commands go into every sealed answer), so this is the normal case after a
  lost result, not an attack.
- Expiry: the server never hands out an expired command and ends it as
  `expired` (4.3). The device refuses `expired` when, by its own clock
  corrected with the answer's `server_time` (offset = `server_time` minus
  the device's clock when the answer arrived), `expires_at` has passed.
  The device's clock alone never decides.
- A sealed answer is opened only with the device's response key and its
  `sequence` must go up (the client checks this today), so an old answer
  can't be played back to it. The rules above hold even if one were.

### 3.5 The key fingerprint

`key_fp` is the SHA-256, in lower-case hex, of the ASCII text
`neodesk-response-key-v1:` followed by the standard base64 (with padding)
of the device's 32-byte Ed25519 public signing key, the key whose secret
half signs its heartbeats. The server computes it from the key it pinned
for the device. The server builds each command for the key pinned when the
action was made and puts it into a sealed answer only when the heartbeat
was signed by that same key; a device re-keyed since gets the action
withdrawn (`withdrawn`, reason `device_rekeyed`).

## 4. Results of one-shot commands

The device reports in the telemetry `results` of a verified heartbeat, as
for every telemetry command:

```json
{"id": 4711, "status": "ok", "result": {"v": 1, "action_id": "…", "outcome": "done", "code": "", "message": "", "data": {"locked": 1}}}
```

### 4.1 Outcomes

| `outcome` | `status` | When | `code` | `message` |
|---|---|---|---|---|
| `done` | `ok` | The action took effect. | empty | empty |
| `refused` | `rejected` | The device didn't try: a rule says no. | one of the list below | empty |
| `failed` | `error` | It tried and it didn't work. | one of the list below, or `failed` | a short text for the console: at most 200 characters, no paths with user names, no secrets, English |

### 4.2 Intermediate status

`running` (status `running`, `outcome` empty): only `response.message`
between showing and the press (3.3). The device must send a final result
later.

`timeout` (status `timeout`, `outcome` `failed`, `code` `not_confirmed`):
only `response.message` when nobody pressed the button in time.

### 4.3 Codes

Refusal codes (fixed list; anything else is read as `failed`):

| Code | Meaning |
|---|---|
| `invalid_command` | A member is missing, has the wrong type or breaks a limit, or `v` is unknown. |
| `wrong_device` | `device_id` isn't this device. |
| `wrong_key` | `key_fp` isn't this device's key. |
| `expired` | Past `expires_at` (3.4). |
| `unsupported_os` | This platform doesn't do it. |
| `not_elevated` | The process that got the command lacks the rights (and no privileged process could take it). |
| `no_user_session` | Lock or message with nobody signed in. |
| `device_policy` | A setting on the device forbids it (reserved; no such setting exists yet). |
| `busy` | Another command of the same kind is running (one message window at a time; a second message waits, see below). |

Failure codes: `failed` (anything else, with `message`), `still_connected`
(end sessions; server-made for old clients), `not_confirmed` (message
timeout), `lock_unconfirmed` (lock the screen, with `message`: the device
was told to lock, but no session reported its lock state).

`lock_unconfirmed` means the result is not known. The stored status and the
API keep `failed` with the code; the console shows "not known" with the
device's `message`, and the audit log has `status=not_known`. It is final
like every other result: nothing locks again because of it. A client that
doesn't send the code reports `failed`, which stays a failure.

A device that gets a second `response.message` while one window
is open queues it and shows it after the first is pressed; `busy` is only
for a queue of more than 5.

Server-made outcomes the device never sends: `expired` (no device fetched
it in time), `withdrawn` (the device lost the capability, was re-keyed,
deleted, moved to another organization, or the action was cancelled in the
console), `superseded` (lasting state only, 6.2).

## 5. Lasting state: `response_state`

A member of the sealed answer, added to the client's `SEALED_ONLY` list.
The server puts it into every sealed answer to a device that lists
`response_block_sessions_v1` or `response_isolate_v1`, also when nothing is
in force:

```json
"response_state": {
  "v": 1,
  "device_id": "123456789",
  "key_fp": "<64 hex digits>",
  "revision": 7,
  "server_time": "2026-12-07T10:00:03.120Z",
  "it_name": "Example Ltd",
  "block_sessions": {"since": "2026-12-07T09:58:00.000Z", "action_id": "…"},
  "isolation": {
    "since": "2026-12-07T10:00:00.000Z",
    "until": "2026-12-07T14:00:00.000Z",
    "action_id": "…",
    "allow": { "version": "<64 hex digits>", "entries": [ … ] }
  }
}
```

| Member | Type and limits |
|---|---|
| `v` | 1. Another number: the device ignores the whole object and keeps its state. |
| `device_id`, `key_fp` | As in 3. A mismatch: ignore the object, report `code: wrong_device` or `wrong_key` in 6. |
| `revision` | Integer ≥ 0, per device, goes up by one with every change of the block or the isolation (not of the allow list, 5.3). 0: nothing was ever set. |
| `server_time` | The server's clock for this answer (3.4). |
| `block_sessions` | `null` or the object: the block is in force since `since`. |
| `isolation` | `null` or the object: isolation is in force. `until` is `null` for no end. `allow` is `null` only for an isolation the server took from the device's report (6.1) before it could build a list: the device keeps the list it has in force. |
| `it_name` | As in 3. |
| `action_id` | The action that set this part, for the device's log. |

Rules for the device:

- **Newest wins.** It applies an object only when `revision` is higher than
  the revision it applied last (kept on disk with the state). An equal
  revision changes nothing but the allow list (5.3) and the time left
  (5.2). A lower one is ignored. A release is an object with the part set
  to `null` and a higher revision.
- **Nothing is inferred from silence**, with one exception: a device that
  has a lasting state in force and gets 3 sealed answers in a row, at least
  5 minutes apart from first to last, without `response_state` releases
  both parts and reports `released_by: server_silent`. The server no
  longer speaks this (downgraded), and nobody could release it otherwise.
  Only answers to heartbeats count, the answer to a paused heartbeat
  included (it carries `response_state` like any other); the answer to the
  Companion's update check and to any other route doesn't. A plain answer
  or one that doesn't open counts for nothing. The server never sends a
  sealed answer without `response_state` to a device that lists a lasting
  capability, or to an approved background service, because of an error of
  its own: when it can't read the
  state, the heartbeat answer fails (HTTP 503), which counts for nothing
  too. The allow list is stored with the isolation when it is issued, so
  the server sends that list when it can't build one later.
- **Pause is locked.** While a block or an isolation is in force the device
  refuses Pause (stop accepting connections), except from an administrator
  of the device (5.4): a paused device sends no verified heartbeats, which
  would roll an unconfirmed isolation back.
- **A re-key.** When the server pins a new key for the device (the same
  computer joined again), the lasting state goes on to the new key with its
  revision; open one-shot commands are withdrawn (3.5).
- **The state survives a restart.** The device keeps the applied revision,
  both parts and the allow list on disk (privileged process only) and
  re-applies them at start before it opens any network connection other
  than to the allow list.
- **Server settings are locked.** While a block or an isolation is in
  force the device refuses changes to its API, ID and relay servers
  (settings, import of a configuration, a policy), except from an
  administrator of the device (5.4). Such a change releases both parts
  first, with `released_by: local_admin`.

### 5.1 `block_sessions`

While in force the device refuses every new incoming session, direct or
relayed, with the reason "Blocked by your IT" shown to the caller. Running
sessions continue (ending them is 3.1). Outgoing sessions are not affected.

The server refuses too, whatever the client, with the reason
`sessions_blocked` (the punch hole carries the text "New sessions to this
computer are blocked by its administrator" in `other_failure`, the relay
request in `refuse_reason`): every interactive way onto the device that the
server takes part in. That is the signal server (punch hole over UDP, TCP
and WebSocket, relay requests, relay tickets, the LAN exchange), the agent
tools (screen, input, clipboard, terminal, files), both over the console's
own agent connection and the API's management channel, the telemetry
tools that browse or read files (the console's and the API's own route),
the console's remote relay (the viewer and agent sockets), CDAP (terminal,
desktop, files, video, audio) and Mesh (desktop, terminal, files, sharing,
TCP and UDP tunnels). A check that can't read the block refuses: the
signal server as blocked, the routes and sockets with a server error. It
does not cover fleet tasks, scripts, `exec`, service control, ending a
process and the response actions themselves: a blocked device must stay
repairable. A connection by IP address doesn't pass the server. An installed
NeoDesk app refuses every one, blocked or not, because it can't be encrypted;
on others only the device's own block (this section) stops it.
Remote targets (RDP, VNC and SSH by address) have no link to a device and
are not covered.

The block is the server's state. It doesn't wait for the device, and
nothing the device reports lifts it (6.1): only a person with the right
lifts it.

### 5.2 `isolation`

While in force the device's firewall drops every connection in and out
except the allow list (5.3) and these, which don't depend on the server:

- loopback;
- DHCP (UDP 67 and 68) and, on IPv6, the ICMPv6 types for neighbour
  discovery and router advertisements, so the address doesn't lapse;
- DNS (UDP and TCP 53) to the resolvers the system is configured with,
  and only to those addresses. The set follows the system at any time: when
  the resolvers change (a laptop on another network, a new DHCP lease), the
  device updates the rule, so it can still find the server;
- answers to connections the device itself opened to an allowed address.

Means: the platform's own (Windows Filtering Platform or Windows Firewall
rules in a group of NeoDesk's own, macOS `pf` with an anchor of NeoDesk's
own, Linux `nftables` with a table of NeoDesk's own; a Linux system
without nftables doesn't offer isolation). On Windows the isolation counts
only when its rules are in force in the active policy store, cover every
protocol, and cut the connections that were open before it; where firewall
rules can't do that, the device uses Windows Filtering Platform filters
that can. On Linux a unit ordered before `network-pre.target` loads the
saved rules at boot, so there is no open window before the service starts.
Removing isolation removes exactly what NeoDesk added. Traffic of virtual machines on a plain bridge
and of macvlan or ipvlan containers on the device doesn't pass the
device's own filter and isn't covered.
The rules survive a restart (5, "survives a restart"). While isolated the
device shows a persistent note "Isolated by your IT" with `it_name` and the
end time when there is one, and NeoDesk connects through the relay only
(no direct and no LAN sessions, which the rules would drop anyway).

Before applying, the device resolves every host name of the allow list. If
it can't resolve the NeoDesk server's own entries (`role` `api` and
`signal`) to at least one address each, it doesn't isolate and reports
`outcome: refused`, `code: server_unresolved`. Isolating without a way back
is never done.

**Release after the set time.** With `until` set, the device releases by
itself when the time left has passed: left = `until` minus `server_time`
of the newest answer, counted from when that answer arrived on the
device's monotonic clock. A newer answer resets the count. So the device's
wall clock doesn't decide while it runs, and a device that never hears
from the server again still releases on time. Across a restart the count
goes on on the wall clock from the saved end (the arrival plus the time
left, kept on disk with the state). Report `released_by: until`.

**Roll back unless confirmed.** After applying a revision that isolates,
the device needs one sealed answer from the NeoDesk server whose
`response_state` carries that revision or a higher one, within **10
minutes** (monotonic clock). That answer confirms the isolation: the
device notes it on disk with the revision, and from then on the isolation
holds whether or not the server answers later. When no such answer comes
within the 10 minutes, the device removes the isolation and reports
`released_by: server_unreachable`; it does not apply that revision again,
only a higher one (a person isolates again). A restart inside the window
starts the 10 minutes anew; a confirmed isolation stays confirmed across
restarts. A new revision that keeps the isolation in force (a block added
or lifted, a new allow list) keeps it confirmed, also when the list
changes.

Why: a wrong allow list that cuts the device off from the server never
gets confirmed, so it undoes itself within 10 minutes. A server that is
down for a while, or someone who can drop the traffic to it, must not
release a device that was isolated and confirmed. 10 minutes: a sealed
answer is due every minute in the window and a server restart takes one to
three minutes, so a normal restart doesn't undo an isolation, and a device
that a wrong rule cut off is back within 10 minutes.

Heartbeat pace: inside the unconfirmed window the device sends a verified
heartbeat at least every 60 seconds. After the confirmation it goes back to
its usual pace (a sealed heartbeat with telemetry every 60 to 90 seconds,
plus a nudge's).

The server shows "isolation may have rolled back" only for an isolation the
device never confirmed (no report of its revision with `isolated: true`)
whose last verified heartbeat is older than 10 minutes. A confirmed
isolation of a device that went silent shows as isolated, with its last
contact as for any device.

### 5.3 The allow list

```json
"allow": {
  "version": "<64 hex digits>",
  "entries": [
    {"role": "api",    "host": "desk.example.com", "ports": [{"port": 443,   "proto": "tcp"}]},
    {"role": "signal", "host": "desk.example.com", "ports": [{"port": 21116, "proto": "tcp"}, {"port": 21116, "proto": "udp"}, {"port": 21115, "proto": "tcp"}]},
    {"role": "relay",  "host": "relay1.example.com", "ports": [{"port": 21117, "proto": "tcp"}]},
    {"role": "wazuh_manager", "host": "wazuh.example.com", "ports": [{"port": 1514, "proto": "tcp"}]}
  ]
}
```

| Member | Type and limits |
|---|---|
| `version` | SHA-256 in lower-case hex of the entries as the server wrote them. Opaque to the device, which echoes it in 6. |
| `entries` | 1 to 64. |
| `role` | `api` (the HTTPS API the device posts its heartbeat to), `signal` (the ID server and its NAT test port; WebSocket ports when the server offers them), `relay` (each relay the server may hand the device, relay nodes included), `wazuh_manager` (the manager the device's Wazuh agent reports to). Unknown roles are applied like the others. |
| `host` | A DNS name (`[A-Za-z0-9.-]`, labels of 1 to 63, at most 253) or one IPv4 or IPv6 address without brackets. No ranges. |
| `ports` | 1 to 8 of `{"port": 1..65535, "proto": "tcp" or "udp"}`. |

The server builds it from its public endpoints as devices are configured
with them (the same values the console hands out in client configurations,
not the address a request came in on): its public API address, the ID
server address and ports it gives devices (with the NAT test and WebSocket
ports), every relay it may hand out (the configured
relays and the relay nodes), and for `wazuh_manager` the manager address
and port of the device's agent (from the install NeoDesk made, else from
the device's own `wazuh_agent` report). **The device adds its own
configuration on top**: the API, ID and relay servers it is configured
with, and the manager in its NeoDesk-managed Wazuh agent block, with the
same ports. So a list that lacks something still leaves the device able to
reach what it is configured to use. The `api` entry is the public API
address (the setting "Public API address", `PUBLIC_API_URL`, or the one
derived from the public host); behind a reverse proxy that setting names
the proxy's address. When the server can't name its public API and ID
server endpoints, it refuses to isolate (`server_address_unknown`) instead
of sending a list without them: a loopback or unspecified address,
`localhost`, and a name without a dot that no administrator set (an
internal Docker name, the built-in default) count as unknown. Any other
name or address counts as public, a dotted internal name or a private
address from the console's own API setting included: that setting names
the server for an isolated device as it stands.

The device resolves host names when it applies the list, again every 5
minutes and when the list changes, and allows every address the names
resolve to (A and AAAA). Addresses that a name no longer resolves to stay
allowed until the next isolation, so a DNS change can't cut the device off
in the middle.

**Refreshed when it changes:** the server computes the list for each
sealed answer and keeps the last one with the isolation; a release
clears it. When its relays, its addresses or the device's manager
change, `version` changes while `revision` stays; the device applies the
new list in place and reports the new `version`. The server shows the
device's reported `version` next to the current one ("allow list out of
date" while they differ).

### 5.4 Release on the device

An administrator of the device (root on Linux and macOS, an elevated
administrator on Windows) can release a block and an isolation locally
with a command of the client (the client worker names the exact form).
The device asks no server for it, removes what NeoDesk added, records the
release in its state and in the device audit file (an event of its own),
and reports
`released_by: local_admin` when it reaches the server again. The same goes
for a change of its servers by such an administrator (5). Uninstalling the
client removes the rules as well. Nobody without those rights can release:
the command refuses a process that isn't elevated.

## 6. What the device reports: `response_report`

A member of every verified heartbeat (inside the signed envelope, next to
`capabilities`) from a device that lists `response_block_sessions_v1` or
`response_isolate_v1`. Counted only from the verified envelope.

```json
"response_report": {
  "v": 1,
  "revision": 7,
  "outcome": "done",
  "code": "",
  "message": "",
  "blocked": true,
  "blocked_since": "2026-12-07T09:58:01.400Z",
  "isolated": true,
  "isolated_since": "2026-12-07T10:00:04.010Z",
  "isolated_until": "2026-12-07T14:00:00.000Z",
  "allow_version": "<64 hex digits>",
  "confirmed": true,
  "released_by": ""
}
```

| Member | Meaning |
|---|---|
| `revision` | The newest revision the device applied (or refused): the one `outcome` is about. 0 before any. |
| `outcome`, `code`, `message` | As in 4.1, for applying that revision: `done`, `refused` (codes of 4.3 plus `server_unresolved`, `firewall_unavailable`), `failed`. A revision that both blocks and isolates is one outcome: `done` only when both parts took effect; when the block took effect and the isolation didn't, the device keeps the block, reports `failed` with the isolation's code, and `blocked: true`, `isolated: false`. |
| `blocked`, `blocked_since` | Whether the device's own block is in force, and since when (device clock). |
| `isolated`, `isolated_since`, `isolated_until` | Whether isolation is in force; since when; when it ends by itself (device clock, converted from 5.2's count), empty for no end. |
| `allow_version` | The allow list `version` in force, empty when not isolated. |
| `released_by` | Why the last release didn't come from a revision: `until` (the set time passed), `server_unreachable` (the isolation was never confirmed, 5.2), `server_silent` (5, three answers without a state), `local_admin` (an administrator of the device, 5.4), or empty. Cleared when a higher revision is applied. |
| `confirmed` | Whether the isolation in force was confirmed by a sealed answer (5.2). `false` inside the 10-minute window and when not isolated. |

Times are RFC 3339 UTC with milliseconds.

### 6.1 How the server reads it

- The action that set a revision is done, refused or failed by the report
  of that revision. For an isolation, `done` means the report says
  `isolated: true` with that revision.
- `released_by` ends an isolation on the server too: it shows as released,
  with the reason, and the audit entry and event say so ("released on the
  device by an administrator", "released by the device: never
  confirmed"). It never ends the server's block of new sessions (5.1):
  that stays in force, and the console shows that the device no longer
  enforces it, until a person lifts it.
- A report with a higher `revision` than the server has (after a restore of
  the server, or a device deleted and added again) moves the server's
  revision above the report's, so the device applies the server's next
  change. A block or an isolation the device reports and the server lacks
  is added, marked as found on the device, with a fresh `action_id`; it is
  shown, audited and releasable like any other. Nothing the server has is
  taken away: a part the device dropped without `released_by` stays in
  force on the server.
- The server keeps the report with the time of the heartbeat it came in.
  Every verified heartbeat replaces it.

### 6.2 Superseded

When a device reports a revision higher than an action's revision without
having reported that action's own revision, the action ends `superseded`:
it was overtaken before the device got it (an isolate and its release while
the device was offline). An action whose block or isolation is still in
force on the server isn't overtaken (a report above the server's revision,
6.1): it stays open and settles by the device's report of the server's
current revision.

## 7. The nudge

Commands travel in the sealed answer, and a device seals a heartbeat only
every 60 to 90 seconds unless it has something to report. The nudge asks it
to send one now.

### 7.1 The message

A new member of `RendezvousMessage` in `rendezvous.proto` (hbb_common and
the server's copy), in NeoDesk's number range:

```proto
// Asks the device to send a sealed heartbeat now. Carries nothing: what
// the device should do comes only in the sealed answer.
message NdHeartbeatNow {}

message RendezvousMessage {
  oneof union {
    …
    NdHeartbeatNow nd_heartbeat_now = 1001;
  }
}
```

The server sends it over the transport the device registered on (UDP, TCP
or WebSocket), as it sends `PunchHole` today, only to a device that lists
`heartbeat_nudge_v1`. A client without the member reads a message with an
empty union and drops it (`handle_resp` matches `_ => {}`), so older
clients are not disturbed even if one reaches them.

### 7.2 What the device does

On `nd_heartbeat_now` from the ID server it is registered with (UDP: from
that server's address; TCP and WebSocket: on its own connection), the
device sends a verified heartbeat (sealed, with telemetry and its results)
at once instead of waiting for the next due one. It runs the commands of
the answer, and reports their results in the next heartbeat, which it sends
as soon as a result is ready (as it does today for fleet results), not at
the telemetry pace.

Limits on the device: at most one nudged heartbeat per 5 seconds. A nudge
inside that window is remembered and answered when the window ends, so a
burst costs at most one extra heartbeat per 5 seconds. Nudges never change
anything else.

### 7.3 What the server does

The server nudges when it queues a one-shot command or changes a lasting
state for the device, and when the console asks for a refresh of the
device's response state. At most one nudge per device per 2 seconds;
further ones in that window are folded into one sent at its end. In a
cluster, the pod that holds the device's transport sends it (the event goes
to every pod, as for device approval today).

### 7.4 Why a forged nudge is harmless

The nudge carries no command, no id, nothing secret. Anyone who can forge
one makes the device send one extra sealed heartbeat to its own server, at
most one per 5 seconds. Everything the device does comes from the sealed
answer, which only the server can make.

### 7.5 Target

From the click in the console to the device's result: under 10 seconds for
a device that is online on the signal server. The parts: nudge (well under
a second), the heartbeat and its answer (one round trip), the action, the
result heartbeat (sent when the result is ready). A device without the
nudge gets the command with its next sealed heartbeat (up to 90 seconds),
or within 3 seconds while it has a session open and seals its heartbeats.

## 8. Old clients and old servers

| Side | What happens |
|---|---|
| Old client, new server | Lists none of the capabilities: lock, message and isolate are refused in the console (`capability_missing`), block is server-only (`device_enforced: false`), end sessions uses `disconnect` (3.1), no nudge is sent. |
| New client, old server | The server never sends `response.*` commands, `response_state` or the nudge, and ignores `response_report` and the new capabilities. The client changes nothing: with no `response_state` ever received it has no lasting state, so the "silent server" rule (5) never fires. |
| New client, server downgraded while a state is in force | The "silent server" rule releases it after 3 sealed answers without `response_state`; `until` holds as well. |
| Client loses a capability (downgrade) | The server withdraws waiting commands of that kind (`withdrawn`); a lasting state stays on the server, which shows it as not enforced by the device. |
| Unknown command name | A client that doesn't know a `response.*` command answers it `unsupported` (existing telemetry behaviour); the server ends the action `refused` with `unsupported_os`. It shouldn't happen, since the server checks the capability first. |

## 9. What the device must never do

- Run a `response.*` command or apply `response_state` from a plain answer,
  or from an answer over a plain-HTTP API address that wasn't sealed.
- Take any part of an action from the nudge.
- Put the message text or any of the action's members into a log line
  above debug level. The device's audit file (part E) may record
  that an action ran, with its `action_id` and outcome.
- Isolate without a way back: every isolation it applies is undone unless
  a sealed answer confirms it within 10 minutes (5.2).
- Release a confirmed isolation because the server is unreachable. Only a
  higher revision, `until`, the silent-server rule or an administrator of
  the device (5.4) release it.
