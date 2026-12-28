<p align="center">
  <a href="https://neode.sk">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/hero-dark.png">
      <img src="docs/assets/readme/hero-light.png" alt="NeoDesk: your own remote desktop server. Self-hosted, and it works with the RustDesk client you already have." width="100%">
    </picture>
  </a>
</p>

<p align="center">
  <a href="CHANGELOG.md"><picture><source media="(prefers-color-scheme: dark)" srcset="docs/assets/badges/dark/version.svg"><img alt="Version: latest" src="docs/assets/badges/light/version.svg"></picture></a>
  <a href="LICENSE"><picture><source media="(prefers-color-scheme: dark)" srcset="docs/assets/badges/dark/license.svg"><img alt="License: AGPL-3.0" src="docs/assets/badges/light/license.svg"></picture></a>
  <a href="neodesk-server"><picture><source media="(prefers-color-scheme: dark)" srcset="docs/assets/badges/dark/go.svg"><img alt="Go 1.26" src="docs/assets/badges/light/go.svg"></picture></a>
  <a href="web-ui"><picture><source media="(prefers-color-scheme: dark)" srcset="docs/assets/badges/dark/svelte.svg"><img alt="Svelte 5" src="docs/assets/badges/light/svelte.svg"></picture></a>
  <a href="#install-neodesk-companion"><picture><source media="(prefers-color-scheme: dark)" srcset="docs/assets/badges/dark/rustdesk.svg"><img alt="RustDesk compatible" src="docs/assets/badges/light/rustdesk.svg"></picture></a>
</p>

NeoDesk is a remote desktop server you run yourself. It speaks the RustDesk
protocol, so the normal RustDesk client connects to it, and it comes with a web
console for the devices you look after. Your data stays on your server: the
project sends no analytics, crash reports or usage data anywhere
([Privacy](https://neode.sk/docs/project/privacy)).

Try it without installing anything: the [demo](https://demo.neode.sk) is a console
with the devices and people of a made-up company. Its sign-in page shows the demo account.

Getting help: ask on the [NeoDesk Discord](https://discord.gg/nwERSawufr) or in
[GitHub Discussions](https://github.com/neo-stk/neodesk/discussions).

## One binary on your server

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/server-dark.png">
  <img src="docs/assets/readme/server-light.png" alt="One binary on your server. The install commands for Docker are in the Install section below." width="100%">
</picture>

RustDesk's own server is two programs, hbbs and hbbr. NeoDesk does both jobs
in one Go binary, and the same binary answers the client API and serves the web
console. It stores its data in SQLite, or in PostgreSQL if you prefer.

## NeoDesk Companion first (and RustDesk compatible)

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/client-dark.png">
  <img src="docs/assets/readme/client-light.png" alt="The console's client setup panel: one-click install links, Quick support, silent Windows rollout, and manual RustDesk configuration." width="100%">
</picture>

[NeoDesk Companion](https://github.com/neo-stk/neodesk-client/releases) is the
default app for computers you support: send an invite link for one-click setup on
Windows, macOS or Linux, start a Quick support session with no install, or deploy
silently across Windows with a single PowerShell command or MSI zip. On Linux the
install link sets up NeoDesk Desktop from its package. A self-service download
page is also available at `/portal`.

[NeoDesk Desktop](https://github.com/neo-stk/neodesk-client/releases) is the
optional app for technicians (choose **Need the technician app? Download NeoDesk
Desktop** on any invite page or pass `?app=desktop`). The stock RustDesk client
also works as-is using the four values collapsed under **Manual & RustDesk setup**
on the console's Home page (**Copy all** and **Show QR** included).

## Every device in one list

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/console-dark.png">
  <img src="docs/assets/readme/console-light.png" alt="The device list in the web console: folders and groups on the left, and a table of devices with ID, hostname, platform, last seen, status and tags." width="100%">
</picture>

Search by ID, name, user or platform. Put devices in folders and groups, and
give them your own tags. The console is translated into 26 languages and has a
light and a dark theme.

## Open a device and connect

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/device-dark.png">
  <img src="docs/assets/readme/device-light.png" alt="A device opened in the console: identity, network and timestamps, with tabs for hardware, metrics, live data, tags and actions, and a Connect button." width="100%">
</picture>

Click a device to see what it is and what it is doing, then connect to it from
there. Around that, the console has what a team needs to share a server:

- **Waiting to join:** when approval is required, a new RustDesk client waits under Devices until someone approves it.
- **Users and roles:** each person signs in with their own account, and their role decides what they can do.
- **Sign-in:** two-factor sign-in, LDAP or Active Directory, and OIDC. NeoDesk Desktop can sign in through the console in the browser, without typing a password into the app.
- **Activity:** a log of what people do in the console.

## Install

The [documentation](https://neode.sk/docs) has each way step by step.
The addresses on neode.sk lead to the installers of the newest release.
Every [release](https://github.com/neo-stk/neodesk/releases) has them
attached too, for installing one version.

Which one to pick:

- Docker, on any Linux server or NAS with Docker. The shortest path; the
  console speaks plain HTTP until you give it a domain.
- Linux, on a server or VM without Docker. The console gets HTTPS on 5443 with
  a self-signed certificate.
- Windows, when you have no Linux machine. It works like the Linux install, but
  Windows support is experimental.

### Docker

One container runs the server and the web console from the published image
`ghcr.io/neo-stk/neodesk`. The script sets it up in
`/opt/neodesk/docker`, installs Docker when it is missing, and prints the
admin password at the end:

```bash
curl -fsSL https://neode.sk/install.sh | sudo bash
```

Or with the compose file by hand:

```bash
mkdir neodesk && cd neodesk
curl -fsSL https://neode.sk/install/docker-compose.quick.single.yml -o docker-compose.yml
docker compose up -d
docker compose exec neodesk neodesk-show-admin-credentials
```

The console is then at `http://your-server:3375`, which is plain HTTP. See
[Install with Docker](https://neode.sk/docs/getting-started/docker).

For HTTPS with a certificate that renews by itself, give a DNS name that
points at the server. A small Traefik container then gets a Let's Encrypt
certificate and serves the console on ports 80 and 443:

```bash
curl -fsSL https://neode.sk/install.sh | sudo bash -s -- --domain <domain>
```

Put the DNS name in place of `<domain>`. `--email <email-address>` adds a
contact address for the Let's Encrypt account; it is optional.
`sudo bash /opt/neodesk/docker/neodesk-docker.sh --domain <domain>` does the
same for an existing install, and `--no-traefik` turns it off again. Add
`--letsencrypt-staging` to test with Let's Encrypt's staging server first; a
later run without it gets a trusted certificate.

### Linux

```bash
curl -fsSL https://neode.sk/neodesk.sh | sudo bash
```

This installs the newest release as the service `neodesk-server` with the
default settings and shows the admin password. To answer the installer's
questions instead, download `neodesk.sh` and run it with `sudo bash`. See
[Install on Linux](https://neode.sk/docs/getting-started/linux).

### Windows

Windows support is experimental; Linux is the main platform. In PowerShell as
Administrator:

```powershell
Invoke-WebRequest https://neode.sk/neodesk.ps1 -OutFile $env:TEMP\neodesk.ps1 -UseBasicParsing
& $env:TEMP\neodesk.ps1
```

Add `-Auto` to install with the default settings. If PowerShell says running
scripts is disabled, run `Set-ExecutionPolicy -Scope Process -ExecutionPolicy Bypass`
first; that lasts until you close the window. See
[Install on Windows](https://neode.sk/docs/getting-started/windows).

## Install NeoDesk Companion

1. Open **Manage › Add devices › Quick setup** in the console (or click **Add a
   computer** on **Home**).
2. Create an install link and share it with the person, or copy the one-line
   command shown for **Windows (PowerShell)** or **macOS & Linux**. Invite pages
   install **NeoDesk Companion** by default, on Linux **NeoDesk Desktop**.
3. For unattended Windows fleets, use **Silent Windows rollout** on the same tab
   to generate a rollout token, copy the one-line PowerShell MSI command, or
   download the MSI zip installer.

For already-installed apps, use **Tokens & codes** to pair with a short code or
manage enrollment tokens. Users can also download NeoDesk Companion directly from
`/portal`.

### Connect a stock RustDesk client (manual)

1. Install the [RustDesk client](https://rustdesk.com) on the device.
2. On **Home**, expand **Manual & RustDesk setup** in the **Client setup** card
   to copy the ID server, relay server, API server and key (**Copy all** or
   **Show QR** for phones).
3. Enter those values in RustDesk's network settings (ID/Relay server). The API
   server can stay empty: the client then calls port 21114 of the ID server.

The device waits under **Devices › Waiting to join** until approved (Managed
mode is the default). To join many computers by script instead, RustDesk 1.5 or
newer takes a device token: `rustdesk --deploy --token <device token>`. See
[Connect a RustDesk client](https://neode.sk/docs/getting-started/connect-a-client).

## Ports

| Port | Used for |
|------|----------|
| 3375 | Web console (HTTP; 5000 up to 3.6.0-rc.4). On a Linux or Windows install it sends browsers to 5443. |
| 5443 | Web console over HTTPS, on Linux and Windows installs |
| 21114 | API for RustDesk clients whose API server field is empty. Other hosts get only the client API there; scripts on other hosts need an API token of the console, or their address in `API_ALLOW_FROM` |
| 21115 | NAT type test |
| 21116, TCP and UDP | ID server |
| 21117 | Relay server |
| 21118, 21119 | ID and relay server over WebSocket |
| 21121 | API server for RustDesk clients, with the same limit for other hosts |
| 21122 | CDAP gateway for device agents |

Open 21114 to 21117 and 21121 to the networks your devices connect from, and
21118, 21119 and 21122 only for clients and agents that use them. Keep 3375
and 5443 behind a reverse proxy with TLS if the console is reachable from the
internet.
[Ports and firewall](https://neode.sk/docs/operations/ports) and
[Reverse proxy and TLS](https://neode.sk/docs/operations/reverse-proxy-tls)
have the details.

## More of the console

Demo data, in both themes.

| | |
|---|---|
| <picture><source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/screen-overview-dark.png"><img src="docs/assets/readme/screen-overview-light.png" alt="Home: what needs attention, device counts, trends and client setup"></picture> | <picture><source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/screen-devices-dark.png"><img src="docs/assets/readme/screen-devices-light.png" alt="All devices: folders, groups and the device table"></picture> |
| Home | All devices |
| <picture><source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/screen-device-dark.png"><img src="docs/assets/readme/screen-device-light.png" alt="A device's details in a side panel next to the list"></picture> | <picture><source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/screen-registrations-dark.png"><img src="docs/assets/readme/screen-registrations-light.png" alt="Waiting to join with Approve and Reject for each device"></picture> |
| Device details | Waiting to join |
| <picture><source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/screen-settings-auth-dark.png"><img src="docs/assets/readme/screen-settings-auth-light.png" alt="Sign-in settings: password, two-factor sign-in, LDAP and OIDC"></picture> | <picture><source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/screen-login-dark.png"><img src="docs/assets/readme/screen-login-light.png" alt="The sign-in page"></picture> |
| Sign-in settings | Sign in |

## Documentation

Everything is on [neode.sk/docs](https://neode.sk/docs):

| Topic | Guides |
|-------|--------|
| Getting started | [Docker](https://neode.sk/docs/getting-started/docker), [Linux](https://neode.sk/docs/getting-started/linux), [Windows](https://neode.sk/docs/getting-started/windows), [first sign-in](https://neode.sk/docs/getting-started/first-sign-in), [moving from a RustDesk server](https://neode.sk/docs/getting-started/migrate-from-rustdesk) |
| Using the console | [The device list](https://neode.sk/docs/console/devices), [join requests](https://neode.sk/docs/console/enrollment), [remote desktop in the browser](https://neode.sk/docs/console/remote-in-browser) |
| People and sign-in | [Users and roles](https://neode.sk/docs/people/users-and-roles), [two-factor sign-in](https://neode.sk/docs/people/two-factor), [LDAP](https://neode.sk/docs/people/ldap), [OIDC](https://neode.sk/docs/people/oidc) |
| Running the server | [Configuration](https://neode.sk/docs/operations/configuration), [hardening](https://neode.sk/docs/operations/security), [updating](https://neode.sk/docs/operations/updating), [backup](https://neode.sk/docs/operations/backup), [off-site recovery](docs/offsite-recovery.md), [troubleshooting](https://neode.sk/docs/operations/troubleshooting) |
| Development | [Contributing](https://neode.sk/docs/development/contributing), [building from source](https://neode.sk/docs/development/building), [architecture](https://neode.sk/docs/development/architecture), [the HTTP API](https://neode.sk/docs/development/api) |

## Sponsors

<a href="https://bulwarkmail.org"><picture><source media="(prefers-color-scheme: dark)" srcset="docs/assets/sponsors/bulwark-on-dark.svg"><img src="docs/assets/sponsors/bulwark-on-light.svg" alt="Bulwark" height="40"></picture></a>

[Bulwark](https://bulwarkmail.org) is self-hosted webmail for Stalwart Mail Server, with mail, calendar, contacts and files in one browser client.

## License

[AGPL-3.0](LICENSE). Copyright, the legal notice and the component licenses are in [NOTICE.md](NOTICE.md). Enterprise features that need a license key are in this repository under the same license; the name and logo are covered by the [trademark policy](TRADEMARKS.md). Contributors sign a [Contributor License Agreement](https://github.com/neo-stk/.github/blob/main/CONTRIBUTING.md#contributor-license-agreement).

NeoDesk is created and maintained with the assistance of AI tools.
