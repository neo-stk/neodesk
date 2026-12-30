# Signed answers to a computer

The server signs these answers to a computer with its server key (Ed25519), so whichever process of the app acts on one can check it on its own, with the server key from its settings.

| Call | Kind |
|---|---|
| `GET /api/nd/resource-policy` | `resource-policy` |
| `GET /api/nd/device-policy` | `device-policy` |
| `GET /api/nd/recording-rule` | `recording-rule` |
| `GET /api/nd/attestation-challenge` | `attestation-challenge` |
| `GET /api/nd/dlp-policies` | `dlp-policies` |
| `POST /api/nd/unattended/caller` | `unattended-caller` |
| `POST /api/nd/session/caller` | `session-caller` |
| `POST /api/nd/shell/caller` | `shell-caller` |
| `POST /api/support/session/caller` | `support-caller` |

The app adds `?nonce=` with 32 random bytes in base64url without padding, new ones for every request. The answer's body stays what it is without a nonce. The answer has two more headers:

| Header | Content |
|---|---|
| `X-NeoDesk-Signature` | base64, the signature, 64 bytes |
| `X-NeoDesk-Signed-At` | the time the server signed, Unix time in milliseconds, decimal |

The signature covers a frame as in [hybrid-encryption.md](hybrid-encryption.md): the label `neodesk answer <kind>`, then

1. the server's public key, 32 bytes
2. the device ID, for a support session the one the app reported for it
3. the nonce, 32 bytes
4. the time, `u64` little-endian
5. the request's JSON body, byte for byte and without white space around it, empty for a `GET`
6. the HTTP status, `u64` little-endian
7. the answer's body, byte for byte

So an answer about a caller belongs to one relay session, its caller secret and the kind of session the app asked about.

A request without a valid nonce gets its answer unsigned. A refused token is answered before the signature, also unsigned.

The app checks the signature over the bytes it received, with its own device ID, the nonce and the body it sent and the server key it is set to, before it reads the answer. A server that has shown a hybrid key ([hybrid-encryption.md](hybrid-encryption.md)) signs these answers, so the app takes no others from it.

`neodesk-server/api/testdata/signed_answer.json` holds one signed answer of each kind; the client repository has the same file.
