# Signed answers with a computer's rules

A computer reads its rules from the server with its device token. The server signs these answers with its server key (Ed25519), so whichever process of the app applies the rules can check them on its own, with the server key from its settings.

| Call | Kind |
|---|---|
| `GET /api/nd/resource-policy` | `resource-policy` |
| `GET /api/nd/device-policy` | `device-policy` |
| `GET /api/nd/recording-rule` | `recording-rule` |

The app adds `?nonce=` with 32 random bytes in base64url without padding, new ones for every request. The answer's body stays what it is without a nonce. A 200 answer has two more headers:

| Header | Content |
|---|---|
| `X-NeoDesk-Signature` | base64, the signature, 64 bytes |
| `X-NeoDesk-Signed-At` | the time the server signed, Unix time in milliseconds, decimal |

The signature covers a frame as in [hybrid-encryption.md](hybrid-encryption.md): the label `neodesk answer <kind>`, then

1. the server's public key, 32 bytes
2. the device ID
3. the nonce, 32 bytes
4. the time, `u64` little-endian
5. the body, byte for byte

A request without a valid nonce gets its answer unsigned. Every other status is unsigned too and says nothing about the rules.

The app checks the signature over the bytes it received, with its own device ID, the nonce it sent and the server key it is set to, before it reads the body. A server that has shown a hybrid key ([hybrid-encryption.md](hybrid-encryption.md)) signs these answers, so the app takes no others from it.

`neodesk-server/api/testdata/signed_answer.json` holds one signed answer of each kind; the client repository has the same file.
