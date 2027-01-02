## [Unreleased]

### Changed
- _(none yet)_

---

## [27.1.1] — 2027-01-02

### Added
- Requests for an ID that another device had have the mark **Former ID** in the waiting list, with the date that device gave it up.
- An invite or a quick support session for such a computer puts its request into the waiting list. After the approval the same invite works.
- The rule pack for Wazuh has two new rules, for an ID that was released.
- Ping, the TCP and certificate checks and the DNS tools take international names, such as `bücher.example`. So do ping and TCP targets in network monitoring.

### Changed
- An ID that another device had is given out again only by an administrator, so that what still names the ID doesn't lead to another device.
- Registering many new computers, deleting a computer for good and changing its ID take less time, above all with SQLite.
- On PostgreSQL the server no longer waits for a table at every start to add columns it already has.
- The log names a number setting the server can't use, such as `RELAY_PORT="many"`, and the value it keeps.

### Fixed
- A computer whose new key is refused shows as offline also when it has never connected before.
- Long help requests, chat messages and work reports in Russian, Chinese and other scripts are no longer refused on PostgreSQL.
- On PostgreSQL, a webhook, channel message or synced ticket is no longer sent again and again when the other side answers with characters the database refuses.
- One device with broken system information no longer empties the device list of the apps.
- Mail servers with an international name, such as `mail.bücher.example`, pass the certificate check.
- In a remote session, the top bar sits right below the "viewing as" bar and no longer covers the session's toolbar.
- An error without a text of its own shows a general message instead of its key.

---

## [27.1.0] — 2027-01-02

### Security
This release closes security problems in the server. Advisories with the details follow, so that you have time to update first.

### Added
- **Repair a damaged database** (SQLite): when a table can't be read, the **Backups** page repairs it, and so does `neodesk-server repair-database` when nobody can sign in. On the VM it is **Check the database** on its screen. The damaged file stays until you delete it, and the last backup that still has the rows is kept (#1630, #1636).
- **MeshAgent computers can ask first:** with a switch on the mesh group, the person at the computer has to allow every desktop, terminal, file session and port relay. It is off (#1655).
- **VM image:** when the backup before an update is incomplete, the update page offers to go on once without it, and says what you would lose (#1466).
- **Companion releases** can be removed by themselves, and on Docker an update's backup leaves them out (#1492).
- The server events note when an administrator allows or withdraws the server on a computer. The apps report it from their next version on (#1512).
- **Ready for the next apps:** rules for file transfers under **Data protection** (#1464), **Device verification** with a computer's security chip (#1465), and DNS servers and the proxy from the console on Linux Desktop and on a Mac somebody is signed in on.

### Changed
- The menu shows long names in full, and file fields speak the console's language.
- 1,151 corrected texts in 25 languages.
- A role with **Open a shell on devices** but without **Connect to devices** opens the terminal in the console, and the files of devices without a desktop.
- The update page says that the server is downloaded, not compiled, and why a check failed.
- HTTP and HTTPS checks in network monitoring and the network tools, and the SAML metadata address, take international names, such as `https://bücher.example`.
- `neodesk-server check` says what is wrong with a certificate and what to do about it.

### Fixed
**Devices**

- A device whose ID changes keeps its custom fields, inventory, app usage, tickets, chat and recordings.
- When a device is deleted for good, everything that belonged to it goes with it. Another device that later gets the same ID starts from scratch.
- A computer that has just joined shows as online only once its app has connected, and one that went offline stays offline (#1476).
- A reinstalled computer shows as offline while its new key is refused (#1420).
- A device shows as offline as soon as its MeshCentral or CDAP agent disconnects (#1485).
- A computer that waits for approval is noted once, not with every request (#1431).
- The hardware inventory lists computers with NeoDesk Desktop too, and says when there are more than it shows.
- **Update now** ends at once on a device that has the newest version.
- The screen lock works on a managed Linux desktop that can't be isolated (#1475).

**Starting and updating the server**

- After a power cut, devices could only connect a minute and a half after the server had started when the network's name server wasn't back yet.
- In Docker without `RELAY_SERVERS`, the server starts at once when no name server answers, and clients keep the public address it found last.
- The server and the console start with a damaged table, and the page that needs it names it.
- An update from the browser counts the database and the uploads before it starts, and says when the backup may not fit (#1540).
- After a Docker rollback, the next update replaces an unchanged `docker-compose.yml` again (#1501).
- The installer sets up PostgreSQL on a system without `sudo` (#1542).
- On Windows without the installer, a new server key and API key are for administrators and the server only.

**Backups**

- On SQLite, opening the **Backups** page could make the server lose its latest changes at a power cut, when another program had read the database file in between.
- The off-site backup has every ticket and chat file its database names.
- A weekly backup stays on its weekday when the clocks change.
- A restore says when a backup file was not copied whole, and names the setting when it is too large.

**Automation and fleet**

- A fleet task or workflow step runs once, also with several servers, when the clocks change and after a retry. Results stay when many computers finish at the same time.
- Printers, drives, DNS servers, VPNs and proxies are sent again after a reinstall and until they are in place. What a computer couldn't remove is listed on its **Overview** tab (#514, #1453).
- Alert rules for one device follow it to a new ID, and webhook events wait when the database can't be read for a moment.
- A failed import of a Companion release is tried again after 5, 15 and 60 minutes (#1549).

**Remote sessions in the browser**

- Clipboard, touch and file transfers stay with the session they belong to, and a closed tab stays closed (#1490).
- **Block user input** follows what the computer answers. It and **Privacy mode** are greyed out when the computer doesn't allow them (#1551, #1623).
- A session starts only once its recording rule is known.
- The RDP viewer says why the server refused a target and which setting to change (#1432).
- The screen and the video of an IoT device follow its recording rule, as its terminal does.
- When a relay node can't reach the other node, the client hears it at once instead of after 30 seconds.

**Console and sign-in**

- Lists that can't be loaded say why and offer to try again. They looked empty before.
- Chat replies, ticket drafts and unsaved settings stay when something else is saved or fails.
- A console that has just connected no longer misses a chat message.
- Two saves of the connection settings at the same moment no longer lose one. `neodesk settings enrollment-set --mode locked --require-approval` keeps the server locked.
- The app says so when somebody declines a provider sign-in in the browser (#1434).
- The setup guide's address step waits until somebody sets the address.
- The relay page shows a server set to relay only as such when its health check fails.
- A query that repeats one parameter many times costs the server no more than any other.
- A relay node's enrollment string stays usable when the database fails while it joins (#1443).

---

## [4.3.7] — 2026-12-31

### Security
This release closes security problems in the server and its installers. Most of them need an account, a joined computer or access to the server's machine.

Advisories with the details follow, so that you have time to update first.

### Added
- **NeoDesk Headless 1.8.0 updates itself** when an organization's policy switches on **Update NeoDesk Headless automatically**. It is off. **Update now** on the computer's page asks for one update. Both wait until no session or task is open. A computer that can't reach GitHub gets the update from your server, and the **Hardware** tab says how the update stands (#1340).
- **Alert rules on idle time** for computers with app 1.8.0 that share it. The policy **Share idle time with the server** switches that on or off for an organization. A rule takes at least 10 minutes.
- Disk rules look at the fullest disk of a computer with app 1.8.0, and leave USB disks and network drives out. For older apps they take all disks together, and the alert says so.
- The console says when a computer waits for its administrator's **Allow**, on its page, in its access policy and for tasks.
- `neodesk settings connection-mode-set` has a flag for each setting, and `neodesk settings enrollment-set` for its three switches.
- The SDKs for CDAP devices are packages now: `pip install neodesk-cdap` and `npm install neodesk-cdap`.
- Ready for the next apps: recordings that arrive encrypted and go on after a pause.

### Changed
- On Linux, the installer itself runs the server's program as the account `neodesk` too, no longer as root, and checks releases with OpenSSL. On the VM image, the program belongs to root.
- On Windows, the server checks who may change a folder that no setting names.
- An account that isn't server-wide picks notification channels without a limit and those of its own organizations and device groups. A saved rule or workflow with another channel stays as it is: a workflow run leaves that channel out and says so, a rule still sends it the alerts of the channel's own devices.
- A mail with collected alerts or a summary that the mail server refuses is sent again to that person, for up to three days.

### Fixed
**Backups**

- A backup that can't read a table keeps everything else, ends in `-incomplete` and names what it lacks. It stops an update and doesn't count for the number of backups to keep. A restore says what is missing before it starts.
- Files with long names are in the full backup under their own path.

**Devices and updates**

- Turning on approval for Companion updates keeps the release Production is pinned to.
- The release folder offers its newest version, and the Companion with its own.
- Approving several service keys checks all of them before the first is approved.
- On PostgreSQL, two people who put the same device into different groups at the same moment no longer leave it in both.
- **Join requests** says when a part of the list could not be loaded.
- A computer that can't say whether its screen is locked shows **not known** instead of **failed**, once its app reports it.
- **Unblock** is there again after a new quick support link.
- Pairing names an IPv6 server in full.
- Installers are served from a data folder below a hidden folder, and only downloads that start are counted.
- A day's availability goes from midnight to midnight, also when the clocks change.
- The connection mode can be saved in the console on a Linux install made by the installer (#1462).
- **Open a shell on devices** is enough for the terminal in roles that also may see remote access, such as Technician (#1514).
- A Companion package the server builds itself no longer fills its memory (#1468).
- The update page follows a running update when a proxy cuts off the request, and says why one failed.
- VM image: **Restart now** during an update restarts the VM after it.
- Going back to the previous version works on file systems without hard links too.

**People and sign-in**

- SCIM: a new first and last name are taken when both are sent. The work address stays when the identity provider adds, changes or removes another one. An account without a display name gets its full name.
- The notice that an account ends soon is sent again when the mail server was down.
- An issuer address with a space or another escaped character is asked for as it was entered. Saving an issuer checks all its addresses.
- A picture you uploaded stays when single sign-on brings one, and a new picture shows at once.
- The export and the erasure of personal data stop with an error when a table can't be read.
- The first setup says in your language why a password is refused, and goes on to the sign-in form when it is done.
- The directory's bind password and the device password of an address book are kept as they were typed, with their spaces.
- `neodesk.ps1 -ResetPassword` sets the password it shows, also in a UTF-8 console.

**Help requests**

- Everyone on a device group's access list gets the mail, also with more than 100 accounts.
- For an account that sees only some computers, the list looks through the newest 500 requests instead of 200.
- The trends report counts the newest 500 requests instead of 100.

**Automation, reports and recordings**

- Finished commands show up when the list is filtered by status.
- The activity report counts a device once per app on PostgreSQL, and the security report names the full number of audit entries.
- Limits you typed on the **Responses** tab stay when you filter the log or save another part.
- A computer keeps its recording rule while the server can't read it.
- A terminal in the browser doesn't start any more when the account can't read the recording rule. Before, it ran without a recording, also with **Always**. That happened to accounts with **Open a shell on devices** but without **View devices**, in 4.0.0 to 4.3.6. Missing recordings can't be made up for.
- Behind a reverse proxy named in `TRUSTED_PROXIES`, unattended access and the name of a caller work on ports 21114 and 21121.

**Remote sessions in the browser**

- The **Map** keyboard mode types the right keys on a Mac.
- Terminal and file transfer: when the device asks for a two-factor code, the page says why the connection ended.
- Port relays: none stays open after its sheet closed or **Connect** was pressed twice.
- A session that has to be recorded doesn't start when the server can't read where recordings go. Before, the recording went to the default folder.

**IoT devices and bridges**

- A file request carries its path, and a transfer shows as done or failed when the device answers.
- The Windows key and Alt+Tab reach the device, and a session reconnects when the video format changes.
- Bridges for Python and Node.js stop at once and reconnect quickly after a connection that worked.

**Billing**

- A session or maintenance window that ends after midnight shows its end date in your time zone.
- The included minutes entered for a new package of a device group are saved.

**Wazuh**

- One agent that doesn't answer no longer stops the sync of the others. The next sync asks it again, and **Sync now** does at once. After two misses in a row NeoDesk waits an hour or longer (#1470).
- Response actions that failed, were refused or expired reach Wazuh as `failure` now. Before, each of them said `success`. If a rule of your own looks at `neodesk.event.outcome`, check it.
- Setting up a connection goes on when Wazuh is busy or has just started.
- An install goes on with an agent that Wazuh registered too late, when it is certain that NeoDesk asked for it (#1472).
- A connection keeps its device fields and events when its organization can't be read for a moment.
- The pack installs on a master with a commented-out worker line.
- An agent upgrade ends after 30 minutes, also when its result can't be read.
- The time filter of the alerts uses the clock the list shows.

**Console**

- A page whose files didn't arrive loads again by itself instead of blaming the server (#1518).
- **Toolkit** and **Server management** show processes and disks in Docker and on new Windows versions.
- A wrong background size, a blank network target and unsaved changes to a configuration file are named before anything is lost or saved.
- **Toolkit** shows the server's log on Windows and in Docker.
- Sharing a start dashboard with one role keeps those of the other roles.
- Network checks: with more than 500 targets due, every one is checked in turn.
- NeoPBX: the contact search finds people by their full name.
- **Chat:** a computer without power or network shows as gone, **Seen** shows in team conversations, and new messages that can't be read are reported instead of showing the old list.

**Installers**

- Kubernetes: a new pod gets visitors only once its console answers too. During an upgrade with several replicas some of them were refused for a few seconds.
- An update on a nearly full disk no longer leaves half a program behind that takes the server down. If that happened to you on Linux, delete `/opt/neodesk/neodesk-server.prev` and run `sudo systemctl restart neodesk-server`.

---

## [4.3.6] — 2026-12-30

### Security
- This release closes holes in the Windows installer, in restoring a backup, in guest links, in the CDAP port's sign-in, in what server admins may change and in the limits of accounts that see only some devices. Most of them need an account, a joined computer or an account on the server's own machine.

Advisories with the details follow, so that you have time to update first.

### Added
- **Zammad ticket sync**, under **Settings**, **Integrations**, **Ticket sync**: tickets, public replies, internal notes and files go both ways between NeoDesk and Zammad. A public reply an agent writes in Zammad reaches the requester by mail or on the computer. Importing new tickets from Zammad is off until you switch it on. Imported tickets have no device, so on a server that keeps **Tickets without a device are for everyone** on, every account sees them.
- **Tickets without a device are for everyone**, under **Settings**, **Device defaults**. Existing servers keep it on. New installs start with it off, and then an account limited to some devices sees only its own ones of these.
- Automatic isolations have a cap for each organization (10 an hour), besides those for a rule (5) and the whole server (50). All are on the **Responses** tab.
- **Clear single sign-on link…** on an account's page, for a person the provider made anew. On the server: `neodesk-server signon-address --clear-link ACCOUNT`, or `--all`.
- The installer for Linux asks for the address of a reverse proxy on another machine.

### Changed
**Sign-in**

- Single sign-on finds an account also after the person's name or address changed at the provider.
- After 10 wrong two-factor codes in an hour, or 60 in seven days, an account's codes are refused for a while, from every address. The sign-in page says when they work again. Passkeys and recovery codes still work.
- SAML asks for the console's address before you turn it on.

**Backups**

- Restoring a backup signs everyone out. On the same server, what you revoked, disabled, removed or used up since the backup stays that way. Accounts deleted since come back disabled.
- An off-site PostgreSQL backup is restored without `psql`.

**Sessions and recordings**

- A guest link ends when the account that made it is disabled, may make no links any more or no longer sees the device. Each time the viewer connects is a use, a reload too.
- The guest link of a MeshCentral device is in the list of guest links and can be taken back.
- An RDP or VNC target asks for its password again after a new host, port or protocol. Trusting another certificate in place of the first needs the right to edit the target, and so does testing one.
- Once the recording storage is 80 % full, a computer whose recordings take more than its share can't start another one. The recording settings show which one it is. With the rule "always", its new sessions are refused.
- One computer can move about 8 GB of files an hour through the console.

**Devices**

- When a computer brings a new key, the console shows its fingerprint, the address it came from and whether another key waited before it. Approving it deletes the sign-in saved for that device.
- Enrollment tokens, installers, invites and site pins keep to the folders and organizations open to an account.
- Fleet tasks, workflows, billing, reports, Data Guard and the Wazuh lists show an account the devices it may see, on the API's port too.
- A computer can send 5 help requests a minute.

**Tickets and Wazuh**

- A mailbox takes 200 new tickets and 1 GB an hour. More mails wait there and are read later, replies too.
- A reply that is tied to a ticket only by the number in its subject begins with a note that the sender wasn't checked.
- A rule with too many Wazuh alerts pauses only for the connection and organization they come from.

**Add a computer**

- On Linux the one-line install installs NeoDesk Desktop from its package. A computer that joined with an earlier line keeps its ID and settings. openSUSE gets its own package. NeoDesk Headless stays where it is installed.
- Systems without apt, dnf, yum or zypper, Arch for example, can't install with the line any more. It says what it needs and changes nothing. NeoDesk that is there already stays and joins.
- When the console's address is http, the join commands for Linux, Windows servers and Macs name the server's key.

**Installers**

- `neodesk-docker.sh` takes a release's image by its signed digest.

### Fixed
- The one-line install of NeoDesk Desktop works on a Mac (#1480), and on a new Debian or Ubuntu that has no package lists yet (#1482).
- A session that runs when the server stops is billed up to that moment.
- Exports of billing sessions and work reports hold up to 5000 rows and say when there are older ones.
- Updates from the browser work on Docker hosts without Python.
- **NeoDesk Companion:** tickets and messages work when the app's API address is `https://<host>/client-api`, and on port 21121 of servers without Docker. If your reverse proxy has a rule of its own for that, it can stay. Computers you approved by hand at such an address were online without tickets, messages and policies; they get them by themselves after the update. The question before a session names the caller on these addresses too, except on port 21121 behind an HTTPS proxy (#1493, #1503).
- **Fleet:** a workflow that starts another one runs each script on its own devices. Before, the second workflow's devices could get the first one's script. If you chain workflows, look at their last runs.
- The Modbus bridge refuses a value outside the slider's range.

---

## [4.3.5] — 2026-12-28

### Changed
- A full backup that can't read the whole database fails and says why, instead of leaving tables out. That goes for **Back up now**, the scheduled backup, the download and `neodesk-server backup`. Updates, uninstalls and moves to another database stop there, also in the installers (#1449).
- Uploads of recordings have a limit of their own: 240 a minute for each computer and 6000 for each address (#1454, #1455).
- On the VM's own screen, setting a new password for a name that doesn't exist asks before it makes a new administrator (#1435).

For scripts that use the API:

- `PUT /api/strategies/{guid}/status` takes `true`, `false` or `{"enabled": …}` and refuses anything else. `{"enabled": true}` used to switch the rule off (#1436).
- `PUT /api/chat/groups/{id}` leaves a field as it is when the call doesn't name it. A call with only a name used to remove all members. An empty name or list is refused (#1452).
- `GET /api/devices` leaves no devices out with a page size over 1000 (#1436).
- A bulk change of a device field without a value is refused. It used to clear the field on every device (#1436).

### Fixed
**Backups and restore**

- A scheduled backup without a time of day (**No set time**, the default) runs by itself. Until now it never did before somebody had clicked **Back up now** once (#1461).
- A table that belongs to another program in the same PostgreSQL database doesn't get in the way of a backup (#1457).
- A time limit for statements on the PostgreSQL role no longer cuts tables out of the backup (#1459).
- **Windows:** the installer's own backup works with a database over 2 GB. Before, it failed there, removed the copy and still said "Backup saved" (#1449).
- **Docker:** a restore checks the backup before it empties anything, and NeoDesk starts again when a command ends early (#1449).
- **VM image:** **Go back** restores a complete copy of the database (#1449).
- A settings restore names the groups and rules it couldn't bring back (#1449).

**Lost data**

- A name, tags and device groups given while approving a computer are kept until it connects (#1451).
- Recordings no longer break off when several computers or supporters behind one address record at once (#1454, #1455).
- A mail to the ticket mailbox is no longer lost when the server restarts while it handles it. A ticket keeps its comments and files when deleting it fails, and one from a computer is stored with all its files or not at all (#1448, #1451).
- An address book the server can't store is an error for the app instead of a success. Two apps that change the same personal address book at once both keep their changes (#1436, #1447).
- A full disk no longer empties the settings file `.env` and the keys in it (#1451).
- Own dashboards, badge texts and device access policies are no longer overwritten after they couldn't be loaded. New recovery codes stay on the page, and chat drafts, files and replies stay when a message has to be sent again (#1447, #1452).
- A new logo no longer deletes one that a saved branding profile still uses, and the list of who turned notification mails off is never lost (#1451).
- A short database failure no longer replaces the MeshCentral groups. A damaged MeshAgent key file is left alone, and the log says what to do (#1425).

**Done twice or not at all**

- A double click on **Run now** starts a fleet task once. A command that the console answered with an error is no longer run on the device (#1446).
- **Windows:** one key in the installer's menu could start its entry twice, the database migration among them (#1448).
- An alert starts its workflow also when the database failed for a moment, and acknowledging it sends its event once (#1442).

**Devices and people**

- Numbers in fields follow your number format, and a limit under 1 Mbit or 1 GB is kept. A list that can't be loaded says so instead of looking empty (#1437).
- Assigning devices to an organization works for all of them or for none (#1436).
- MeshCentral agents: several commands run side by side, a device can be woken by the addresses its agent reports, and a key or mouse button is let go when the viewer loses the focus (#1441).
- Sending a command says that the server can't be reached when that is the reason, instead of "Unknown device" (#1442).

**Audit log**

- The check no longer reports a change when the database fails or old entries are being deleted. An export that breaks off fails instead of looking complete. The search finds names with capital umlauts on SQLite (#1442).

**Server, relay and clusters**

- Importing a new Companion release needs little memory. Before, it took over 1 GB, and a small server could restart every one to two minutes after each new release (#1463).
- **VM image:** the menu on the VM's own screen (network, time zone, new password) opens (#1435).
- `neodesk` commands with two or more arguments work again, `neodesk-server check` passes with HTTPS on your own domain, and commands on the server say which database they use when `DB_TYPE` and `DATABASE_URL` disagree (#1439).
- The connection mode saved with a hand-written systemd unit takes effect at the next restart, or the page says what is missing. IPv6 addresses are shown and announced correctly (#1445).
- One unblock is enough for a network that was blocked twice, and an entry taken out of the blocklist file is gone after a reload (#1444).
- Clusters: a device that reconnected to another server stays online, and two servers that add a relay or a rule at once both keep theirs. Tested with Redis and PostgreSQL, not with a session over two servers (#1444).
- `neodesk-server migrate` works with a `#`, `?` or `%` in the path (#1451).

**Adding computers**

- The one-line install for Linux installs NeoDesk Companion with its libraries and its service, and the computer joins. Before, it stopped with "neodesk: not found" on a computer that never had NeoDesk (#1477). It also changed the owner of system folders; now it leaves them as they are and puts right what it changed before.

---

## [4.3.4] — 2026-12-26

### Added
- `neodesk-server signon-address` shows or enters the email address of a single sign-on account, with `--domain` for all accounts without one at once.
- The overview and the server's log say how many accounts need an email address before they can sign in with single sign-on. They say it after the first sign-in without a user name from the provider.
- `neodesk device-tokens create` can make rollout tokens that many computers join with (`--kind rollout`) (#1406).
- For an RDP computer with a certificate nobody vouches for, the viewer shows the fingerprint and asks whether you trust it (#1417).

### Changed
- Signing in to the desktop app through single sign-on shows in the browser which computer asks. You allow or deny it there. The apps need no update.
- An account with only the right for team chat no longer has the chat in the viewer of CDAP devices. It needs the right for support chat.
- The list of printers, network drives, DNS, VPN and proxy settings shows an account which entries it can change.
- An administrator can change the email address of another person's OpenID Connect or SCIM account. With mail set up it counts once the link in the mail was opened.
- Every refused single sign-on is in the audit log, with the account and the reason.
- `reset-password` says so when an account signs in with a directory or single sign-on and a password would not help.
- When the database doesn't answer, the API says so (503) and the desktop apps stay signed in. Before, they signed out (#1422).
- A database query on PostgreSQL that gets no connection within 30 seconds fails, and the log names what waited (#1422).

### Fixed
- **RDP and VNC targets** show their screen in the browser and take mouse, keyboard and clipboard. After a wrong password the viewer asks again. Tried with Windows Server 2022, xrdp and TigerVNC (#1414).
- **PostgreSQL:** the server no longer stops answering when many devices report at the same moment (#1413).
- Approving a computer covers its key too. A RustDesk client is online right after the approval.
- A computer on which NeoDesk or RustDesk was installed anew shows **New key** on its page, so that you can let it back in there.
- A computer that changes from UDP to TCP can be reached right away.
- The temporary device of a quick support session is removed after the session.
- Chat uses the same members and rights everywhere, also for files.
- Tags from an address book follow the rights of the account, and a removed device comes back with the tags it had.
- Updates from the console finish on servers where the first start of the new version is slow, and go on when the browser is closed (#1415).
- **Docker with PostgreSQL:** `neodesk-docker.sh reset-password` sets the password in the database the server uses. Before, it could put it into an unused SQLite file, and signing in with it failed (#1430).
- Off-site backups work with `pool_max_conns` in the database address (#1422).
- Compliance: a device that only reported its software no longer shows a perfect score. The page says that there was no scan yet. Devices that have such a score already get the right one with the next daily scan (#1418).
- When a session with a MeshCentral agent can't be recorded, the viewer, the log and the audit entry say so. The session goes on (#1418).
- The switches for automatic isolation and the sign-in ban show the stored state again when saving fails, and a device's shell user can only be saved once the stored one has loaded (#1418).
- Clusters and relay nodes: the memory no longer grows with every session handed over and every failed connection (#1418).
- When the mail about viewing NeoDesk as a user can't go out, the log says why (#1418).
- Importing a Companion release refuses an archive with a `custom.txt` at its top too (#1418).
- The REST bridge says when it needs `http.webhook_host` for senders on other machines (#1406).

### Security
- This release closes holes in how computers join, in the sign-in with single sign-on, in the chat and in the limits of accounts that see only some devices. Some of them need no account.

---

## [4.3.3] — 2026-12-25

### Added
- A managed Mac can open a terminal and send files while nobody is signed in, off by default. It takes effect with a later version of the apps (#1283).
- Under the oldest key exchange, **Version 2** (quantum-safe) can be required now. It needs Desktop, Headless or Companion 1.7.1 on every computer.
- The server events show when an audit record of a computer was too large for the server and is missing, one entry per computer and hour with a count. Needs the next version of the apps (#1389).
- The audit log has an entry for every sign-in the console refuses, also for single sign-on and passkeys (#1402).
- The account history shows an invite that was sent again, a changed name and sessions an administrator ended (#1409).

### Changed
- Single sign-on (OIDC and SAML): the role of a person's mapped group always counts, and the default role only applies when no group matches. People whose default role was higher than their group's role get the group's role at their next sign-in, so check your group mapping before the update (#1402).
- Enrollment tokens and API keys refuse a negative lifetime (#1394).
- Client features and remote control taken away from an account count for open sessions within seconds (#1396).
- The console asks for a stored password, token or header value again when the address of that mail server, webhook, notification channel or NeoPBX changes (#1396).
- A session uses only a relay that the network rules of both organizations allow, and is refused when there is none. A stored rule that isn't valid is in the log (#1403).
- Ended sign-ins of the desktop apps are deleted after 7 days and finished device commands after 90 (#1395).
- Removing your email address asks first and wants your password (#1405).
- The console asks for the directory's or identity provider's password again when the address in the LDAP or OIDC settings changes, or when encryption or the certificate check is turned off. The general config API no longer takes `ldap.*` and `oidc.*` keys and names the right route (#1407).
- Behind a reverse proxy (`TRUST_PROXY`, `TRUSTED_PROXIES`), enrollment, pairing and the other public requests are counted per client, no longer all together (#1407).
- `neodesk mcp` shows the person every value a command sends when it asks, and also asks before changes to SAML, passkeys, password sign-in, address book members and a device's access policy (#1408).
- Wazuh and other event targets get wrong second factor codes of the apps as sign-in events, like those of the console (#1408).
- The installers check the SHA-256 of the Go archive, and hand the PostgreSQL password to other programs in the environment, not in their arguments (#1408).
- When the storage keeps the files of a deleted recording, the server tries again until they are gone. The recording itself disappears from the console at once (#1409).
- The data protection page says that no app applies its policies yet (#1409).

### Fixed
- Computers with long names, a folder or a token can register: the server takes registrations up to 8 kB, 1 kB until now, and says so when one is larger. Audit records may be larger too (#1380).
- Companions without an update group no longer show "Automatic updates" while approval before rollout is on; the page shows the approved release and how far each one is (#1379).
- Devices that can't use UDP keep their connection to the server instead of starting it anew every 19 seconds (#1381).
- The switch for the mail about a changed password can be saved (#1402).
- Blocklist file: spaces and capitals around `id:` are read, and a line that is no entry is named in the log (#1403).
- A device keeps its second factor, key, notes and mesh group when its ID changes (#1395).
- The chat settings say when they can't be read, and saving changes only what you changed (#1405).
- Text typed into a field of the viewer page stays out of a MeshCentral session (#1405).
- LDAP and single sign-on: the settings page says when the stored settings can't be read, where it showed defaults before, and sign-in keeps the settings it has until they can be read again (#1407).
- Deleting a device names the linked devices that could not be deleted with it (#1407).
- The audit log names the person for actions on MeshCentral devices and agents, and the account and device for invites and device keys (#1407).
- Cancelling a response action says when it was too late (#1407).
- `neodesk logout --revoke` ends the saved token at its own server, whatever the environment names (#1408).
- An ended support session stays ended after a restart (#1409).
- Erasing a person also takes their name out of the audit log where a sentence ends with it (#1409).

### Security
- A managed Mac's isolation no longer depends on what the app of the signed-in person reports: the background service always hears its state from the server (#1400).
- A computer that is blocked or isolated can't change its own ID, and its background service has request limits of its own (#1404).
- Single sign-on: an empty name claim counts as missing, and the verified email address or the ID of the account is used instead. Without either, the sign-in is refused (#1402).
- Accounts limited to some devices see and use only those devices everywhere: chat, address books, help requests, CDAP devices and alerts, remote targets, alert mutes and the organization page, on the console and on the API port. When the server can't read what an account may see, it answers with an error instead of showing too much (#1395, #1399, #1401).
- A device that loses a tag also loses the access that tag gave (#1399).
- Tasks and scripts for a tag run only on devices with exactly that tag (#1395).
- API tokens: every console address goes through the token's rules, however it is written (#1394).
- A known device without a stored key needs its device token or an approval for its first one (#1394).
- Recording uploads need the device's token before anything is read, and only as many run at once as the server has room for (#1396).
- MeshCentral agents open a session only to the server's own certificate. Behind a reverse proxy set MESH_WEB_CERT_FILE; the log says when no certificate is known (#1403).
- RDP and VNC targets take any letter in a name or password. The picture came with 4.3.4. Accounts limited to some devices open only the remote targets they may see, also through the API (#1405).
- A pairing or invite code admits exactly as many devices as it was made for, also when several ask at the same time (#1407).
- Accounts limited to some devices can't take a device out of a folder, tag group or field group that is closed to them. An address book's tags go only to devices the account may see (#1407).
- An organization's policies change only through the policy route; its general settings refuse them (#1407).
- REST bridge: webhooks need a secret (`http.webhook_secret`), and the bridge listens only on its own machine unless `http.webhook_host` says otherwise. Set both before you update the bridge (#1408).
- A recording that has ended stays as it is: the app can't change or remove it any more (#1409).
- The console's file browser, transfers, tickets and restores judge a link by the place it points to, also when nothing is there yet (#1409).
- Wazuh: a connection is stored together with its agent group, and without a group it reads and shows nothing. A sync stops when it can't tell which agents still wait for their group (#1409).

---

## [4.3.2] — 2026-12-25

### Added
- Two computers behind home routers can connect directly over UDP when **UDP hole punching** is on in the caller's app. Until now these sessions went over the relay. It takes effect with a later version of the apps (#1313).
- An organization's policy can block IP ranges: nobody connects from them, also when they are allowed. It takes effect with a later version of the apps (#1299).
- **Companion updates:** the source new versions are imported from (GitHub, a folder or a mirror), a fixed version, and a hold until somebody approves (#1239).
- The new server of a computer that moved can take over or remove the Wazuh agent its former server installed (#1256).
- An administrator approves the key of a managed Mac's background service before it gets tasks that need administrator rights. It takes effect with a later version of the apps (#885).
- A managed Mac's page says when its app was deleted while its service still runs. It takes effect with a later version of the apps (#1285).
- Devices with a NeoDesk Headless older than the newest release are marked, on the device's page and as a filter (#1340).
- When a network has too many relay connections open, the server tells the app the reason. It takes effect with a later version of the apps (#1290).

### Changed
- From the first release of 2027, versions are year, release and fix: `27.1.0` is the first release of 2027, `27.1.1` a fix for it.
  The server and the apps of a release share the first two numbers.
- An account that is limited to some devices sees only the entries about its devices in the audit log.
- The session events for webhooks, syslog and Wazuh say where a tunnel leads and, at its end, how many connections it carried, once the device's app reports it (#1290).
- A computer with a MeshCentral agent that waits for approval keeps one connection open and comes online right after **Approve** (#1348). Commands, terminal, files and desktop wait until its agent is ready, or say that it isn't yet (#1351).
- At most 1000 computers can wait for approval at once. An app that finds the queue full asks again later.
- **Add devices**, **Servers** says that NeoDesk Headless doesn't update itself, and how to update it (#1335).

### Fixed
- A desktop, terminal or file session with a MeshCentral agent carries only the kind of data it was opened for, on the server side (#1333).
- Computers with an unmodified MeshCentral agent can be controlled: commands, terminal, files, desktop, port relays and power actions (#1333).
- The remote desktop of these computers shows screens with a photo or much detail too, keeps its proportions, and **Scaling** works. View only links show it as well (#1333).
- **Files** works with these computers: folders open, files arrive whole in both directions, and a broken transfer says so (#1333).
- MeshCentral agents on Windows connect. The server refused their signature (#1333).
- The terminal of these computers works on Linux and Windows, with the window's size. Agents on Windows have no terminal module, so the server sends MeshCentral's unchanged with the agent core (#1333).
- Tasks run on a computer that moved here from another server or after a backup was restored. The app could take a new task for one it had already done (#1256).
- Accounts with the role **Pro license (client API only)** can sign in to the client API through the console's address too (#1369).

---

## [4.3.1] — 2026-12-24

### Changed
- In Docker and on Kubernetes, port 21121 gives other computers only the routes the apps and RustDesk clients need, as the Linux and Windows installs do on 21114. A script on another computer, or on the Docker host itself, that calls the whole API with an API key needs an API token of the console or its address in `API_ALLOW_FROM`. Metrics keep working with `METRICS_TOKEN` and `METRICS_IP_ALLOWLIST` (#1332).
- Running a command over MeshCentral's control socket needs the terminal permission (`mesh.terminal`), which technicians and server admins don't have by default (#1325).
- The server keeps the time of audit records that a computer sends up to 7 days late, 48 hours until now. It takes effect with a later version of the apps (#1309).

### Fixed
- MeshCentral's control socket keeps to the devices an account sees and checks the account again on every action (#1325).
- Going back a version on Docker with `--postgres` restores the PostgreSQL database too, not only the files (#1320).
- Connections between the same two computers that start at the same moment are recorded one by one, and very short ones are recorded too (#1327).
- The user sheet says which other devices an account sees while device visibility is Open (#1319).
- The Wazuh pages show the usual page for accounts without access (#1321).

---

## [4.3.0] — 2026-12-24

### Added
- **Add a computer** opens with the download of NeoDesk Companion and an invite link ready to copy. Lifetime, number of uses and mail are under **Options** (#1187). Invite pages and mails name the app that is downloaded (#1188, #1189).
- NeoDesk tells the admins and the integrations about unusual activity: a raised role used at once, sessions to many devices in a short time, a first task on many devices, and a broken audit log. The thresholds are under **Settings**, **Integrations & mail**, **Log forwarding** (#902).
- Owners and admins of an organization define its device fields on the organization's page (**Manage**, **People**, **Organizations**, **Device fields**). They need **Edit device fields**, which technicians have; fields of the whole server and of other organizations stay with the server's admins (#983).
- Accounts with **Manage organization users** make a member an organization admin, and take it back, in the member's menu on the organization's **Users** tab. It works for console accounts, not for client sign-ins, and is in the audit log (#983).
- NeoPBX link: extensions are set per account in the NeoPBX sheet, and a person's page shows their phone number with a call button (#926, #927, #928).
- The ID server and the web viewer speak a quantum-safe key exchange, and the server opens computers' reports and seals saved sign-ins and device passwords the same way. The apps follow in a later version (#729, #730, #731).
- The server signs the rules a computer follows and its answers about a caller with its key. Later app versions check them, see `docs/signed-answers.md` (#1296).
- A computer that is online but sends no reports says why on its page, and what to do (#731).
- The server names the caller for the app's **Allow** prompt, also when unattended access is refused (#1184).
- The server's own audit events go to webhooks, syslog and Wazuh too (#973).
- An event about a device goes to the integrations of every organization the device is in (#1193).
- A relay node reports the client connections it refuses with their address and the reason, as the server's own relay does. They go out as `security.relay_refused` with `reported_by` `node`. Relay nodes need this version too (#888).
- Access rules and Wazuh connections can switch on the device audit file on macOS and on Linux desktops too (#925).
- On a Wazuh cluster (4.13 and later) NeoDesk sees by itself when a node has reloaded the content pack (#1242).
- Macs with a managed Companion can take fleet tasks that need administrator rights, with a later version of the Companion (#885).
- `licenses.txt` holds the license texts of the Go modules in the server (#1250).

### Changed
- On SQLite, saves no longer wait for the disk while they block other saves, so a slow disk doesn't freeze the console. A power cut can lose the last seconds of saves but never damages the database (#1127).
- The key that protects computers' reports is no longer in the database in plain text, is in no console backup, and is renewed every week (#731).
- A device in several organizations follows the policies of all of them. Where they differ, the strictest value counts (#1026).
- The limits per address tell known addresses and approved sessions from unknown ones: a known address gets 60 times as many connections (`SIGNAL_RATE_LIMIT_PER_IP`), approved sessions 25 times as many (`RELAY_MAX_CONNS_PER_IP`). An IPv6 address counts by its /64 (#1291).
- Docker installs with a domain run Traefik 3.8 instead of 3.3 (#1249).
- MeshCentral agents: the server's ID in the settings file (`.msh`) has changed, so download the file again before you install new agents (#1011).
- NeoPBX's API token needs `device.view` and `queue.view` for calls that come through a ring group, a queue, a menu or a call flow (#947).
- On/off settings are drawn as switches, and the longest help texts in the settings are shorter (#1288).
- Checks of what an account with limited rights may see and change are stricter.

### Fixed
- A tunnel no longer fails after ten connections in a minute, and more than 20 people or devices behind one address can have relayed sessions at the same time (#1291).
- RustDesk clients and NeoDesk Desktop with **Use WebSocket** on connect through a proxy that sends every path to the console (#1262).
- `/client-api` on the console's port answers on Docker too (#1263).
- The Devices tab opens in apps that reach the server only over the ID server's port (#1266).
- RustDesk clients go back to their own settings when a strategy is unassigned, switched off or deleted (#1261).
- The output of scripts and tasks above about 8 kB arrives (#1258).
- Address book entries show the right system icon in RustDesk apps (#1260).
- NeoDesk Desktop offers only browser sign-in methods that can work (#1167).
- A server set back to an older version keeps refusing outdated apps (#1252).
- A remote session counts from the moment the device let the caller in, and names the account as its operator (#956).
- Repeated reports of a device are stored once, also with several servers (#1137).
- Syslog targets get entries in the right order also when the server prepares several at once (#1227).
- Fleet task events are sent even when the server stops in between (#890).
- The alert history and tickets name the device, and built-in alerts show in the reader's language (#985).
- Incoming calls from NeoPBX show when they come through a ring group, a queue, a voice menu or a call flow (#947).
- Unmodified MeshCentral agents can sign in (#1011) and take a renewed web certificate without a restart (#1217).
- Wazuh: the agent sync goes on when an agent has just gone offline (#1270), refused agent upgrades and an unreachable Wazuh are named as the reason (#1024, #1245), saving a connection no longer blames another change (#1110), sleeping devices don't stop a rollout (#1006), a confirmed isolation no longer shows as pending (#1243), and the dashboards' colours are readable in the dark theme (#902).
- A server of a cluster ends by itself when it is stopped (#1316) and no longer crashes in rare cases while it starts (#1308).
- A server that is stopped right after its start no longer hangs (#1318).
- When a device refuses a connection mode, its page says why in words (#1312).
- Texts that name a menu name the current one, in all languages (#1295).
- Messages show above the incoming call notice instead of covering it (#1235).
- The Windows update no longer names a file for removal that is already gone (#868).

---

## [4.2.1] — 2026-12-22

### Fixed
- Docker and Kubernetes installs pull the image from `ghcr.io/neo-stk/neodesk`: ghcr.io refuses the old name `ghcr.io/neodeskapp/neodesk`. `neodesk-docker.sh` changes the name in existing compose files (#1182).
- `neodesk-docker.sh` says when ghcr.io refuses an expired Docker login, instead of calling the image missing (#1182).
- The update check and in-app updates work again: they refused the download links of the renamed GitHub organization `neo-stk` (#1182).

---

## [4.2.0] — 2026-12-20

### Added
- Pre-built Debian 13 VM appliance images in four formats (`qcow2` for Proxmox/KVM, `ova` for VMware/VirtualBox, `vhdx.zip` for Hyper-V, and `raw.xz`) alongside a signed update bundle (`neodesk-appliance-4.2.0-linux-amd64.tar`) and package manifest (#987, #1181).
- Multilingual no-shell `tty1` console menu for the VM appliance, HTTPS-only port 443 setup with nginx, SSH toggle with public keys, nightly Debian security update window, Admin Home health checks, and one-click updates with automatic rollback and Go back (#987, #1181).
- Safe one-click browser updates and Go back for Docker Compose installs via host systemd units without mounting `/var/run/docker.sock`, plus CLI rollback (`neodesk-docker.sh rollback --yes`) (#1181).

### Fixed
- Propagate binary `ldflags` version into the console configuration and detect the appliance console folder while preserving environment file permissions on update (#1181).

---

## [4.1.0] — 2026-12-19

### Added
- One-click installers for join invites: Windows PowerShell (`GET /join/{code}/install.ps1`), macOS DMG mount/install/detach, and Linux Companion `tar.gz` install with deb/rpm fallback.
- Unauthenticated `download_url` (`/downloads/companion/<tag>/<name>`) on silent-install packages, enabling one-command silent Windows MSI rollout from the console.
- Minimum client version checks with Wazuh on Windows as well (#1018).
- `docker-compose.relay-node.yml` included in release artifacts and manifest (#851).

### Changed
- NeoDesk Companion is now the default client for join onboarding, public invite pages, and the Home setup widget, with per-OS/format fallback to NeoDesk Desktop and an explicit `?app=desktop` switcher.
- Simplified console navigation and Add devices into 5 tabs: unified Quick setup (inline invite creation, live guide, one-click silent Windows MSI rollout, inline Companion release import, and `/portal` link) and combined Tokens & codes; moved Network tools to Support › Sessions, Automation & Fleet tasks to an Automation section, Scaling into Settings › Server, and added Settings › IoT.
- Compacted the setup guide to show progress, the next incomplete step, and a collapsed disclosure for all steps.
- Updated `README.md` and all 26 console locales, replacing "panel" wording with "console" across locales and the Wazuh audit catalogue (#1116) and correcting Vietnamese `nav.devices_add` to "Thêm thiết bị" (#1021).
- Development builds are numbered as pre-releases of the next patch release (`X.Y.Z-dev.N`) so the in-app updater orders them before the release (#1108).

### Fixed
- Expose `blocked` on pending enrollments and unblock on approval with audit logging (#880).
- Prefer `display_name` in remote viewer metadata (#1122).
- Skip archive build and audit logging on `HEAD /api/settings/backup` (#1084).
- Add a 60s negative cache on `core.FailNoExtension` in NeoPBX routes and keep `StateCache.Get` independent of caller cancellation (#948).
- Ensure `action` and `wave` columns exist on `wazuh_agent_jobs` via idempotent migrations (#1132).
- Reset the server attestation cache after settings or backup restores (#1082).
- Return `503 database_busy` when SQLite is locked during onboard code operations, and check Wazuh alert cooldown read-only before starting a write transaction (#1128); keep quick support working while the database file is busy and avoid holding the writer in idle jobs (#1123).
- Report installer status cleanly when PostgreSQL is configured and `psql` is absent (#850).
- Document `.remote_target_vault_key` / `REMOTE_TARGET_VAULT_KEY` (#852) and add Windows PowerShell restore instructions (#869) in the backup recovery README.
- Follow the console language for relative times even when the Formats locale differs (#966).
- Sort quick-search device and user matches deterministically (#1099).
- Offset the NeoPBX incoming call toast above bottom navigation (#945).
- Map `remote`, `activity`, `security-audit`, and `server-management` access section labels (#1020).
- Remove the redundant `actions` column and enable responsive wrapping on Activity (#1104).
- Tighten responsive container queries, wrapping, and action alignment across Users, Security Audit, Billing, Inventory, Tickets, and Wazuh sections (#1119), plus laptop-width readability for Devices and Client setup (#1130).
- Widen long status columns, wrap status/row notes cleanly inside virtualized rows, and tighten narrow toolbar layout on Devices (#1103, #1131).
- Switch text and background colours together when changing the console theme (#1177).
- Advertise the server's available sign-in methods (#1165).
- Store duplicate device audit reports once (#914) and answer duplicates immediately past the waiter budget while clearing expired nonce slots.
- Report when a port is held by another program on Windows instead of logging a permissions error (#867).
- Document that Linux desktops show the response message window (#977).

---

## [4.0.0] — 2026-12-11

### Changed
- The built-in Remote operator role (technician) gets the support pages
  only: Overview, All devices, Address books, Sites, Remote sessions,
  Help requests, Tickets, Feedback, Chat and Network tools. By default it
  no longer opens Users, Inventory, Network monitoring, the Audit log,
  Security checks, App usage, Reports, Billing, Fleet tasks, IoT devices,
  the Flow builder, Add computers or any Settings tab; it keeps the work
  report after a billed session. The Viewer role loses IoT devices, Add
  computers and the read-only Settings tabs. The routes behind each
  closed page ask the page's check too.
- Inventory and Network monitoring ask View metrics (Inventory also View
  devices), the Flow builder Send commands to CDAP devices, Add computers
  Manage joining or Approve join requests. A super admin gives one of
  these pages, Users, the Audit log, Reports or Billing back by ticking
  its permission for the role under People, Roles and permissions.
- Defining device fields, the server's and every organization's, needs
  Edit device fields together with a server-level role or Change server
  settings; organization owners outside those no longer define their
  organization's fields. Filling in values stays with Edit device fields.

### Fixed
- Where nobody may connect without asking, NeoDesk Desktop no longer
  takes its permanent password (from Desktop 1.6.0), and NeoDesk
  Companion no longer takes the password the console set for it. That
  is an organization in "Attended" whose device has no access rule with
  unattended access on (the commonest case), an organization in "Ask
  always", and a device whose access rule switches unattended access
  off. The one-time password and the person's Allow keep working, and
  sessions already running go on. NeoDesk Headless doesn't follow it.
  The server tells the device in the sealed heartbeat answer, and the
  device panel of a Desktop says whether it takes its permanent password
  (#1017).

---

## [4.0.0-rc.3] — 2026-12-05

### Added
- Settings, Joining, Oldest key exchange: at version 1 the server, the
  browser viewer and new apps refuse apps that know only the old key
  exchange; the page lists the devices it would shut out. Off by
  default. API /api/key-exchange, neodesk settings key-exchange.
- Whoever restarts a device from a remote session hears when it is back
  online: a bell entry, a toast in the browser viewer and, if ticked, a
  mail. A sealed heartbeat's uptime_seconds counts a fast restart too.
- The drive logs: devices report plugged-in USB drives and inserted
  discs (POST /api/nd/resource-policy/events), listed under Activity.
- The rules editor says which systems follow the monitor, disk and usage
  rules.
- --release VERSION (-Release on Windows) names the release a --binary
  file must come from.
- Native Linux installs get the off-site backup's service and timer,
  written with the install's env file; the timer stays off until turned
  on.
- On SQLite the server logs console writes that hold the database for
  more than five seconds.
- The device panel says when an app is too old to report network
  traffic; a user's page names the API token that created the account.

### Changed
- The signal server and the browser viewer seal each direction under its
  own key (key exchange version 1) with peers that offer it (NeoDesk
  Desktop 1.6.0-rc.4, Companion 0.0.18); older peers keep version 0.
- NeoDesk Desktop and the Companion on one computer are two devices with
  their own IDs; a Desktop sign-in or strategy no longer reaches the
  Companion's device.
- --update and -Update hand the update to the installer of the release
  they install, after checking it against the signed SHA256SUMS.
- The installers look a --binary file up in the releases' signed
  SHA256SUMS before they run it.
- The Docker installer finds the newest release without GitHub's API.
- Replacing the database an install runs on in the migration menu takes
  typing REPLACE and makes a full backup first.
- A console session's activity is stored at most once a minute; a
  session can end up to a minute before its idle timeout.
- API: coverage is coverage_percent (languages list and
  /api/i18n/validate/{code}, now a number); field_filter_hidden is
  field_filter_hidden_count; the CDAP device routes answer 400 for a
  device ID of "." or "..".
- The SAML panel says where its addresses come from.
- Counts in console texts, and alerts in the Alerts tab and quiet-hours
  summaries, follow the reader's or channel's language and formats.
- neodesk-server subcommands start their log lines with the UTC time.
- Every release's notes say how to check its downloads.
- Release builds use the Node.js version of .node-version.

### Fixed
- On SQLite a slow disk no longer stalls the console with session
  writes.
- Direct connection sessions get an end time.
- The migration menu no longer offers the old SQLite file as the source
  for a live PostgreSQL database, or the reverse.
- The Docker manager applies --relay-mode on an install whose .env has a
  relay address; install.sh --native keeps a kept install's relay
  address.
- A browser recording is linked to the browser's own session of the
  device.
- The Rollout page of Companion updates lists every Companion without
  the devices list being opened first.
- The client API port takes PUT /api/strategies/{guid}/status and
  DELETE /api/strategies/{guid} from admins.
- neodesk api-tokens list shows which tokens are full.
- neodesk prints durations under a second in milliseconds.
- Deleting an account through the API server removes the note of the
  API token that created it.
- openapi.json describes every field the API answers.
- A NeoDesk app on a plain-http API address is no longer retyped as a
  stock RustDesk client.
- A waiting device comes online at once on Approve after its app opened
  a new signal connection.
- Each embedded Companion build waits for its own GitHub Actions run.
- The rules editor's notes on which systems follow a rule.

### Security
- Sessions and the secure signal channel seal each direction under its
  own key; both directions used one key and the same nonces.
- A forced relay session stays end-to-end encrypted when the controller
  asked over UDP.
- The secret scan in CI runs gitleaks' built-in rules as well as ours.

---

## [4.0.0-rc.2] — 2026-12-03

Second release candidate of 4.0.0. The release notes list what to check
under "Updating from 4.0.0-rc.1".

### Added
- Formats and Clock preferences for every account; the console, the work
  reports PDF and the mails write dates, times, numbers, sizes and rates
  in the reader's Formats, Clock and time zone.
- Full access API tokens: a token made with every permission of its
  account is stored as full and follows the account; the token list and
  the form show it.
- The console says next to each resource rule which systems follow it
  and shows the device's last report.
- A device password session from the console names its caller to the
  NeoDesk app.
- The heartbeat's answer tells a NeoDesk app that the server has no
  device under its ID.
- The off-site backup takes .integrations_key into the keys repository.

### Changed
- Every number the API answers or takes names its unit (_seconds,
  _minutes, _ms, _bytes, _bps, _percent); expires_in is
  expires_in_seconds. A request with a renamed field gets a 400 that
  names the new one.
- An update carries BILLING_TIMEZONE, or the billing zone saved on the
  time settings, over to the server time zone once.
- --update --binary and -Update -Binary check the file against its
  release's signed SHA256SUMS.
- The installers say which version they install; Docker's latest takes
  the stable release's compose file and manager.
- The installers ask for the PostgreSQL password with hidden input.
- neodesk-server check reads the console's ports and HTTPS setting from
  the install's env file.
- In Docker the command line's sign-in is kept in the volume neodesk-cli.
- File transfer sizes are decimal; device network traffic is in bits per
  second.

### Fixed
- API tokens made with every permission before 4.0 are full again after
  the update.
- A reinstall on kept data keeps the relay address.
- The Windows installer reads the firewall rules once instead of once
  per port.
- Organization recording rules reach the organization's devices.
- Recordings: a Companion recording's video has the session's length,
  the Companion's empty copy of a browser recording is dropped, and a
  recording that can't be opened answers an error at once.
- A save of some OIDC, LDAP or SMTP settings keeps the others.
- The console starts when a backup restored by hand brings the old
  auth.db copy.
- SAML metadata addresses that redirect are followed.
- A passkey-only account shows two-factor sign-in as on and can be
  reset.
- Stock RustDesk clients are counted as RustDesk on the device password
  pages and are not offered a device password.
- Fleet tasks hold alerts for every run.
- Alert mails and channel messages are in the reader's language.
- A Companion template's enrollment token is revoked by deleting the
  template.
- Rejected sealed heartbeats are logged once per ten minutes.
- The browser terminal copies with Ctrl+C and pastes with Ctrl+V.

---

## [4.0.0-rc.1] — 2026-12-03

First release candidate of 4.0.0, a new major version. Many entries
under Changed and Removed need action after the update; the release
notes list them under "Updating from 3.6.0 or 3.7.0-rc.1".

### Added
- Sign-in with passkeys and security keys, as a second factor and
  without a password; roles can be made to use a passkey.
- SAML 2.0 sign-in on Settings, Single sign-on, and a switch for a super
  admin to turn password sign-in off.
- SCIM 2.0 provisioning of accounts and user groups, with API tokens of
  their own scope.
- Allowed networks for console sign-in on Settings, Sign-in, and
  CONSOLE_ALLOW_FROM, which wins over the saved list.
- Custom roles on the Permissions page, usable in LDAP, OIDC and SAML
  role maps.
- Export and erase one account's personal data.
- Session recordings kept on the server: rules per server,
  organization, device group and device, folder or S3 storage, sealed
  pieces, retention, a size cap, legal hold, a player in the console and
  a watermark for NeoDesk Viewer.
- Device fields: definitions on Settings, Device fields, values on the
  device page and in bulk, filters, sorting and search in the device
  list, CSV import and export, presets on enrollment tokens, tags turned
  into fields, selection by field in groups, fleet tasks and reports,
  and alerts on date fields.
- Device passwords set from the console, sent to the device as a sealed
  hash and used to connect without showing them.
- A terminal and files for devices without a desktop (NeoDesk
  Headless), and the Windows Server commands on Add computers, Server.
- Paused computers show as paused, in the console and to a connecting
  app, and stay out of offline alerts.
- USB and drive rules kept on the server, default rules on the page,
  Use the default rules per kind, and the devices' reports counted.
- Shared address books: an Address books page, the books served to the
  apps with members and rules, and devices adding themselves to books
  that allow it.
- Maintenance windows that hold alerts, on the Automation page and in
  the device list, ended and extended from there; fleet tasks can hold
  the alerts of their devices while they run.
- Alert rules can be paused or muted for one device and have quiet
  hours with a summary at their end.
- Notification channels: Slack, Microsoft Teams, Discord, ntfy, Gotify
  and Pushover, managed with webhooks on Settings, Integrations;
  recipients picked in the console for rules, workflows, help requests
  and chat.
- Scheduled reports by mail.
- Run now and Cancel for fleet tasks.
- The audit log sealed into a hash chain, checked with
  `neodesk audit verify`, with a retention setting (90 days by default)
  and the permission audit.verify.
- Search the whole audit log and export it as CSV.
- SIEM forwarding over syslog (TLS, TCP, UDP) as JSON or CEF, and audit
  entries and sign-ins as integration events.
- Tickets from mails to a support mailbox, with answers mailed back;
  staff edit and delete their own comments and reopen tickets.
- Installed Companions update from their server on Windows and macOS;
  the console imports Companion releases every 6 hours
  (NEODESK_COMPANION_AUTO_IMPORT=off keeps it off).
- Pilot and Production groups for Companion updates, with signed pins,
  promotion and rollback.
- Idle time can be left out of billed sessions; billing rules in every
  console language.
- Off-site recovery: `neodesk-server backup --offsite` with a daily
  systemd timer into two restic repositories, and
  `neodesk-server restore --offsite`.
- An OpenAPI 3.1 description of the HTTP API at /api/openapi.json.
- Wake-on-LAN through the relay node of the device's site.
- Access rules can switch privacy mode on or off.
- A waiting device hears the moment it is approved.
- Remember me keeps a console session for SESSION_REMEMBER_MAX_AGE
  (30 days by default, 0 hides the box).
- Deleting unused background pictures, and Reset with the uploaded
  pictures.
- Dates, numbers, sizes and money in the console, mails and the command
  line follow the reader's language, region and time zone; mails use
  the browser's language until the account picks one.

### Changed
- Branding: the accent colour saved under Settings, Branding now applies
  with the light, dark and system themes too, not only with the Custom
  theme. A server that saved colours earlier and runs one of these themes
  shows its saved accent on buttons and links after the update. Each
  theme shows the accent in a shade that reads on it: the saved colour
  where it reaches 4.5:1 as text, else a darker shade on the light theme
  and a lighter one on the dark theme, with black or white text on it,
  whichever reads better. To get NeoDesk's blue back, empty the accent
  colour or switch the branding mode to NeoDesk.
- BILLING_TIMEZONE is replaced by SERVER_TIMEZONE, one IANA time zone
  for billing, maintenance windows, reports, backups, alerts, mails,
  fleet and workflow schedules and file names, UTC by default. The
  process zone (TZ, /etc/localtime) is no longer read. The time settings
  API field is server_timezone and the command line flag
  --server-timezone.
- Log lines start with a UTC RFC 3339 time with milliseconds in text
  mode too.
- Billing keeps money as integer minor units of an ISO 4217 currency:
  the API fields are overage_rate_minor, hourly_rate_minor,
  amount_included_minor and amount_overage_minor, the package preview
  has overage_totals, an assignment bills in its package's currency,
  new packages default to EUR and round to 1 minute.
- Work report required and Rounding of new packages are console
  settings; BILLING_REQUIRE_WORK_REPORT and BILLING_ROUNDING_MINUTES
  only seed them.
- Every CSV export is UTF-8 with a byte order mark, comma separated,
  with CRLF line ends, RFC 3339 times and decimal amounts, under new
  file names (billing-reports-YYYY-MM-DD.csv,
  <type>-report-YYYY-MM-DD.csv). The work reports PDF comes from the
  console only, in the reader's language.
- Chat protocol version 3 (RFC 3339 times, size_bytes); version 2 is
  refused with 503 update_required. The device protocol names its
  units and sends RFC 3339 times. Chat, telemetry details, fleet runs
  and resource rules need NeoDesk Desktop 1.6.0-rc.2 or NeoDesk
  Companion 0.0.15.
- The resource policy API names its units (cpu_limit_percent,
  ram_limit_percent, brightness_percent, bandwidth_limit_bps,
  disk_quota_bytes); stored rules are converted.
- Every API time is RFC 3339 UTC with milliseconds, unset times are
  null, and fields that were Unix numbers (*_ms) are *_at.
- Product limits are decimal and a little lower (a logo 2,000,000
  bytes, ticket attachments 25,000,000, chat files 50,000,000);
  UPDATE_MIN_FREE_MB and NEODESK_CLIENT_BUILD_MIN_FREE_MB count decimal
  MB.
- Branded Companions are built in embedded mode only; without
  NEODESK_CLIENT_GENERATOR_MODE=embedded bundle changes answer 409
  embedded_builds_required.
- A server with its own NEODESK_COMPANION_RELEASE_PUBLIC_KEY also
  imports the official Companion releases for generic Companions.
- New installs check the server key on punch-hole and relay requests;
  existing installs keep it off and offer Require the key on Settings,
  Joining.
- Usernames that differ only in letter case are refused; existing pairs
  are named in the log at start.
- The update policy offers Stable and Beta; Development builds is
  dropped from stored policies.
- The client API port counts requests per device instead of per
  address.
- Quick support and invite pages no longer load the custom CSS and show
  the address the link comes from.
- Your own row on Users no longer changes your e-mail or password.
- /api/database/stats gives size in decimal units on both databases.
- Network tools: for accounts without Server settings (of the built-in roles: operator and global admin), the SSL check, DNS records, ping, port check, HTTP check and resolve refuse loopback, link-local, private and cloud metadata addresses, also for a name that resolves to one. Admins and super admins keep the tools as they were. Wake-on-LAN is unchanged.
- `neodesk mcp` without a client that can ask you: tools that delete or end something, run something or change who may do what are no longer offered, and a call to one is refused, also with `confirm: true`. `--allow-agent-confirm` (needs `--allow-writes`) brings the old way back.
- Installers check the release's signature. `neodesk-docker.sh` and `install.sh` refuse a release whose `SHA256SUMS` isn't signed with the release key, as `neodesk.sh` does. `--skip-verify` takes a fork's release on its SHA-256 sums.
- Off-site backups need restic 0.18 or newer. With an older restic (Ubuntu and Debian package 0.17) the backup is refused before anything is written, where it wrote the snapshots and then failed.
- `neodesk billing clock-set` and `mail-settings-set` change only the settings you name. Before, every setting you left out went back to its default.
- The agent's files and a server's shell show for every role that holds `agent.files` or `device.shell`. Before, only super admins saw them in the console, whatever the role held. Global admins hold both.
- SQLite backups hold the database once. Older archives, which hold it twice, still restore.
- The audit chain check after an erase: entries rewritten by Erase account are marked, keep their place in the chain and are counted as `redacted` in the check's answer.
- The client API port answers `POST /api/devices/{id}/assign` for the app's `--assign`, also with `RUSTDESK_API_PROXY=false`, and the server API finds strategies and computers by their whole GUID.
- Clients that use the console's address as their API server follow Extend session on activity and Maximum session lifetime.

### Removed
- The generator's download mode, its template install and installer
  scripts.
- Billing exchange rates: /api/panel/billing/currencies,
  /api/billing/currencies and `neodesk billing currencies` and
  `currency-set`.
- The Development builds update channel in the update policy.

### Fixed
- Branding: the readability check on the settings page no longer warns
  about white text on the accent colour while the console runs the
  light, dark or system theme, where no page shows that pair. It reports
  the contrast of saved colours with the Custom theme only.
- Fleet tasks, workflows and compliance stay in the device scope of
  their account, checked at every scheduled run; runs stop for disabled
  accounts and ones without Fleet.
- A resolved or cancelled help request stays closed on Accept.
- The apps read their policy, recording and resource rules and upload
  recordings at the client API port.
- Cron schedules run at the next valid time when the clocks skip an
  hour.
- Group and folder names beyond ASCII are no longer cut at 80 bytes.
- Long device lists keep their names and columns.
- The audit log page shows entries older than the newest 500.
- A device's last online time is stored as UTC on SQLite.
- Many more actions write audit entries, and the audit log names who
  the console acted for.
- Translations, plural forms and API errors in the request's language
  across all console languages.
- Moving an install from SQLite to PostgreSQL carries every table of the console's features. Before, the move stopped with leftovers on any install whose console had started, in 3.6.0 and 3.7.0-rc.1 too.
- Installed Companions get the newest imported release when no rollout is set up, and Companions registered through the console show on the Rollout page.
- A computer no longer gets its own message back in its chat window when it sent the message through the device API, CDAP or a remote session.
- A chat message whose details fail to store is handed on once, not twice.
- `neodesk enrollment approve <id> --tags a,b` and `registrations approve` set the tags.
- A SQLite database opens at its own path when the path holds a `#` or `?`.
- Adding a passkey ticks the setup guide's two-factor step.
- The work reports PDF names the device and the organization instead of their IDs.
- The helper's picture is sent at the apps' limit of 48,000 bytes.
- The OpenAPI description covers custom roles in role lists, the printing and shell policy settings and the new mail kinds.
- The Companion update group texts are translated in every language.
- Audit entries reach syslog in the chain's order when two instances forward at once.

### Security
- The console's TLS listeners no longer offer RSA key exchange or
  CBC-SHA256 suites.
- Logs show only the start of relay and device UUIDs and leave out the
  query strings of proxied requests.
- Organization routes, organization lists and fleet resources answer
  only for organizations the account may reach.
- Invites and join approvals are held to the folders the account may
  use.
- Folder redirects stay on the console's host when the path starts with
  a backslash.
- Branding uploads whose bytes aren't the picture they claim are
  refused.
- An API token can't act on its own account through another spelling
  of its ID.
- Erasing an account no longer makes the audit log's hash chain check report tampering.
- The Docker manager and install.sh check the signature of a release's SHA256SUMS.
- Accounts without Server settings can't use the network tools to reach private networks from the server.
- `neodesk mcp` no longer lets an agent confirm its own destructive calls when the client can't ask the person.
- Relay UUIDs, device UUIDs and the query string of proxied sign-in requests no longer reach the server log in full.
- A SCIM token can't change the profile of an account its own account may not change.

---

## [3.7.0-rc.1] — 2026-11-29

First release candidate of 3.7.0.

### Added
- The apps have new names: NeoDesk Desktop (was NeoDesk Client, the
  NeoDesk app), NeoDesk Companion (was the Support Agent, the receiver
  app, NeoDesk Quick Support) and NeoDesk Viewer (the remote client in
  the browser). Console texts in every language, tabs, components and
  Go packages use them.
- Quick support hands out NeoDesk Companion from its newest release, by
  the release's manifest and both file name patterns, and NeoDesk
  Desktop's package where that release has none.
- Unattended access for NeoDesk Companion: staff the organization's
  policy or the computer's access policy allows connect without anyone
  clicking Allow, the server vouches for each session and logs it, and
  the device page says who may connect without asking.
- The policies page says which settings NeoDesk Desktop and NeoDesk
  Companion apply.
- Branding mode: a server with its own branding shows the "Powered by
  NeoDesk" badge under its mails, on its public pages and on the pages
  it writes itself, and tells desktop clients to show it.
- Prometheus: /metrics is built on the Prometheus Go client and adds
  the standard go_* and process_* metrics and neodesk_build_info. Every
  existing metric keeps its name, type and labels. Each group of metrics
  has its own setting (METRICS_ENABLED, METRICS_RUNTIME and more, see
  env.example).
- Prometheus: the API counts and times its requests by method, route
  pattern and status class (neodesk_http_requests_total,
  neodesk_http_request_duration_seconds). METRICS_HTTP_BUCKETS sets the
  histogram's buckets.
- Prometheus: metrics of the server's internals, each group with its own
  setting: punch-hole and relay requests, their failures and how long
  the server takes (METRICS_RENDEZVOUS), relayed bytes and session
  lengths (METRICS_RELAY), statement times and the connection pool for
  SQLite and PostgreSQL (METRICS_DB), sign-ins and 2FA failures
  (METRICS_AUTH), published and dropped events (METRICS_EVENTS) and the
  last run of background jobs (METRICS_JOBS).
- Prometheus: the console has its own /metrics on its port (its HTTP
  requests, sign-ins and jobs; METRICS_CONSOLE), with the same rules as
  the server's. METRICS_LISTEN moves the server's /metrics to a port of
  its own, METRICS_TOKEN lets a scraper in with a bearer token, and
  relay nodes serve /metrics on NODE_METRICS_PORT (off by default).
- Prometheus: Settings, General shows the metrics settings the server
  started with, read-only: each group's switch, the buckets, the
  separate port, who may read /metrics (the token only as set), where
  /metrics answers and whether each value comes from the environment
  file or the built-in default.
- Helm chart and Kubernetes manifests: a ServiceMonitor, a PodMonitor and
  a PrometheusRule with NeoDesk's alerts (all off by default), scrape
  annotations, a metrics port and every metrics setting as values.
- contrib/monitoring: Grafana dashboards (overview, API, relay and
  rendezvous, runtime and database), Prometheus alert rules with tests,
  and a docker-compose example that runs Prometheus and Grafana next to
  NeoDesk.
- An Unraid Community Applications template.
- Placeholder bars while console data loads.
- Create task in the device row menu.
- A demo build of the console that runs in the browser alone (ND_DEMO=1).
- The branding mode is a choice in Settings, Branding, and one set of
  fields (product name, short description, logo, logo for dark
  backgrounds, square icon, logo for mails, accent colour, support
  contact and footer) covers the console, the mails, the public pages
  and NeoDesk Desktop.
- Security alerts for new devices, join requests and repeated failed
  sign-ins: on the Alerts tab and by mail to every admin, collected per
  kind. On for every install, without settings. contrib/monitoring and
  the Helm chart have the rule NeoDeskSignInFailures.
- Webhooks: the server queues its events and delivers them as signed
  JSON POSTs, with retries, a delivery log, a test delivery and
  redelivery. Set up with `neodesk integrations` or /api/integrations/;
  the console page follows.

### Changed
- `neodesk agents` is `neodesk companion`, without an alias;
  `receiver-installer` and `receiver-setup` are `silent-installer` and
  `silent-setup`, `support receiver-offer(-set)` is
  `support companion-offer(-set)`.
- API paths the console and the command line call: /api/agent-templates,
  /api/agent-releases, /api/agent-pairing, /api/panel/receiver and
  /api/support/receiver-offer are /api/companion-templates,
  /api/companion-releases, /api/companion-pairing, /api/panel/companion
  and /api/support/companion-offer. /downloads/companion is the new
  address of the release downloads; /downloads/generic-agent still
  answers.
- The Receiver app tab is Silent install; old console addresses
  redirect. The RdClient desktop product is gone from the generator.
- Imported Companion releases and the generator module move to
  modules/neodesk-companion-releases and
  modules/neodesk-companion-generator at the first start.
- NEODESK_COMPANION_RELEASE_REPO, NEODESK_COMPANION_RELEASE_PUBLIC_KEY
  and VIEWER_PAGE_RATE_LIMIT_MAX, with the old names still read.
- Bundles the server builds are named NeoDesk Companion; their Linux
  packages are neodesk-companion and their install scripts remove the
  old folder, unit, app and service.
- The release import takes companion-v and support-v releases on one
  version line, and the release list picks the highest version.
- LICENSE is the plain AGPL-3.0 text; the NeoDesk notice is NOTICE.md.
- A fresh install starts in Managed enrollment also without Docker; an
  existing install keeps its mode.
- Online lookups answer only a registered device asking from its own
  address, at most 60 times SIGNAL_RATE_LIMIT_PER_IP a minute per
  address and 8192 IDs per lookup; anyone else sees every device offline.
- Saving a branding no longer switches the branding mode.

### Fixed
- Invites and quick support links handed out no package while GitHub's
  latest client release was a Support Agent release.
- METRICS_PUBLIC and METRICS_IP_ALLOWLIST let callers reach /metrics,
  /api/health/detail and /api/server/stats again. The API asked them
  for credentials before the metrics rules were checked.
- Behind a trusted proxy the metrics rules check the forwarded client:
  an allowlisted proxy address no longer lets every client read
  /metrics, /api/health/detail and /api/server/stats.
- A scrape no longer queries the database each time: the banned count
  is cached for 10 seconds.
- A device's own password report keeps the admin's access policy, and
  the policy goes to the device only sealed.
- The image starts with a PUID or PGID the image already uses.
- An offline device shows no current load.
- Profile pictures in the members list and on tickets, the chat
  composer's buttons, notice icons, and texts in 13 languages.
- The command line's help no longer offers SSH remote targets.
- The remote session page fits below the Sign in as bar.
- A quick support session connects when its computer had quick support
  before with another key. A joined computer's changed key still needs
  an administrator.
- A saved accent colour applies in the light, dark and system themes,
  not only with the Custom theme.
- Desktop clients get the stored support contact in custom mode; the
  server always sent an empty one.
- Settings, Branding and Appearance take no edits before their values
  have loaded and stay locked after a failed load.
- The Silent install texts are translated in every console language,
  and panel access names its section NeoDesk Companion.

---

## [3.6.0] — 2026-11-29

First stable release of NeoDesk.

### Added
- Sites and relay nodes: Devices, Sites sets up sites, their networks
  and relay nodes. Sessions at a site go through the site's relay node,
  sessions between two sites go through both sites' nodes, and a relay
  node can carry the traffic of a site without internet access to the
  central server.
- The console runs as several instances on one PostgreSQL database with
  Valkey, and a Helm chart and Kubernetes manifests deploy it.
- The support link's page opens NeoDesk Quick Support first when it is
  installed and follows the session.
- The support and invite pages carry the NeoDesk logo.

### Changed
- Opening files in Server status, Files and the env files, the session
  secret and the build settings in Configuration files need a super
  admin.
- Help requests show only to accounts that see the device and may
  answer the support chat.
- The receiver's calls to the console's port count the caller's address
  by `TRUSTED_PROXIES`.

### Fixed
- The build settings editor refuses changes to the build command, the
  signing seed and the GitHub token.
- Connection records that clients post are stored.
- A computer admitted by token is reachable at once, and a token under
  another waiting computer's ID is refused.
- The receiver enrolls and gets its policy and branding when its API
  address is the console.
- Relay requests over TCP follow the organization's allowed relay
  servers.
- Texts in the console found in the docs pass.

---

## [3.6.0-rc.7] — 2026-11-28

Seventh release candidate of 3.6.0.

### Added
- The receiver app: Devices, Add computers, Receiver app shows the MSI
  properties, the silent install command and a download with the
  Support Agent MSI and an install.cmd. Rollout tokens admit many
  computers up to a limit and an expiry; a device token can name a
  folder and an organization. The app follows Session approval and the
  new policy People can remove the app, and quick support can offer to
  keep it on the computer.
- Tickets from computers: the app opens, reads and answers its tickets;
  the console lists them under From computers, names the person and the
  computer, and the bell tells of new tickets and replies.
- Feedback after quick support, with its questions under Settings,
  Quick support and the answers under Help requests, Feedback.
- Invites and password reset links by email, Forgot password on the
  sign-in page, a page per user, bulk actions and CSV import and export
  on Users, temporary passwords, required two-factor sign-in and end
  dates per account, and Sign in as, which views the console as another
  account, read-only.
- The desktop app signs in through the web console.
- The overview is a dashboard of widgets; accounts have several
  dashboards and admins publish shared ones.
- Teams in Team chat, made of people and user groups.
- Fleet tasks, resources and compliance scans run on devices.
- `rustdesk --deploy --token` joins stock RustDesk computers to Managed
  and Locked servers, and the console's port answers the client API
  under /client-api.
- Several instances on one PostgreSQL database with Valkey or Redis
  (`VALKEY_URL`).
- `reset-password --reset-two-factor` in the server and all three
  installers.

### Changed
- Port 21114 answers stock RustDesk clients without an API server on
  every install; other hosts get only the client API there, and
  `API_ALLOW_FROM` lets scripts in.
- On Windows the server is a Windows service under its own account,
  and the install folders are locked to administrators.
- Settings pages save with a changes bar, show each setting's value and
  source, and name their dependencies.
- Every mail uses one branded layout in the reader's language and time
  zone.
- The viewer has one bar with labelled buttons, and Displays is the menu
  for every device.
- The chat has NeoDesk's own look and runs edge to edge on phones.
- The console's and mails' accessibility follows WCAG 2.2 AA.
- New Docker installs on Engine 27 or newer get IPv6; the Docker manager
  owns its firewall ports.
- The Linux installer asks every question first and keeps its five
  newest backups.

### Fixed
- Linux installer backups are root-only.
- A computer's chat socket closes when its token ends.
- Revoked or blocked computers can't start quick support or join, and
  the viewer says why a connection fails.
- Fleet results take the device from its token.
- The Sign in as session can't act as a normal session cookie.
- Let's Encrypt runs end with the certificate they ask for.
- Devices that waited in Managed mode can start sessions after a switch
  to Open.
- LDAP and single sign-on give the same role when mapped roles tie.

---

## [3.6.0-rc.6] — 2026-11-25

Sixth release candidate of 3.6.0.

### Added
- An account can be signed in on up to 10 browsers at once. Signed-in
  devices, in the account menu and on Your account, lists them with Sign
  out and Sign out everywhere else; admins with Edit users see a
  person's list on Users. The setting One session per account keeps the
  old rule, and `SESSION_MAX_PER_USER` decides over it when set.
- Your account: profile, password, two-factor sign-in, signed-in
  devices, API tokens and preferences on one page.
- The chat is rebuilt as Support, a shared inbox with one conversation
  per computer, assignment and closing, and Team, with direct
  conversations and groups. A chat panel opens over any page; unread
  counts, notifications, replies, edits, reactions, files, canned
  replies and message search. A mail goes out when a person waits 15
  minutes, in the server's branding and each recipient's language.
  Chat with computers can be turned off. Computers reach the chat on the
  server's API port.
- Invites go out as a welcome mail in the server's branding, and the
  invite sheet walks through a new computer's name, folder, access and a
  test session as it joins. `neodesk invites show` lists the computers
  that joined with an invite.
- The device page keeps a usage history and draws CPU, memory, disk and
  network graphs; CPU and network rates come with a NeoDesk client
  after 1.5.0-rc.7.
- Remote sessions open inside the console as tabs that stay connected
  across pages. Copy and paste of text and images in the browser
  viewer, Cmd as Ctrl on a Mac, phones held sideways, and Firefox's
  limits named.
- The top bar search finds every setting and actions such as Quick
  support, Add a computer and New API token.
- The command line's `sessions` group, the `chat` commands and
  `settings console-sessions`: 564 commands in 60 groups.

### Changed
- The console's sidebar has the sections Devices, Support, People,
  Activity, Rules, Server and Settings. Backups, updates and
  configuration files are under Server; Directory (LDAP), Single
  sign-on, Joining, MeshCentral and Branding are tabs of their own;
  invites, device tokens, pairing codes, support agents and manual setup
  are tabs of Devices, Add computers; Security checks left the audit
  log. The old addresses lead to the new pages.
- Theme, language and accessibility moved into the account menu, Help
  is an icon, and Refresh is gone: six pages load again every 30
  seconds while they are on screen.
- Enrollment requests are called Join requests.
- The permission Chat access is split into Support chat and Team chat;
  Assign conversations and Manage canned replies are new.
- On a phone every dialog is a full-height sheet.
- The client API counts heartbeats per device (40 a minute), with 6000 a
  minute per address as a flood brake, answers 429 when over and counts
  the drops in /metrics.
- The console's German and the server's German mails say "du".
- The earlier chat's messages move once into the new conversations;
  what fits nobody stays under Old messages for admins.

### Fixed
- A join under an enrolled computer's ID needs the proof of that
  computer's key, so an invite can't take over a computer; refused
  joins show in the audit log.
- Direct chat messages reach only their two people, and read marks are
  per account.
- The one-line Docker install opens the console's ports only when they
  are served and no reverse proxy is set.
- A browser's live updates, chat and remote sessions close as soon as
  its session ends, turning two-factor sign-in on or off ends the
  account's other sessions, and a password reset on the server's
  command line signs the account out of the console.
- A signed-out browser is told why, whichever request notices first.
- The device page shows real values and asks an online NeoDesk client
  for new live data instead of calling it offline.
- A computer's message without a conversation shows in its
  conversation.

---

## [3.6.0-rc.5] — 2026-11-25

Fifth release candidate of 3.6.0.

### Added
- Saved sign-in: a device keeps the account name and password of a
  Windows account, encrypted on the server, and the browser viewer signs
  in with them at the computer's lock or sign-in screen, once per
  session, by itself when the device's switch is on. Permissions Use
  saved sign-in and Manage saved sign-in, super admins only by default;
  API tokens can manage the details but never use or read them. With a
  client that opens sealed sign-ins the password never reaches the
  browser.
- Connect in the browser viewer signs in with the device password an
  organisation's address book stores, without the browser getting it.
- Revoking, expiring or deleting an API token ends the guest links,
  device tokens, quick support sessions, invites, pairing codes, guest
  desktop links and organization invitations it made, and the revoke
  dialog lists the computers it let in, which stay.
- Every release carries its installers and compose files, listed in
  SHA256SUMS and signed in SHA256SUMS.sig; the install commands fetch
  them from neode.sk.
- `neodesk` hands the desktop client's options and a bare join or
  support link to the client on Linux, and says when it is older than
  the server.

### Changed
- `neodesk` is the command line on every install: on Linux a copy of
  the server binary in /usr/local/bin that every user can run, on
  Windows `C:\NeoDesk\bin\neodesk.exe` on the machine's Path. The Linux
  installer's manager is `neodesk-setup`; its old options on `neodesk`
  still reach it.
- The installers and compose files are in `install/`, the Dockerfiles
  in `docker/`, and the scripts update themselves from the release they
  install instead of from the main branch.
- The console's default port is 3375 instead of 5000; installs whose
  settings name a port keep it. HTTPS stays on 5443.
- Linux backups go to /opt/neodesk-backups and the Docker data volume is
  mounted at /opt/neodesk/data; an update moves both.
- The address book's device passwords are sealed with the key file
  `.device_vault_key` next to the server's key pair, which no backup
  holds. The console, the command line and MCP no longer return them.
- Every command of the command line names the permission its route
  needs, every option has a help text, and times without a zone say UTC.
- `neodesk mcp` asks the person before a tool that deletes, ends, runs
  or changes access, when the MCP client can ask.
- Links that open a device in an app use `neodesk://`; Open in RustDesk
  stays as a second choice.
- Help points to the NeoDesk Discord.

### Removed
- The upgrade path from the old Node.js console and the migration tools.

### Fixed
- A computer whose key the server refuses shows offline, also after a
  restart, and its system information isn't stored.
- A permanently deleted device leaves no key, passwords, grants or
  settings behind.
- Accounts that see only some devices can't widen their access through
  the API port, and access rules reach device groups made from tags.
- A read-only API token sees agent templates' enrollment tokens only by
  their start.
- The browser viewer no longer logs a 409 for the quick support password
  at every session start.
- The Intune script falls back to the client API port 21121.
- The Docker update backs up the settings from before the update, and a
  failed Linux update starts the previous binary also when systemd gave
  up on the new one.
- The invite page says what Windows' permission prompt shows for the
  exe.

---

## [3.6.0-rc.4] — 2026-11-24

Fourth release candidate of 3.6.0.

### Added
- API tokens for scripts, made under API tokens in the account menu. A
  token acts as its account with only the permissions picked for it, read
  only or read and write, for at most a year and optionally from some
  addresses only, and can be revoked. It never gets the server's secrets.
- The `neodesk` command line for everything the console's API does
  (`neodesk-server cli` on Linux hosts), made from one table of commands.
  `neodesk describe` prints them as JSON or Markdown, and `neodesk mcp`
  serves them as MCP tools, read only unless writes are allowed.
- A setup guide for the first admin of a new install, on the overview.
  Each of its eight steps leads to its place and back, the server ticks
  the steps it sees done, and Help and Settings bring the guide back.

### Changed
- Leaving the settings while a save runs waits for the save instead of
  asking whether to discard what it saves.
- The core script for MeshCentral agents is served at `/neocore.js`;
  `/meshcore.js` still answers.
- The class names of the accessibility helpers and the attestation badge
  start with `nd-`.

### Removed
- The supporters list in Help, `GET /api/console/supporters` and the
  theme preset of a former sponsor.

### Fixed
- A computer that registers again is asked for its key, so a changed key
  is refused and the computer shows offline instead of online while every
  session to it fails. Running its invite again offers Approve new key.
- Leaving a page while part of it still loads no longer raises a page
  error, and a part that failed to load loads again.

---

## [3.6.0-rc.3] — 2026-11-23

Third release candidate of 3.6.0.

### Added
- The browser viewer shows several displays of a device, as arranged, in a
  grid or each in its own window, sends clicks to the display under the
  pointer, and shows each display's frame rate and bitrate.
- Docker: HTTPS for the web console with Let's Encrypt. `--domain` and
  `--email` (`--letsencrypt-email` in install.sh) put a small Traefik
  container in front of the console that gets the certificate and renews it
  by itself; the console's own port then answers on the host only.
  `--letsencrypt-staging` uses Let's Encrypt's staging server, and
  `--no-traefik` turns it off again. The compose file has it as the profile
  `traefik`.
- Approve new key: a reinstalled or reset computer keeps its ID but comes
  back with a new key. The server still refuses it, keeps the new key as a
  request, and the device page offers Approve new key (Approve enrollment
  permission). After that the computer rejoins with its invite. Until then
  the device list shows it offline.
- Quick support choices: the person decides in the support app whether the
  supporter may also copy text and send files. Needs the client 1.5.0-rc.5.
- The permissions Terminal on NeoDesk agents and Files on NeoDesk agents.

### Changed
- Defaults that changed:
  - Remote operator no longer opens the terminal and the files of NeoDesk
    agents. They need the two new permissions, which Global admin and the
    super admins hold; Edit devices covered them before.
  - Server admin no longer sees the whole console API key and can't
    download, restore or schedule full backups. The Backup tab says so.
  - The IoT gateway and its devices need View CDAP devices. Before, the
    permission only hid the menu entry.
  - Fields the server's environment sets can't be changed in the console:
    the public addresses with `PUBLIC_ENDPOINTS_ENV_OVERRIDE=Y`, the
    enrollment mode with `ENROLLMENT_MODE_ENV_OVERRIDE=Y`, and the release
    keys, the client build command and the secrets in `.env`. The console
    says so instead of Saved.
- Docker: Connection strategy and the time settings save. The server keeps
  them in its database and applies them at once, and the page shows what
  the server runs instead of defaults. Pairing codes redeem, RDP and VNC
  targets reconnect after the container restarts, and Updates shows
  commands that fetch the new version.
- The browser viewer over plain HTTP ends the session with a message that
  it needs HTTPS instead of showing a black screen.
- Directory sign-in: the console waits up to 30 seconds for a slow
  directory and says when it took too long. A directory account signs in
  to the account the directory names instead of a second one under the
  typed name. LDAP groups are searched as the service account, role map
  lines can name a group by its Group name attribute, the connection
  timeout covers connecting, LDAPS and StartTLS, and saved LDAP settings
  apply at once. Settings that can't work are refused with the reason at
  the field, and directory and single sign-on accounts are told to change
  their password there.
- Quick support: a session gets the screen, the mouse and the keyboard,
  and the clipboard and files only when the person allowed them. File
  transfer, terminal, tunnel and camera sessions are refused otherwise.
- Restore brings back only the parts you choose: Server device database
  leaves the console accounts alone and Console data leaves the devices,
  on SQLite and PostgreSQL. It says when a part brought back nothing.
- Small screens and keyboard: the top bar, long buttons, status lines and
  device names stay inside the screen on phones, search has Cancel on
  touch screens, the remote screen says that F8 leaves it, and the font
  list and popups behave for keyboard and screen readers.
- Languages: audit actions and details, hardening checks, built-in group
  notes and refusals of passwords, two-factor codes, Email, Appearance and
  fonts are in the console's language. The German console shows the search
  shortcut as Strg K.
- Appearance: the console background, the web remote client background
  and the text font reach the pages, a saved look shows at the next page
  load, built-in themes show their colours, Google fonts are downloaded to
  the server, and values the server would drop are refused at the field.
- The device ticket routes are `/api/tickets/nd`.

### Removed
- Appearance: Enable glass surfaces with tint, Surface blur, Glass opacity
  and Application description. They changed nothing in the console.

### Security
- CORS: the console answers cross-origin requests only for the desktop
  client's webview and never with cookies; the development address
  http://localhost:1420 is gone. A Bearer header no longer switches the
  CSRF check off for a request that the console's cookies authenticate.
- No account widens its own access: an API key, the console's own
  included, no longer creates, changes or deletes accounts, roles, API
  keys or second factors; no account gives a role or a key more than it
  has; an account can't change its own device access or raise its own
  panel access; deleting a user group keeps its panel limits on its
  members.
- The client feature switches (Terminal, File transfer, Remote control,
  Clipboard) cover the NeoDesk agent's tools.
- Client API tokens keep the saved session duration after a restart.
- Backup archives keep the dumps with password hashes private (0600).
- The Advanced tab refuses a session secret the console can't start with,
  and a broken one no longer stops the server. The blocklist it saves is
  loaded at the server's start.
- The Advanced editor shows the audit log read-only, and keeps release
  keys, the client build command and secrets out of the files it writes.
- The console takes the client-facing host from X-Forwarded-Host only when
  a trusted proxy sent it, and links can no longer add lines or another
  server to the downloaded `.msh` file.
- Access rules for users, user groups and device groups apply to their
  devices, and devices get only their own data loss prevention policies.
- A read-only account that opens a device's live tabs sends it no command.
- The installers leave a switched-off ufw or firewalld alone instead of
  opening ports.

### Fixed
- An invite's Linux install script moves a computer from client 1.5.0-rc.4
  to a later build, which apt and dnf call a downgrade.
- The first-run password file is deleted when an admin sets a password.
- Single sign-on sign-ins record the browser's address, not 127.0.0.1.
- Only failed sign-ins count against an address, and too many are named
  as such instead of a wrong password.
- A refused two-factor code or password keeps you signed in and says what
  is wrong.
- Organizations, accounts, user groups, network monitor targets, client
  branding, device tokens and the General, Backup and Email tabs refuse
  values that can't work, with a message at the field.
- A Public ID server or Public relay server with a port is refused instead
  of saved without the port.
- Enrollment requests approve without name, folder, tags and groups when
  Full approval form is off.
- The default mesh group keeps its MeshID.
- RDP and VNC targets test and save after a port is typed.
- Chat shows devices online only while the device list does.
- A stock RustDesk device approved from the signal server is typed
  RustDesk, and the audit log names no account for what devices and the
  quick support app did.
- The invite page, the viewer's password step and the Users page say what
  the product does.

---

## [3.6.0-rc.2] — 2026-11-23

Second release candidate, and the first as NeoDesk.

### Changed
- The project is called NeoDesk. The repository is
  github.com/neo-stk/neodesk, the client github.com/neo-stk/neodesk-client,
  and the documentation is on neode.sk.
- Names for admins:
  - Installers: `neodesk.sh`, `neodesk.ps1` and `neodesk-docker.sh`.
  - Linux: the service `neodesk-server` (`neodesk-server.service`), the
    system user `neodesk`, the folder `/opt/neodesk` and the binary
    `/usr/local/bin/neodesk-server`.
  - Windows: the service `NeoDeskServer` and the folders `C:\NeoDesk` and
    `C:\NeoDeskConsole`.
  - Docker: the image `ghcr.io/neodeskapp/neodesk`, the container
    `neodesk`, the volumes `neodesk-data`, `neodesk-console-data` and
    `neodesk-postgres-data`, and `neodesk-show-admin-credentials`.
  - Environment variables start with `NEODESK_` and `ND_`.
- The device API is `/api/nd/*`, with the sockets `/ws/nd-signal`,
  `/ws/nd-relay` and `/ws/nd-mgmt` and the `X-ND-*` headers
  (`X-ND-Enrollment-Timestamp`, `-Nonce` and `-Signature`,
  `X-ND-Background`). Devices sign `nd-enrollment-v1` and `nd-mgmt-v1`.
- LAN discovery answers `neodesk-discover` probes, mDNS announces
  `_neodesk._tcp`, and update manifests are signed for NeoDesk.
- There is no upgrade from 3.6.0-rc.1 or older: agents, clients and
  installs from before the rename can't register with, connect to or update
  to NeoDesk, and the installers don't take over their services, folders,
  volumes or settings. Install NeoDesk fresh.

### Fixed
- The console's socket origin check still looked for the old session
  cookie name, so a socket upgrade with a session cookie and no Origin
  header was accepted.
- Support clients are built from the client repository's main branch and
  checked against its signing key.

---

[3.6.0-rc.2]: https://github.com/neo-stk/neodesk/releases/tag/v3.6.0-rc.2
[3.6.0-rc.3]: https://github.com/neo-stk/neodesk/compare/v3.6.0-rc.2...v3.6.0-rc.3
[3.6.0-rc.4]: https://github.com/neo-stk/neodesk/compare/v3.6.0-rc.3...v3.6.0-rc.4
[3.6.0-rc.5]: https://github.com/neo-stk/neodesk/compare/v3.6.0-rc.4...v3.6.0-rc.5
[3.6.0-rc.6]: https://github.com/neo-stk/neodesk/compare/v3.6.0-rc.5...v3.6.0-rc.6
[3.6.0-rc.7]: https://github.com/neo-stk/neodesk/compare/v3.6.0-rc.6...v3.6.0-rc.7
[3.6.0]: https://github.com/neo-stk/neodesk/compare/v3.6.0-rc.7...v3.6.0
[3.7.0-rc.1]: https://github.com/neo-stk/neodesk/compare/v3.6.0...v3.7.0-rc.1
[4.0.0-rc.1]: https://github.com/neo-stk/neodesk/compare/v3.7.0-rc.1...v4.0.0-rc.1
[4.0.0-rc.2]: https://github.com/neo-stk/neodesk/compare/v4.0.0-rc.1...v4.0.0-rc.2
[4.0.0-rc.3]: https://github.com/neo-stk/neodesk/compare/v4.0.0-rc.2...v4.0.0-rc.3
[4.0.0]: https://github.com/neo-stk/neodesk/compare/v4.0.0-rc.3...v4.0.0
[4.1.0]: https://github.com/neo-stk/neodesk/compare/v4.0.0...v4.1.0
[4.2.0]: https://github.com/neo-stk/neodesk/compare/v4.1.0...v4.2.0
[4.2.1]: https://github.com/neo-stk/neodesk/compare/v4.2.0...v4.2.1
[4.3.0]: https://github.com/neo-stk/neodesk/compare/v4.2.1...v4.3.0
[4.3.1]: https://github.com/neo-stk/neodesk/compare/v4.3.0...v4.3.1
[4.3.2]: https://github.com/neo-stk/neodesk/compare/v4.3.1...v4.3.2
