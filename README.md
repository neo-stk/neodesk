<p align="center">
  <a href="https://neode.sk"><img src="docs/assets/readme/hero.png" alt="NeoDesk: your own remote desktop server" width="100%"></a>
</p>

NeoDesk is a remote desktop server you run yourself, with a web console and
apps of its own. It speaks the RustDesk protocol, so the RustDesk client you
already have connects to it too. Your data stays on your server: NeoDesk sends
us no analytics, crash reports or [usage data](https://docs.neode.sk/project/privacy/).

Try the [demo](https://demo.neode.sk), a console with the computers and people
of a made-up company. Questions go to the [Discord](https://discord.gg/nwERSawufr)
or to [GitHub Discussions](https://github.com/neo-stk/neodesk/discussions).

## You send a link, they click Allow

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/link-dark.png">
  <img src="docs/assets/readme/link-light.png" alt="On the left the console's Quick support window with a link to send. On the right NeoDesk Companion asks whether Mara Jensen from Fernhill IT may see the screen, with Allow and Decline." width="100%">
</picture>

Someone calls because something broke. You make a link and mail it to them.
They see who is asking and tick what you may do. Nothing gets installed, and
the link works once.

## Now you share a screen

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/session-dark.png">
  <img src="docs/assets/readme/session-light.png" alt="A remote session with a Windows computer in the browser, with the files of both computers next to it" width="100%">
</picture>

Use their mouse and keyboard, chat, and send files across. It works in your
browser, in NeoDesk Desktop for Windows, macOS and Linux, and in RustDesk.

## They write to you, you keep the list

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/tickets-dark.png">
  <img src="docs/assets/readme/tickets-light.png" alt="On the left the ticket list in the console with status and priority. On the right the form in NeoDesk Companion: the printer prints nothing, with a picture of the screen." width="100%">
</picture>

NeoDesk Companion stays on their computer if you both want that. Next time they
say what is wrong and add a picture, and the ticket is in your console.

For a team that shares a server:

- **Accounts and roles:** each person signs in with their own account, and the
  role decides what they can do.
- **Sign-in:** with a second factor, through LDAP or Active Directory, or with
  OIDC.
- **Waiting to join:** a new computer gets in once someone approves it.
- **Activity:** a log of what people do in the console.

## Install

With Docker, on any Linux server or NAS:

```bash
curl -fsSL https://neode.sk/install.sh | sudo bash
```

It installs Docker when it is missing and prints the admin password at the end.
The console is then at `http://your-server:3375`. For HTTPS with a certificate
that renews by itself, end the command with `sudo bash -s -- --domain <domain>`.
The domain has to point at the server.

On Linux without Docker, as the service `neodesk-server`:

```bash
curl -fsSL https://neode.sk/neodesk.sh | sudo bash
```

On Windows, in PowerShell as Administrator. Windows support is experimental:

```powershell
Invoke-WebRequest https://neode.sk/neodesk.ps1 -OutFile $env:TEMP\neodesk.ps1 -UseBasicParsing
& $env:TEMP\neodesk.ps1
```

The docs have every option, for [Docker](https://docs.neode.sk/getting-started/docker/),
[Linux](https://docs.neode.sk/getting-started/linux/),
[Windows](https://docs.neode.sk/getting-started/windows/),
[Kubernetes](https://docs.neode.sk/getting-started/kubernetes/) and a
[VM image](https://docs.neode.sk/getting-started/vm-image/). Each
[release](https://github.com/neo-stk/neodesk/releases) has the installers
attached, for installing one version.

Your devices need to reach TCP 21114 to 21117 and 21121 and UDP 21116. If the
console is reachable from the internet, put it behind HTTPS. See
[Ports and firewall](https://docs.neode.sk/operations/ports/) and
[Reverse proxy and TLS](https://docs.neode.sk/operations/reverse-proxy-tls/).

## Add your computers

In the console, **Add a computer** makes an invite link. The person opens it,
installs NeoDesk Companion and is connected to your server; there is nothing to
type in. [Add a computer](https://docs.neode.sk/console/add-a-computer/) also has
the one-line commands and the way to roll it out to many computers.

To use a RustDesk client, copy four values from the console's **Home** into its
network settings. [Connect a RustDesk client](https://docs.neode.sk/getting-started/connect-a-client/)
says which goes where, and [Move from a RustDesk server](https://docs.neode.sk/getting-started/migrate-from-rustdesk/)
what to do with the server you have.

## Documentation

Everything else is on [docs.neode.sk](https://docs.neode.sk):

| Topic | Guides |
|-------|--------|
| Using the console | [The device list](https://docs.neode.sk/console/devices/), [quick support](https://docs.neode.sk/console/quick-support/), [remote desktop in the browser](https://docs.neode.sk/console/remote-in-browser/) |
| People and sign-in | [Users and roles](https://docs.neode.sk/people/users-and-roles/), [two-factor sign-in](https://docs.neode.sk/people/two-factor/), [LDAP](https://docs.neode.sk/people/ldap/), [OIDC](https://docs.neode.sk/people/oidc/) |
| Running the server | [Configuration](https://docs.neode.sk/operations/configuration/), [hardening](https://docs.neode.sk/operations/security/), [updating](https://docs.neode.sk/operations/updating/), [backup](https://docs.neode.sk/operations/backup/), [off-site recovery](docs/offsite-recovery.md), [troubleshooting](https://docs.neode.sk/operations/troubleshooting/) |
| Development | [Contributing](https://docs.neode.sk/development/contributing/), [building from source](https://docs.neode.sk/development/building/), [architecture](https://docs.neode.sk/development/architecture/), [the HTTP API](https://docs.neode.sk/development/api/) |

## Sponsors

<a href="https://bulwarkmail.org"><picture><source media="(prefers-color-scheme: dark)" srcset="docs/assets/sponsors/bulwark-on-dark.svg"><img src="docs/assets/sponsors/bulwark-on-light.svg" alt="Bulwark" height="40"></picture></a>

[Bulwark](https://bulwarkmail.org) is self-hosted webmail for Stalwart Mail Server, with mail, calendar, contacts and files in one browser client.

## License

[AGPL-3.0](LICENSE). Copyright, the legal notice and the component licenses are in [NOTICE.md](NOTICE.md). Enterprise features that need a license key are in this repository under the same license; the name and logo are covered by the [trademark policy](TRADEMARKS.md). Contributors sign a [Contributor License Agreement](https://github.com/neo-stk/.github/blob/main/CONTRIBUTING.md#contributor-license-agreement).

NeoDesk is created and maintained with the assistance of AI tools.
