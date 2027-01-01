# Hybrid encryption

How NeoDesk combines X25519 with ML-KEM-768, so traffic recorded today stays closed to someone who can break X25519 later. It covers remote sessions and the signal channel ([#729](https://github.com/neo-stk/neodesk/issues/729)), packets sealed for a device ([#730](https://github.com/neo-stk/neodesk/issues/730)) and heartbeats and API requests ([#731](https://github.com/neo-stk/neodesk/issues/731)). The server (`neodesk-server/crypto/hybrid`), the apps (hbb_common `src/hybrid.rs`) and the web viewer (`web-ui/src/lib/remote/client/hybrid.ts`) keep to this text. `neodesk-server/crypto/hybrid/testdata/hybrid_vectors.json` holds values for every layout below and one whole message of each kind; the copies in the other repositories are the same bytes.

Every signature here is Ed25519. Someone who can forge one while a connection is made is out of scope until [#733](https://github.com/neo-stk/neodesk/issues/733).

## The key exchange

X-Wing, draft-connolly-cfrg-xwing-kem-10, which HPKE calls MLKEM768-X25519:

    secret = SHA3-256(ss_mlkem || ss_x25519 || ct_x25519 || pk_x25519 || 5c 2e 2f 2f 5e 5c)

| | Bytes | |
|---|---|---|
| Public key | 1216 | ML-KEM-768 encapsulation key (1184), X25519 key (32) |
| Ciphertext | 1120 | ML-KEM-768 ciphertext (1088), X25519 key (32) |
| Secret | 32 | |

The X25519 key in it is never one that another version or purpose uses. Refused, each with an error: any other length, an ML-KEM key with a coefficient out of range (FIPS 203, 7.2), and an X25519 result of 32 zero bytes, which the draft allows.

A changed ciphertext is no error. It gives another secret, so the data sealed under it doesn't open. Whoever finds that closes the connection or drops the message. Nobody tries again with a lower version.

## Frames, keys and signatures

A *frame* of a label and parts is the length of the label, the label, and then for each part its length and the part. Lengths are 32 bits little-endian. Numbers are 8 bytes little-endian (`u64`) or 4 (`u32`), IDs and other text are UTF-8, everything else is the raw bytes, never base64 or hex. In JSON, base64 is the standard alphabet with padding.

- A **key** is BLAKE2b-256, keyed with the secret, over a frame.
- A **signature** is Ed25519 over a frame, 64 bytes, detached.
- A **box** is XSalsa20-Poly1305 (`crypto_secretbox`, tag first) under a key. Where the text gives no nonce it is 24 zero bytes: the key comes from a new ciphertext each time and seals one message.

No two uses have the same label.

## Sessions and the signal channel: version 2

New protobuf fields, in NeoDesk's own range:

| Message | Field |
|---|---|
| `IdPk`, `KxParams` | `bytes nd_kem_pk = 1001` |
| `PublicKey`, `KeyExchange` | `bytes nd_kem_ct = 1001` |

`kx_version`, `version` and everything else keep the values and rules of version 1. RustDesk owns those numbers, and whatever it calls 2 one day must not be taken for this. So neither side reads version 2 from a number:

- A peer **offers** 2 when its signed message has an `nd_kem_pk` of 1216 bytes, else what its `kx_version` says, at most 1. An `nd_kem_pk` of another length ends the connection.
- A connection **runs** 2 when the initiator sent an `nd_kem_ct`, else what it picked, at most 1. Without encryption it runs 0.

A NeoDesk app reports the newest version it speaks in the `kx_version` of its sealed heartbeat, and there version 2 is the number 2.

The minimum an admin sets (**Oldest key exchange**, `min_kx_version`) is compared with these two and with nothing else, in the server, the apps and the viewer. It is 0 by default. Minimum 1 keeps doing what it does today; 2 is new:

| Connection | Minimum 1 | Minimum 2 |
|---|---|---|
| Session between two computers, direct or relayed | both sides refuse version 0 | both refuse 0 and 1 |
| Session with a RustDesk app | from RustDesk 1.5.0 on | refused |
| Session without encryption: direct IP access, or a controller that has no key for the device | refused, it runs 0. An installed NeoDesk app refuses it at minimum 0 too | refused |
| Session of the web viewer | the viewer refuses a device that offers 0 | refuses 0 and 1 |
| App to ID server over TCP, with the exchange | the server refuses requests over version 0, the app refuses nothing | the server refuses 0 and 1, the app refuses nothing |
| App to ID server over WebSocket, with the exchange | let in, it runs 2 | let in |
| App to ID server without the exchange: plain TCP or WebSocket, UDP | let in | let in |
| The console's own connection to the ID server for the viewer | let in | let in |
| Heartbeats and API requests | nothing changes | the app takes format 2 only, the server still opens format 1, which old apps need to get their update |
| RDP, VNC, MeshCentral and CDAP devices | nothing changes | nothing changes |

An app never refuses the ID server for its version, so a server put back to an older one stays reachable. Sessions and heartbeats are strict at 2, so before that step back the admin sets the minimum to 1 and waits until the computers have reported. The console says so next to the setting, and the documentation too.

The exchange:

1. The responder (the device in a session, the server on the signal channel) makes a new key pair for the connection and puts the public key into `nd_kem_pk` of the message it signs. It keeps sending everything version 1 needs.
2. An initiator that knows version 2 and finds an `nd_kem_pk` checks the signature as in version 1, makes the ciphertext and sends it as `nd_kem_ct`. It leaves `asymmetric_value`, `symmetric_value`, `kx_version`, `keys` and `version` empty.
3. The responder looks at `nd_kem_ct` first. With it, the other fields must be empty and the length must be 1120, or the connection ends. Without it, the rules of versions 0 and 1 apply, and then the minimum.

The two keys, one per direction:

| Label | Parts |
|---|---|
| `neodesk kx2 initiator` | signed bytes, `nd_kem_ct`, `u32` 2 |
| `neodesk kx2 responder` | the same |

*Signed bytes* are what the responder's signature covers, as received and not encoded again: for a session `SignedId.id` without its first 64 bytes, for the signal channel `KeyExchange.signed_params` without its first 64 bytes, so with the `rdkx-params` in front.

The initiator seals with the first key and the responder with the second. Frames are numbered and sealed as in version 1: each direction counts from 1, and the nonce is the `u64` count and 16 zero bytes.

**Peers that don't know version 2** ignore the new fields and run version 0 or 1 as before.

**Between two peers that know it** nobody can take `nd_kem_pk` out of a session's identity without breaking the signature. An initiator that sees one never sends the version 1 key, so there is nothing to turn into a version 1 answer.

**What this doesn't cover:**

- On the signal channel a server's signed offer from before its update has no `nd_kem_pk` and carries no time. Someone who sits in between now can present such an offer, and the app runs version 1. With a quantum computer they could later read what went over that connection: who connected to whom, and tokens that have long expired. No setting stops that in the app, because reaching the server counts more. Sessions have no such gap as long as the device's old connection keys are gone.
- A WebSocket connection to the ID server without the exchange (next section). Over `wss://` TLS protects it, over `ws://` nothing does. The apps use `ws://` when the server is given as an IP address or its API address is not HTTPS.
- Messages over UDP and direct IP sessions are not encrypted.

### On the ID server's WebSocket

The ID server runs the exchange of its TCP port on its WebSocket too, for an app that asks, on its own port and at `/ws/id` of the console:

1. The app asks for the subprotocol `neodesk-kx` in `Sec-WebSocket-Protocol`.
2. The server's answer to the upgrade names `neodesk-kx`, and its first message is its `KeyExchange`. An answer without the subprotocol, from an older server or through a proxy that drops the header, means no exchange: messages go as they are.
3. The app answers with its `KeyExchange`, version 2 only. The server gives all of this 30 seconds. Anything else, an empty message or a key that doesn't fit ends the connection without a message.
4. Every binary message after that is one sealed `RendezvousMessage`, without the length TCP puts in front. One that doesn't open ends the connection. From here on empty messages keep it open; they are never sealed and don't count.

What the server hands out only over a secure channel, it hands out here as well: the caller secret in a `RelayResponse` that vouches for the signed-in account.

The server says that it can do this with `"ws_kx": true` in the sealed answer to a heartbeat, never in a plain one, and in its key answer, signed ([below](#the-servers-key)).

A reverse proxy has to pass `Sec-WebSocket-Protocol` on, both ways. nginx, Caddy and Traefik do that by themselves. In nginx, leave out a `proxy_set_header` line that empties it.

Between two computers, the relay's WebSocket carries what the session itself encrypts, as the relay's TCP port does.

## Heartbeats and API requests: format 2

### The server's key

`GET /api/telemetry/key?nonce=<32 random bytes, base64url without padding>`. An older server ignores the nonce. The answer has the fields of format 1 and these:

| Field | |
|---|---|
| `kem_public_key` | base64, 1216 bytes |
| `kem_signature` | base64, the server key's signature over the frame `neodesk telemetry2 key`, nonce, X25519 key (32 bytes, as in `public_key`), hybrid key (1216 bytes) |
| `ws_kx` | `true`: the ID server's WebSocket runs the key exchange |
| `ws_kx_signature` | base64, the server key's signature over the frame `neodesk telemetry2 key ws_kx`, nonce. `ws_kx` counts only with it |

Without a valid nonce in the request all four are left out. A server that has a hybrid key sets bit 255 of the X25519 key in `public_key`, always. X25519 ignores the bit and the signature of format 1 covers it. `key_id` stays what it is in format 1: the first 16 hex digits of SHA-256 of the X25519 key without that bit.

The server keeps its hybrid keys like the ones of format 1, sealed with `.device_vault_key` and in no backup, but in a row of their own that an older version doesn't touch. They are renewed on the same schedule.

The app makes a new nonce for each request, keeps the key for an hour and then:

- An answer with a valid `kem_signature` over its nonce: it uses format 2 and remembers the time.
- An answer with bit 255 set and no valid `kem_signature`: it refuses the answer.
- Any other signed key: it is refused for 24 hours after the last valid `kem_signature` of this server (the server key in the app's settings), and always while the minimum in force is 2. Else the app uses format 1.
- HTTP 404: the server has no key, as RustDesk Server Pro, unless this server signed one, in either format, within the last 24 hours, or the minimum in force is 2. Then it is refused.
- Anything else, such as another status or an answer that can't be read, is no answer. It never counts as a server without a key.

With a refused answer, or none, the app has no key. It sends no API request that would have to be sealed, and of its heartbeat only the ID and the UUID, over HTTPS too. That goes for every heartbeat until a key is accepted, also for those that would not be sealed otherwise, and when sealing itself fails. It keeps the computer online. It asks for the key again with the next heartbeat that is due to be sealed.

Every port allows an address 600 fetches of the key a minute, apart from its other limits.

The 24 hours count by the wall clock; a stored time in the future counts as none. A server put back to an older version loses sealed heartbeats for a day at most. At minimum 2 it loses them until the server is new again, so the minimum comes down to 1 first. Someone in between who drops the answers can bring that day about as well. At minimum 2 they gain nothing readable from it. At 0 and 1 only HTTPS makes sure of that.

### Request

A sealed API request keeps its method, path and headers. `X-NeoDesk-Envelope` is `1` for both formats, `X-NeoDesk-Device` the device ID, and the body `{"neodesk_envelope": {...}}`. A heartbeat has the envelope next to `id` and `uuid`, with `id` first.

| Field | |
|---|---|
| `version` | 2 |
| `device_id`, `sequence` | as in format 1. Both formats share one sequence per device |
| `server_key_id` | SHA-256 of the 1216-byte key, 64 lower-case hex digits |
| `kem_ciphertext` | base64, 1120 bytes, for the server's key |
| `response_key` | base64, 1216 bytes, a key made for this request |
| `ciphertext` | base64, the box |
| `signature` | base64, the device key's signature |

- Key: `neodesk telemetry2 request`, device ID, `u64` sequence, server key hash (32 bytes), method, path, authorization hash (32 bytes), `kem_ciphertext`, `response_key`
- Signature: `neodesk telemetry2 request signed`, the same parts, then the box

*Method* is in capitals. *Path* is what follows the server's address in the app's request, from `/api/` to the end of the query, as it is sent and without decoding: `/api/peers?current=1&pageSize=100`. The server takes it as it arrives. *Authorization hash* is SHA-256 of the value of the `Authorization` header, of no bytes when there is none. A heartbeat has the parts `POST`, `/api/heartbeat` and the hash of no bytes. So a sealed request runs only as the call it was made for, with the account it was made with.

The server checks the signature first, then the sequence as in format 1: it takes a number only above the last one it took. So an app sends its sealed requests of both formats one after another, and takes the next number once it has the answer or after 5 seconds. A request that is overtaken all the same is turned away, and its content goes out again under a new number. The app forgets the private half of `response_key` with the answer.

An audit record has the computer's `id` beside the envelope, as a heartbeat does. The limits in front of the server count per computer by it.

### Answer

`version` 2, `device_id`, `sequence` (the server's, in nanoseconds), `server_key_id` (the request's), `kem_ciphertext` (for `response_key`), `ciphertext`, `signature`. The content is the same as in format 1, for an API request with the status and body inside.

- Key: `neodesk telemetry2 answer`, device ID, `u64` sequence, server key hash, `kem_ciphertext`, `response_key`
- Signature, the server key's: `neodesk telemetry2 answer signed`, the same parts, then the box

The app doesn't compare the answer's `sequence` with earlier ones. `response_key` opens one answer only, and a server clock that once ran ahead must not block the later ones.

An app that sent format 2 takes an answer in format 2 only, and commands only from inside it. Every other answer means that the request was not delivered, as at a server put back to an older version or during an update of several servers. The app then forgets the server's key and fetches it again:

- A heartbeat's content goes out again with the next one, results of commands included.
- An API request has failed. The app repeats it once when the answer says `"telemetry_key_unknown": true`, because the server didn't run it then.
- An audit record waits in the app, in the order it happened, and goes out again. An unsealed answer never refuses one, in either format: HTTP 401 with `secure_envelope_rejected` also comes while the server doesn't know the computer's key yet, and 429 means later.

A server answers with that field, unsealed, when it doesn't have the key or doesn't know the format. The app fetches the key on it at most once a minute.

A computer that has just joined can be faster than its registration with the ID server, so the API doesn't have its key yet. The refusal of an API request, HTTP 401 with `secure_envelope_rejected`, then says `"code": "no_device_key"` as well, when the request has the computer's device token in `Authorization`. Without that token the answer is the same as for every other refusal. The app tries again with its next registration, or after ten seconds and then longer. Like every unsealed answer it is a hint only. Servers up to 4.3.7 leave the code out.

The update check a macOS root process makes through the device process stays on format 1: during an update the two can be different versions, and it holds nothing secret.

### Sizes

An empty request of format 2 has 3.5 kB, its answer 1.7 kB. The body limits of the client API port and the console's port have to allow for that before a server publishes its first hybrid key. Both ports check the limits for size and number before they check a signature:

| Request | Limit |
|---|---|
| Heartbeat with an envelope | 700,000 bytes, enough for 512,000 bytes of telemetry in either format |
| A recording upload with an envelope | 5,337,430 bytes, enough for 4,000,000 bytes of the recording |
| Any other request with `X-NeoDesk-Envelope: 1` | the path's own limit, times 4/3, plus 4096 bytes, rounded up |
| Requests without an envelope | as before |

With that a sealed `/api/audit/conn` or `/api/audit/alarm` may have 15,019 bytes, `/api/audit/file` 25,942, and `GET /api/peers` 5462. Servers up to 4.3.2 take 6827 and 9558 bytes of the records, and 1024 bytes of a registration.

### Audit records

`POST /api/audit/conn`, `/api/audit/file` and `/api/audit/alarm`, in an envelope or not, take these two fields:

| Field | |
|---|---|
| `nonce` | the record's ID, up to 128 characters, the same in every repeat |
| `age_seconds` | how long the app held the record back, a number. Left out when it was sent at once |

- **ID:** the server stores a record once per computer and route, however late a repeat comes, and sends nothing on for the repeat. It answers a repeat as stored. Without an ID, as from RustDesk, each record is stored.
- **Age:** it counts only in an envelope of the computer the record is about. The record then has the time it happened (`created_at`), and `received_at` keeps when it came. A value below 1, or one that is no number, counts as none, and one above 7 days as 7 days. No record is refused for it.
- **Longest age:** the sealed answer to a heartbeat says it, `"audit_max_age_seconds": 604800`, never a plain one. The app sends no older record, because it would get a wrong time, and drops it with a line in its log. 4.3.0 says nothing and takes 48 hours. Servers up to 4.2.1 know no age and give a record the time it came, so the app sends them none older than one hour.
- **Sessions:** records change the session they belong to at the time they happened, also after the server has taken the next session of the same two computers for the end of this one. An end never lies before the start.

A record that is too large gets 413 before anyone has checked who sent it, so the server can't note whose it was. The app reports the loss itself, with a record to `/api/audit/alarm`:

| Field | |
|---|---|
| `id`, `uuid`, `nonce`, `age_seconds` | as in every record; the age is the lost record's |
| `typ` | 12 |
| `info` | JSON text with `kind`, the lost record's (`conn`, `file` or `alarm`), and `size`, its bytes |

The server takes it only in an envelope of the computer it is about and answers 403 otherwise. It isn't stored as an alarm: the server events get the entry `audit_records_missing`, which counts the lost records of that computer for an hour. SIEM and Wazuh get the entry once, as it was with its first record. Servers up to 4.3.2 refuse the type with 400, and the app drops the report then.

The computer also reports when an administrator there allows its server to use full rights (**Allow** on the Server page, `--allow-server`, an installer) or takes that back (**Withdraw**, `--leave-server`), with a record to `/api/audit/alarm`:

| Field | |
|---|---|
| `id`, `uuid`, `nonce`, `age_seconds` | as in every record |
| `typ` | 13 for allowed, 14 for withdrawn |
| `info` | JSON text of an object with the fields below, each of which may be missing |

| Field in `info` | |
|---|---|
| `at` | text, the time on the computer in RFC 3339, such as `2027-01-01T09:30:05+01:00`. Without it the entry has the time the server works out from `age_seconds` |
| `way` | text, how it was done: `server_page`, `command_line` or `installer`. The server leaves out any other |
| `admin` | text, the administrator's account on the computer, up to 256 characters |
| `sessions` | list of the sessions that ran at that moment, an object each. The server reads the first 50 |

| Field in a session | |
|---|---|
| `conn_audit_ref` | text, the reference the server gave the connection, as in the records of connections |
| `conn_id` | number or text, the computer's own number of the connection, as in those records |
| `account` | text, the account that was connected, when the app knows it |
| `peer_id` | text, the ID of the connected computer |

The server names each session by `account`. Without one it looks up the account itself, by `conn_audit_ref`, or else by `conn_id` among the sessions that were open at that time. The reference is the safe way, because a computer counts its connections anew after each start. When no account is known, the entry names the connected computer's ID.

The server takes the record only in an envelope of the computer it is about and answers 403 otherwise. `info` that is no JSON object gets 400, and a field in it that the server can't read is left out, because the app drops a refused record. It isn't stored as an alarm: the server events get the entry `server_allowed` or `server_withdrawn`. The computer is the one that acted in it, and `reported_by` says `computer`, because the server can't check the report. The other details are `computer_time` in UTC, `way`, `admin`, `sessions` (how many ran), `connected_accounts` and `connected_devices`. A repeat makes no second entry, also days later. Servers up to 4.3.7 refuse both types with 400, as every server refuses a type it doesn't know, and the app drops the record then.

An app without an accepted server key holds its records back, in the order they happened, and sends them in that order. Later ones wait for earlier ones.

### The service channel

The rules a computer reads — `GET /api/nd/resource-policy`, `/api/nd/resource-policy/events`, `POST /api/nd/resource-policy/report`, `GET /api/nd/device-policy`, `GET /api/nd/recording-rule`, `GET /api/nd/dlp-policies`, `POST /api/nd/dlp-policies/report` and `POST /api/nd/dlp-events` — are sealed in format 2 as well, so the policy a computer is governed by stays closed on the way, not only signed ([signed-answers.md](signed-answers.md)). On Windows and Headless the one full-rights process seals them with the device's key and the device's sequence, as any other request.

On a Linux or macOS desktop the background service reads these itself, in another process than the one that keeps that sequence. It has the device's key, so it seals with it, but marks the envelope `"channel": "service"` and numbers it with a sequence of its own, and the request's label is `neodesk telemetry2 service request` (`neodesk telemetry2 service request signed` for the signature) in place of `neodesk telemetry2 request`. The server keeps a third number per device, beside the device's and the root channel's, so a request of one channel never passes for another. The channel seals only the calls above; the server refuses it for anything else, before it takes a number.

The channel is no proof that root sent the request. The heartbeat process holds the device's key too and could sign the same, and it could already read these rules with the account's token; the label only keeps the service's count apart. Nothing should read it as authority.

A server that takes the channel says so two ways. The signed rule answers carry `"seals_rule_reads": true` in their body, so the word is inside what the server's signature covers ([signed-answers.md](signed-answers.md)); an older app ignores the unknown field. The answer to `GET /api/nd/dlp-policies` is a list and has no room for the word, so the app learns it from the other three. The answer of `GET /api/telemetry/key` carries the same word beside its hybrid key, but there it is unsigned, so whoever can read inside the TLS connection — the very reader this sealing is against — could strip it; it is only an early hint. The app remembers the capability for the server, as it remembers the hybrid key, for 24 hours after the last signed one. It learns it from a signed rule answer at the latest, and from then seals these calls or holds them, never sending them unsealed, even if the key answer later lacks the word. An older server leaves both out and the calls go signed over HTTPS as before; a server put back to an older version is still reached, because the app keeps expecting the seal for a day at most and then falls back, as the heartbeat does.

### Recordings

The calls that upload a session's recording, `POST /api/record?type=...`, can go in an envelope. The answer to `GET /api/nd/recording-rule` says so with `"takes_sealed_recordings": true` and `"sealed_piece_max_bytes": 4000000`. The app counts the two only from a signed or sealed answer. When the server can't read the computer, its organizations, its groups or its policy, the answer is 503 with `Retry-After`, and the app keeps the rule it has.

- **Envelope:** format 2 only, with `"channel": "recording"`. The label is `neodesk telemetry2 recording request`, and `neodesk telemetry2 recording request signed` for the signature. The path in both has the whole query, so a piece opens only as the file, offset and length it was sealed for. The request keeps its device token, and its media type doesn't matter.
- **Content:** the bytes of the piece as they are, no JSON, at most 4,000,000. Nothing for `new`, `remove`, `refused` and `unrecorded`. No other call may carry anything but JSON.
- **Number:** the server keeps one more sequence per device for this channel, because a heartbeat can overtake a large piece on a slow line. A computer sends its uploads one after another, also when it records two screens.
- **A sealed answer** is the server's word. 200 means done, 503 means the same call again after `Retry-After`, and any other answer with `error` ends the upload, except the two below.
- **An unsealed answer** means later, whatever it says: 429 and 503 with the code `recording_busy` and `Retry-After`, 503 `starting` while the server starts, 401 (fetch the server's key and look at the token first), or none at all. An unsealed 413 comes from a reverse proxy that takes no request of this size, nginx's default is 1 MB: smaller pieces get through.
- **Again** means the same call with the same content under a new number. The server counts a piece it has at that offset with that length as done, also after a restart. A piece that is cut differently gets 409 `recording_piece_order` with `size_bytes`, how much of the file the server has, and the app goes on from there. An older server names no size. `new` sent again for a file nothing has come of answers with the recording it made.
- **Time:** a piece may take five minutes to arrive. When nothing comes for 30 minutes, the server ends the recording.
- **Going on:** within 24 hours of the last piece, the next one at the end of such a recording opens it again, and it stays one recording with its start and its whole length. So after a pause the app just sends on. Its `tail` closes the recording as well. A recording that ended in any other way, one on legal hold and one that has its `tail` answer 409 `recording_ended`. So does an older server after its 30 minutes, which takes the `tail` only.
- **Sign of life:** while the picture stands still, the app sends `type=part` with `length=0` and the end of what it has sent as `offset`, every ten minutes. The recording goes on then, also after its end, as long as the server knows of an open session at the computer. Without one an ended recording answers 409 `recording_ended`, which is final only as the answer to a piece with something in it. That works without an envelope too. An older server answers it with 200 and ends the recording all the same.
- **Closed or deleted while the file is still being written:** on 409 `recording_ended` to a piece with something in it, and on 404 `recording_not_found` to any, the app sends the whole file once more as a new recording under the next name (`..._2.webm`). When the server takes no piece of that either, or after three such copies, the upload ends as with any other refusal: under "always" the session ends too. Once the file is complete, both answers are final and nothing is sent again.
- **Only sealed from then on:** once a computer has sealed an upload, the server refuses those with its device token that it didn't seal, all of them, with 409 `recording_not_sealed`, and writes that to the activity log at most once an hour. An app that seals takes this answer for later and reads the recording rule again. It says that it seals with the capability `sealed_recordings_v1` in its sealed heartbeats. When an older app is installed again, its first sealed heartbeat comes without the capability after one that had it, and the server takes its uploads. Without one that had it, nothing changes. A new key of the computer ends it too, as does deleting the device for good. A server without a hybrid key asks for nothing.

What stands in front of the opening, in this order: the limit for recording uploads, the device token, room for the request in memory, and a turn to be opened ([limits.md](../neodesk-server/console/limits/limits.md)). A smaller piece holds its room for a shorter time, so an app sends what it has about once a second or a megabyte, and up to 4 MB when it has to catch up.

### What stays open

- An app that has not had an answer of this server for 24 hours can be given one from before the server's update.
- The very first rule read of an app that doesn't yet know a server can go unsealed: the app has no signed answer from it yet, so it has only the key answer's hint, and someone who strips that there sends the read in the clear once. Every read after the first signed answer is held to the seal.
- Neither format seals the `Authorization` header. Over `http://` it can be read.
- The apps seal their heartbeats and the reads of the Devices tab: `/api/peers`, `/api/users` and `/api/device-group/accessible`. These calls have no envelope, so use HTTPS for them:
  - signing in, enrollment, pairing, joining and assigning a computer (`--assign`)
  - system information, the address book, the branding and the update check
  - the chat with its files, tickets and support sessions
  - the recordings a session uploads, and the note that the recording rule refused a session, from an app that doesn't seal them yet
  - the time without input in a billed session
  - the question for the answer to a device's password check, and the mail after a restart

## Packets for a device: format 2

Saved sign-ins and device passwords.

### The device's key

The device makes one hybrid key pair and names it in every sealed heartbeat, by its hash: `"packet_key": {"format": 2, "sha256": "<64 hex digits of the 1216 bytes>"}`. When the server doesn't have that key it says so in its sealed answer, `"packet_key_wanted": true`, and the device's next heartbeat has the key as well: `"public_key": "<base64>"`. The server takes it when its hash is the one named. Only a heartbeat with a valid signature counts.

- The server stores the key together with the Ed25519 key that signed that heartbeat, and uses it only while that is the device's key. A device registered again under the same ID starts without one.
- The latest verified heartbeat decides. One without `packet_key` removes the stored key, one with another hash makes it unused, and the device gets format 1 until the server has the right one.
- The server writes the key when it changes and not with every heartbeat.
- The heartbeat of a paused computer has no `packet_key` and changes nothing.

The device stores `01 || ML-KEM-768 decapsulation key (2400) || X25519 key (32)` where its Ed25519 secret key is. The first byte is the format of this storage. The ML-KEM key is the expanded one of FIPS 203, since the apps' library can't read a seed; its public half is bytes 1152 to 2335 of it, and SHA3-256 of that is bytes 2336 to 2367. When the app loads the key it checks that hash, and then encapsulates to the public key once and decapsulates with the private one, because the hash says nothing about the private half. When anything is wrong it makes a new pair.

### The packet

`kem_ciphertext (1120) || box`. The plaintext is the JSON of format 1 with `"v": 2`.

- Saved sign-in: `neodesk packet2 signin`, device ID, the device's Ed25519 key (32), its hybrid key (1216), `kem_ciphertext`
- Device password: `neodesk packet2 password`, the same parts

Nothing in the bytes tells format 2 from format 1, so the way there does. The viewer asks the server for a saved sign-in with `"packet_formats": [1, 2]`, and the answer says `"packet_format": 2` or 1. A viewer that names no formats, such as a tab left open during an update, gets format 1. Format 2 goes to the device as the plugin request `nd.signin2`, answered with `nd.signin_result` as before. The heartbeat's answer names it: `"device_password": {"format": 2, "packet": "<base64>"}`. The checks of the plaintext are those of format 1.

## Libraries

- Server: `crypto/mlkem`, `crypto/ecdh` and `crypto/sha3` of Go's standard library.
- Apps: aws-lc-rs. Its ML-KEM is mlkem-native, whose C code is proven memory-safe and whose x86-64 and AArch64 assembly is proven correct and constant-time. The apps use the library for TLS as well. The alternatives, RustCrypto's `ml-kem` and the `hpke` crate on top of it, have no outside audit.
- Web viewer: `@noble/post-quantum`, 9 kB gzipped together with its hashes. It has no outside audit and promises no constant time. The viewer only makes ciphertexts, with random values it uses once. `mlkem` is as large and has no audit either.
