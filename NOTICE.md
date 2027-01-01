NeoDesk licensing information
=============================

Copyright (c) 2025-2026 UNITRONIX (Krzysztof Nienartowicz)
Copyright (c) 2026 the NeoDesk authors

This program is free software: you can redistribute it and/or modify it under
the terms of the GNU Affero General Public License as published by the Free
Software Foundation, either version 3 of the License, or (at your option) any
later version.

---

## Legal notice

NeoDesk is a modified version of BetterDesk by UNITRONIX, published under the
AGPL-3.0. The modifications started in November 2026.

The NeoDesk authors hold the copyright in the modifications. Contributors keep
the copyright in what they contribute and sign the
[Contributor License Agreement](https://github.com/neo-stk/cla/blob/main/CLA.md);
see the [contributing guide](https://github.com/neo-stk/.github/blob/main/CONTRIBUTING.md#contributor-license-agreement).

---

## License status

NeoDesk is under the **AGPL-3.0** across the whole project (server, web
console, SDKs, bridges and tooling). This repository also holds older commits
and tags, which keep the license they were published under:

- **Development branch:** AGPL-3.0 applies to all commits on the development
  branch since June 2026.
- **Stable releases:** **v3.4.0** is the first stable release under **AGPL-3.0**.
  Releases **v3.3.x and earlier** remain under **Apache License 2.0** as
  published in their release artifacts.

Third-party contributions previously merged under other terms have been
withdrawn and recreated by the maintainer under AGPL-3.0 where applicable.

---

## Enterprise features and license keys

All of NeoDesk's source code is in this repository under the AGPL-3.0. That
includes the enterprise features: features a server switches on only with a
license key. Their code is public and under the same license as everything
else. There is no second edition with closed code.

License keys are sold by the company that runs the project, named in the
[imprint](https://neode.sk/imprint). No key is on sale yet, and no server can
open a feature that needs one. `neodesk-server/gate` is the one place in the
code that decides what needs a key.

The AGPL-3.0 lets you change every part of the code. A changed version may not
carry the NeoDesk name and logo: [TRADEMARKS.md](TRADEMARKS.md) has the rules.

---

## Clean-room implementation notice

NeoDesk Server (`neodesk-server/`) is an independent, clean-room
implementation of the RustDesk rendezvous and relay protocol. It contains
**no code derived from the RustDesk project**.

The NeoDesk web console (`neodesk-server/console/` and the web app in
`web-ui/`) has no code-level dependency on RustDesk.

Protocol definitions (`.proto` files) describe message formats for
interoperability and are not derived from any copyrighted source code.

---

## Archive directory exclusion

The `archive/` directory (excluded from distribution via `.gitignore`) may
contain deprecated code from earlier development phases, including legacy
Rust-based server binaries and source code. Those files retain their original
licensing and are never included in releases, packages, or Docker images.

---

## Trademark notice

The names and logos of NeoDesk are not covered by the AGPL-3.0.
[TRADEMARKS.md](TRADEMARKS.md) says how they may be used.

RustDesk is made by Purslane Tech Pte. Ltd. NeoDesk is not affiliated with or
endorsed by RustDesk or Purslane Tech. NeoDesk is an independent project that
implements the RustDesk protocol for client compatibility. Use of the name
"RustDesk" in this project is purely descriptive.

---

## Component licenses

| Component | License | Location |
|-----------|---------|----------|
| NeoDesk Server (Go) with its web console | AGPL-3.0 | `neodesk-server/` |
| NeoDesk web app (Svelte) | AGPL-3.0 | `web-ui/` |
| CDAP SDKs | AGPL-3.0 | `sdks/` |
| CDAP Bridges | AGPL-3.0 | `bridges/` |

---

## Third-party dependencies

### Go server dependencies
- coder/websocket — ISC License
- go-ldap/ldap/v3 — MIT License
- google/uuid — BSD-3-Clause
- jackc/pgx/v5 — MIT License
- golang.org/x/crypto — BSD-3-Clause
- golang.org/x/net — BSD-3-Clause
- golang.org/x/text — BSD-3-Clause
- google.golang.org/protobuf — BSD-3-Clause
- modernc.org/sqlite — BSD-3-Clause
- go-webauthn/webauthn (passkeys) — BSD-3-Clause
- crewjam/saml and beevik/etree (SAML) — BSD-2-Clause
- russellhaering/goxmldsig and jonboulle/clockwork (SAML) — Apache-2.0

### Web app dependencies (bundled into the console)
- Svelte, SvelteKit, devalue, clsx, Valibot, xterm.js, qrcode-generator,
  JMuxer, noble-post-quantum, noble-hashes — MIT License
- protobuf.js — BSD-3-Clause
- tweetnacl — Unlicense

### Fonts and icons
- IBM Plex Sans and IBM Plex Mono — SIL Open Font License 1.1
- Material Symbols — Apache-2.0 License (Google Inc.)
- Phosphor Icons (operating system marks) — MIT License
- Twemoji (language flags) — CC-BY 4.0

THIRD_PARTY_NOTICES.md lists them with their sources and copyright holders.

---

## Full license text

The full text of the GNU Affero General Public License v3.0 is in LICENSE.
