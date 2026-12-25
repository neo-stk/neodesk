# The NeoPBX link

NeoPBX is a self-hosted phone system (neo-stk/neopbx). NeoDesk and NeoPBX stay separate
products and neither needs the other. The link between them is built from generic parts on
both sides:

1. NeoPBX's lookup provider "NeoDesk" asks this console who a phone number belongs to. The
   answer lists the people with that phone number and their computers, each with a link that
   opens the remote session here. NeoPBX shows them on the phones, in its call log and in its
   web caller.
2. People here call a number from their own extension at NeoPBX (click to call).
3. A person whose extension rings sees a notice in the console with the caller, the people of
   this console with that number and their computers, each with Connect.
4. Sign-in: both products are OpenID Connect clients, so one identity provider signs people into
   both (below). NeoDesk is not an identity provider.

The code:

| Where | What |
|---|---|
| `neodesk-server/console/neopbx` | The settings, the client of NeoPBX's API, the people by phone number, NeoPBX's ringing calls |
| `neodesk-server/console/routes/neopbx` | The routes |
| `web-ui/src/lib/integrations/neopbx` | Settings › Integrations & mail › Notification channels, NeoPBX |
| `web-ui/src/lib/neopbx/IncomingCalls.svelte` | The incoming call notice |
| `web-ui/src/lib/neopbx/CallButton.svelte` | The call button beside a phone number |

## Routes and commands

| Route | Command | Permission |
|---|---|---|
| `GET /api/integrations/neopbx` | `neodesk neopbx show` | server.config |
| `PUT /api/integrations/neopbx` | `neodesk neopbx set` | server.config |
| `POST /api/integrations/neopbx/test` | `neodesk neopbx test` | server.config |
| `GET /api/integrations/neopbx/contacts` | `neodesk neopbx contacts` | device.view and user.view |
| `GET /api/integrations/neopbx/me` | `neodesk neopbx me` | a signed-in account |
| `POST /api/integrations/neopbx/call` | `neodesk neopbx call` | a signed-in account; an API token only with full access |
| `GET /api/integrations/neopbx/incoming` | `neodesk neopbx incoming` | a signed-in account |

Changing the settings writes the audit entry `neopbx_link_changed`, each call made through the
link `neopbx_call_started`.

## The settings

One row of the settings table (`neopbx_link`): whether the link is on, the NeoPBX console's
address, NeoPBX's API token, extension numbers set by hand per account, and whether accounts
without one find their extension by e-mail address (`match_email`, off by default). The token is sealed
with the integrations' key and bound to the address's host: it opens only for that host, another
scheme, host or port removes it, and the routes answer only whether one is stored (`token_set`).
Requests to NeoPBX go through the integrations' address guard and follow no redirect, so the token
never reaches another host.

The token at NeoPBX needs `extension.view` and `account.view` (to find a person's extension),
`call.control` (to call), `call.view` and `device.view` (to read the ringing calls and whose phones
ring) and `queue.view` (to see which agent a queue rings), in the departments of the people who use
the link. Without `device.view` only calls sent straight to an extension show, without `queue.view`
the calls of a queue don't.

## Who calls from which extension

A person calls from their extension and sees the calls that ring there. NeoPBX's token on the
link holds `call.control` and `call.view` for every department, so the extension NeoDesk gives
an account decides what that account may do at NeoPBX.

A person's extension is the one set for their account in `extensions`: under **Extensions** in the
NeoPBX sheet, or with `neodesk neopbx set --data '{"extensions":{"12":"201"}}'`, which replaces the
whole list. Only someone with server.config sets this list. The
console remembers an extension for five minutes; every save of the settings forgets them.

With `match_email` on (`neodesk neopbx set --match-email true`, or the box in the sheet), an
account without an entry gets the extension of the NeoPBX account with the same e-mail address,
but only when:

- exactly one enabled account of this console has that address, in any case, and
- the address did not take effect without its owner confirming it. When the console can't send
  mail, an admin's change of another account's address applies at once and the audit log says it
  was not confirmed; such an address doesn't match until its owner confirms a new one.

Switching it on trusts everyone who may set an account's address here: an admin with user.create
or user.edit can give an account any address, and on a console without mail it applies at once.
It also trusts the identity provider, because sign-in with OpenID Connect, SAML or a directory
copies the address from there. Someone who can do either can take over another person's
extension: call from it and see who calls them. Leave it off and set the extensions by hand
unless you trust all of them.

Changing the setting writes `neopbx_link_changed` with "e-mail matching on" or "off".

## The lookup

`GET /api/integrations/neopbx/contacts?number=+493023125700` (or `?q=` with 2 to 100
characters) answers at most 10 enabled accounts:

```json
{"success": true, "data": {"items": [{"id": "101", "kind": "person", "name": "Nora Vogel",
  "company": "", "email": "nora.vogel@vogel-bau.example", "phone": "+49 30 23125700",
  "open_url": "https://desk.example.com/users/101",
  "devices": [{"id": "481516234", "name": "VOGEL-LAPTOP", "online": true,
               "connect_url": "https://desk.example.com/remote/481516234"}]}], "total": 1}}
```

- An account's phone number matches when it is the same number in any spelling: with `+` and
  the country, with `00`, or without the country and with a leading `0` (at least six digits
  after it).
- An account's computers are the devices whose user is the account's user name or e-mail
  address, as far as the token's account may see them.
- Disabled accounts are left out.
- The links use the console's public address (`PANEL_PUBLIC_URL`), else the address the request
  came to. Opening one needs the person to be signed in here as usual; no credentials cross.

Set it up in NeoPBX: make a read-only API token here for an account with `device.view` and
`user.view`, then in NeoPBX open **Lookup providers**, add a provider from the template NeoDesk with this
console's address and the token, and test it with a number.

The lookup token only reads. Click to call refuses every API token without full access (403,
code `token_not_full`), so whoever holds the lookup token, such as an admin of NeoPBX, can't
start calls through this console.

## Phone numbers

A person's page (People, then the person) shows their phone number, and **Edit profile** changes it
(`PUT /api/users/{id}/profile`, `neodesk users set-profile 12 --phone "+49 30 23125700"`,
user.edit). Next to it is **Call** when the link is on, the signed-in person has an extension
(`/me`) and the number is one NeoPBX can be asked to call. The audit log says that a phone number
changed, not the number.

## Incoming calls

`GET /api/integrations/neopbx/incoming` answers the calls that ring at the person's phones now: the
ringing devices of a call, by the extension each belongs to, or the extension the call was sent to.
So a call to a ring group, a voice menu or a call flow shows too. A call that starts at the person's
own extension (click to call rings their phone first) does not.

The calls come from NeoPBX's events socket (`GET /ws/api-events`, opened with the link's token
through the same address guard). The console opens it when someone asks for their calls and closes
it two minutes after the last one asked. It reads the live state (`GET /api/call-control/state`) once
the socket is open, again when NeoPBX says it left events out, and every minute. Without the socket
(an older NeoPBX, a dropped connection) it reads that state at most every two seconds for everyone
and shares the answer. It tries the socket again after 5 seconds, then at growing intervals up to ten
minutes, and at once after a save of the settings.

Neither names the phones for a call that waits in a queue. While one waits, the console asks at most
every two seconds for the queues with ringing agents (`GET /api/queues`,
`GET /api/queues/{id}/live`) and matches their callers by number.

The web app asks once whether the link is on
for the person (`/me`) and then every three seconds while the tab is shown. The people of a call
come only for an account with `user.view` and `device.view`.

## Sign-in with one identity provider

Both consoles sign people in with OpenID Connect. Register two applications at the identity
provider, one per product, each with its own redirect address:

- NeoDesk: Settings › Sign-in › Single sign-on, with the callback this console shows there.
- NeoPBX: `https://<pbx address>/api/auth/oidc/callback`.

Map the same groups to roles on both sides. A person signs in to each console once; nothing is
shared between them but the identity provider.

## Tests

`console/routes/neopbx/routes_test.go` runs the routes against a fake NeoPBX (users, extensions,
the call route and the live state). NeoPBX's tests run its lookup provider against a fake of this
console's contacts route. A test with both real servers is open (neo-stk/neopbx#597).

## Not built yet

- Organization users that sign in only to the client have no phone number field. The members of an
  organization with an account here link to their page, which shows the number.
