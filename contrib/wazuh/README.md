# Rules and a decoder for Wazuh 4.x

This folder has rules, correlation rules, a decoder and lists for the
events NeoDesk sends to Wazuh, and a script that installs them on a Wazuh
manager. With them, every NeoDesk event (a remote session, a sign-in, a
changed role, an audit log entry) becomes a Wazuh alert with its own rule
id, a level, groups, compliance tags and, for what looks like an attack, a
MITRE ATT&CK technique. The correlation rules raise an alert of their own
when several events together look like an attack, such as failed sign-ins
followed by one that works.

The pack is for Wazuh 4.x. It is tested with Wazuh 4.10.5 and 4.14.11:
CI checks every rule on both. Older versions are not supported.

## Files

| File | What it is | Where it goes |
|---|---|---|
| `pack/0011-neodesk_rules.xml` | The rules | `/var/ossec/etc/rules/` |
| `pack/0012-neodesk_correlation.xml` | The correlation rules | `/var/ossec/etc/rules/` |
| `pack/1000-neodesk_endpoint.xml` | The endpoint rules: on the device audit file and on Wazuh's own rules | `/var/ossec/etc/rules/` |
| `pack/0011-neodesk_decoders.xml` | A decoder for events that arrive over syslog | `/var/ossec/etc/decoders/` |
| `pack/0005-neodesk_device_decoders.xml` | A decoder for the lines of the NeoDesk app's device audit file | `/var/ossec/etc/decoders/` |
| `pack/neodesk-*` | Five lists, each shipped with one placeholder entry | `/var/ossec/etc/lists/`, declared in `ossec.conf` |
| `pack/neodesk_vectors.jsonl` | Test events, one per line, with the rule each must raise | stays here |
| `pack/neodesk_sequences.jsonl` | Tests of the correlation rules: events in order, with the rule each must raise | stays here |
| `pack/manifest.json` | Pack version, rule ids, minimum Wazuh version, the files' hashes | stays here |
| `install.sh` | Installs, updates and removes the pack | run on the manager |
| `neodesk_pack.py` | Does the work of `install.sh` with Wazuh's own Python; also sends the test events through logtest on its own | stays here |
| `integrations/export.py`, `integrations/check.sh` | Write and check the folder for github.com/wazuh/integrations (see below) | stays here |
| `check.sh`, `ready.sh`, `deliver.py`, `endpoint.py`, `agent-check.sh`, `overrides.py`, `clock.py`, `test-clock.c`, `check_install.py` | CI's check of the pack on real managers; `check_install.py` holds the faults it injects, `test-clock.c` the clock it moves | stays here, never on a manager |

The names start with 0011 and 0012 because Wazuh loads its own rule files
and yours sorted together by name, and a rule can only hang on a rule
loaded before it: 0011 comes right after Wazuh's rule templates, the
correlation rules come after the rules they hang on, and both before your
files, such as `local_rules.xml`. The endpoint rules start with 1000:
they hang on Wazuh's own Windows and Linux rules, so they load after the
last of Wazuh's files (0999) and still before yours. Decoders load the
same way: the device decoder starts with 0005 so it takes the lines of a
device audit file before Wazuh's JSON decoder (0006) does.

The files in `pack/` are generated from NeoDesk's list of events. Don't
edit them: an update replaces them. The NeoDesk server writes the same
files for its own version:

```sh
neodesk-server wazuh pack export --out neodesk-wazuh-pack
```

## Website reference tables

Run these commands from `neodesk-server/` when the field or rule catalogue
changes. The test compares the checked-in Markdown with the generator.

```sh
go generate ./cmd/wazuhdocs
go test ./cmd/wazuhdocs
```

Copy the six Markdown fragments from `contrib/wazuh/docs/` to
`content/wazuh-reference/` in neo-stk/website. The English and German
pages use them at build time.

## The folder for wazuh/integrations

`integrations/export.py` lays this pack out as a folder for Wazuh's
community repository, github.com/wazuh/integrations: the rule, decoder
and list files under `ruleset/`, the dashboards, a README in that
repository's template, `neodesk.ini` with one logtest case per event type
and audit action, `neodesk_correlation.ini` with the correlation tests
that run in one logtest session, and `sample_logs.txt`. For a new pack
version, in a clone of the fork:

```sh
python3 contrib/wazuh/integrations/export.py export --out <clone>/integrations/neodesk_wazuh_v4
python3 contrib/wazuh/integrations/export.py check <clone>/integrations/neodesk_wazuh_v4
```

`check` exits 1 and names each file that differs from what the script
writes now. `integrations/check.sh` installs the folder on a manager of
each tested version the way its README says and runs both ini files
through logtest; `check.sh` runs it too. `WZ_INTEGRATIONS_DIR=<folder>
bash integrations/check.sh` checks a clone's folder instead of a fresh
export.

## How the events reach Wazuh

NeoDesk sends each event as one line of JSON that starts with
`{"integration":"neodesk","neodesk":{...}}`. Wazuh shows the fields under
`data.neodesk.*`. Any of these ways works with the pack:

- A Wazuh agent reads a file of these lines (`<localfile>` with
  `<log_format>json</log_format>`).
- NeoDesk posts the lines to Wazuh's API (`POST /events`).
- NeoDesk sends them to the manager's syslog receiver with an RFC 3164
  header and the program name `neodesk`, one event per line. Wazuh's own
  JSON decoder doesn't take such a line, so the pack brings a decoder for
  it: `neodesk` matches the program name, and its child `neodesk-json`
  decodes the JSON. Alerts name the decoder `neodesk`. A decoder of yours
  for other lines of that program can be another child of `neodesk`; it
  doesn't stop the JSON decoding.

## Install

On the Wazuh manager, as root, with Bash:

```sh
sudo bash install.sh
```

The script:

1. Checks the pack against its manifest and the Wazuh version.
2. Copies `0011-neodesk_rules.xml`, `0012-neodesk_correlation.xml`,
   `1000-neodesk_endpoint.xml`, `0011-neodesk_decoders.xml` and
   `0005-neodesk_device_decoders.xml` into `/var/ossec/etc/rules` and
   `/var/ossec/etc/decoders`, and the lists into `/var/ossec/etc/lists`
   where there are none yet. A list that holds entries (NeoDesk's or
   yours) is kept as it is.
3. Declares the lists in `ossec.conf`: Wazuh reads only lists declared
   there. The script adds one `<list>` line per list inside the `<ruleset>`
   section, between two marks it recognises again:

   ```xml
       <!-- neodesk-content-pack lists: begin. install.sh adds and removes the lines up to the end mark; don't edit them -->
       <list>etc/lists/neodesk-servers</list>
       ...
       <!-- neodesk-content-pack lists: end -->
   ```

   It needs exactly one `<ruleset>` section: a second one in another
   `<ossec_config>` block replaces the lists of the first, so Wazuh would
   drop its own. The previous `ossec.conf` is saved as
   `/var/ossec/var/neodesk-pack/ossec.conf.backup`.
4. Checks the configuration with `wazuh-analysisd -t`, before and after.
   A new warning that Wazuh drops a rule because its parent is missing,
   skips one because its id is taken, or can't load or open a list fails
   the install, also when the rule is yours.
5. Sends every test event through Wazuh's logtest, once as a JSON line and
   once as a syslog line, and checks the rule id, level, groups and
   decoder of each. Then it sends the tests of the correlation rules, each
   in a logtest session of its own, and checks the rule after every event.
   Tests that need entries in a list are left out here: the script doesn't
   change your lists for a test (CI runs them). Where a rule of yours in
   `etc/rules` hangs on the expected rule and answers instead, or replaces
   it (`overwrite="yes"`), the script lists it and counts it as passed. It
   doesn't look for your rules in other folders: such a rule that answers
   instead fails the check, and the previous files stay.
6. Has the manager load the new rules: Wazuh 4.13 and later reload them
   without a restart, lists and the lines in `ossec.conf` included; older
   versions need a restart of the manager, which the script asks for first
   (`--yes` skips the question, `--no-reload` leaves it to you,
   `--restart` restarts also on 4.13 and later).

When a step fails, the script takes back what it wrote (files, its lines in
`ossec.conf`, its record) and has the manager load the previous files
again. It takes back only what still holds what it wrote: a list NeoDesk or
someone filled while the install checked, or another change in
`ossec.conf`, stays as it is, and the script says so.

Members of the `wazuh` group can change every rule, decoder and list of the
manager anyway, so the script doesn't protect `etc/rules`, `etc/decoders`
and `etc/lists` from them. What it promises, running as root:

- It writes and deletes files only in those three folders and in
  `/var/ossec/var/neodesk-pack`, only under the pack's names, and follows
  no link.
- In `ossec.conf` it changes only the lines between its two marks inside
  the one `<ruleset>` section; it never changes another line, never adds a
  section, and replaces the file in one step with its owner and mode.
- It replaces or removes a file or those lines only when its record of the
  last install names them with their hash.
- It never deletes a `.cdb` file; Wazuh makes those from the lists.
- No environment variable or option skips its checks.

So a file under one of the pack's names that the record doesn't confirm
(someone else's, or the pack's but edited since) stops the install and the
removal, and the message names it: move it away, or put back the pack's
file. The same goes for the marked lines in `ossec.conf` when they were
edited, removed or copied by hand, and for one of the pack's lists declared
outside them (also as its `.cdb` or by its full path, which Wazuh reads as
the same list). A pack names the installer it needs (`installer` in
`pack/manifest.json`): a pack for a newer `install.sh` is refused with the
one to use, and the `install.sh` of pack versions up to 8 refuses this
pack's manifest. The record and the lock live in
`/var/ossec/var/neodesk-pack`, which must belong to root and not be
writable by others. The rule ids stay where they were installed: to
install a pack exported with another `--base`, remove the installed one
first. One run at a time.

To install a pack the server exported, name its folder:
`sudo bash install.sh --pack /path/to/neodesk-wazuh-pack`.

On a cluster, install on the master, which copies the files to the
workers. Declare the lists on each worker as described under
[Lists](#lists). After the files have synced, validate each worker and
reload analysisd on Wazuh 4.13 and later. On older versions, restart each
worker. The workers keep running their previous rules until this step,
including after a removal on the master.

By hand, without the script:

```sh
sudo install -m 0660 -o wazuh -g wazuh pack/0011-neodesk_rules.xml pack/0012-neodesk_correlation.xml \
    pack/1000-neodesk_endpoint.xml /var/ossec/etc/rules/
sudo install -m 0660 -o wazuh -g wazuh pack/0011-neodesk_decoders.xml pack/0005-neodesk_device_decoders.xml \
    /var/ossec/etc/decoders/
# the lists only where there are none yet, so an update keeps their entries
for f in pack/neodesk-*; do
    [ -e "/var/ossec/etc/lists/${f##*/}" ] || sudo install -m 0660 -o wazuh -g wazuh "$f" /var/ossec/etc/lists/
done
# add <list>etc/lists/neodesk-servers</list> and the four others inside <ruleset> in /var/ossec/etc/ossec.conf
sudo /var/ossec/bin/wazuh-analysisd -t
sudo systemctl restart wazuh-manager
```

## Install from NeoDesk

NeoDesk installs the same files through Wazuh's API, with the user its
connection setup made: `neodesk wazuh pack-install <connection>` starts the
run, which works in the server, and the command follows it to its end
(`neodesk wazuh pack <connection>` shows it too). It checks the files
through the API before Wazuh runs them: it validates the configuration,
sends a sample of the test events through Wazuh's logtest, which reads the
new files from disk, and fails the run on a new warning 7617, 7619, 7616,
7612 or 1103. CI sends every test event to both tested Wazuh versions; at
a connection's request budget the whole set would take hours.

On Wazuh 4.13 and later NeoDesk then reloads analysisd; for that its
user needs `manager:restart`, which the connection's setup grants only
from 4.13 on (run the setup again after an upgrade to 4.13). Before 4.13
Wazuh loads changed rules only when the manager restarts, and NeoDesk
never restarts a manager: the run ends with `restart_needed` and the
command to run (`systemctl restart wazuh-manager`).
`neodesk wazuh pack <connection>` shows the change as loaded once
analysisd started after it.

On a Wazuh cluster NeoDesk puts the files on the master, waits until the
workers have them and ends the run with `restart_needed`. Reload analysisd
(4.13 and later) or restart the manager on every node. NeoDesk sees a
node's restart by itself. Wazuh acknowledges a worker's reload when it
queues the request, the worker reloads up to about ten seconds later, and
Wazuh never says which rules a node runs. So wait a little and confirm a
reload with `neodesk wazuh pack-loaded <connection>` or on the connection's
page. Each node needs the `<list>` lines in its own `ossec.conf`; NeoDesk
names the workers that lack one. `install.sh` on the master works too.

| Who | What it changes on the manager |
|---|---|
| `install.sh`, run as root on the manager | The pack's files, its record in `var/neodesk-pack`, and a marked block of `<list>` lines in `ossec.conf` |
| NeoDesk, through the API | The pack's rule and decoder files, and lists the manager didn't have. Never `ossec.conf`, never a list that is there |

The rule and decoder files under the pack's names
(`0011-neodesk_decoders.xml`, `0011-neodesk_rules.xml`,
`0012-neodesk_correlation.xml`, and any later `NNNN-neodesk_*.xml`) are
NeoDesk's, like the files of a package: an update replaces them, and
edits in them are lost. Put rules of your own in a file of your own (see
[Rules of your own](#rules-of-your-own)). A file under one of these names
that doesn't start with the pack's header is not NeoDesk's: an install
or a removal refuses, names it and changes nothing, and putting files
back after a failed run leaves it. Its role may delete only these files.

Before its first write the run keeps the files it replaces, sealed in
NeoDesk's database. A step that fails puts them back, and when the reload
had started, reloads again; NeoDesk drops the kept files only after the
configuration validated with the files of before. A run that stops half
way, because NeoDesk stopped, is put back by NeoDesk within minutes; while
the manager doesn't answer, `neodesk wazuh pack <connection>` says since
when and what to put back by hand. One run works at a time on a NeoDesk
server, and none starts while a run left files to put back. Two NeoDesk servers installing the pack on the same
manager at the same moment are not covered: run one at a time.

### Lists

Wazuh loads a CDB list only when the `<ruleset>` section of `ossec.conf`
declares it, and an upload through the API doesn't declare it. Lists are
the admin's: NeoDesk creates a pack's list only where the manager has
none, with an upload that never overwrites, and never changes or removes a
list, also not when it puts files back or removes the pack. It reads
which lists the manager declares. A rule file that uses an undeclared list
is left out (one that is already there stays as it is), and the install
ends as partial with the exact lines to add, for example:

```xml
<ruleset>
  ...
  <list>etc/lists/neodesk-servers</list>
</ruleset>
```

Add them (on every node of a cluster), reload or restart the manager, and
install again: that install completes the pack. `install.sh` writes these
lines itself. A removal leaves the lists and these lines, and names both.

### A pack installed with install.sh

NeoDesk can't read the record `install.sh` keeps in
`/var/ossec/var/neodesk-pack/installed.json`. The files `install.sh`
installed carry the pack's header, so NeoDesk replaces them like its own.

The record of `install.sh` stays on the manager and NeoDesk doesn't touch
it. Once NeoDesk installed another version, `install.sh` refuses the
files, because they differ from its record, and changes nothing. Use one
of the two:

- To stay with NeoDesk, delete the record on the manager:
  `sudo rm /var/ossec/var/neodesk-pack/installed.json`. The block of
  `<list>` lines `install.sh` wrote stays; NeoDesk needs those lines.
- To go back to `install.sh`, remove the pack in NeoDesk
  (`neodesk wazuh pack-uninstall <connection>`), then run `install.sh`.
  With the files gone it installs again and writes a new record.

The rule id base must match: NeoDesk refuses a pack of another base. Set
the connection's base to the one installed (`pack_base_rule_id`), or remove the
installed pack first.

## Dashboards

Open these dashboards under **Dashboard Management → Dashboards** after
installing the rules and sending NeoDesk events.

| Dashboard | What it shows |
|---|---|
| NeoDesk overview | Events by category and alert level (highest first), correlation alerts by rule and time, recent correlation alerts with details and console links, installation counts, top rules, devices and accounts, and recent events |
| NeoDesk remote sessions | Starts by time, kind, transport and attendance, top operators and devices, starts by UTC hour, refusals by time and reason, file transfers by time and direction, alarms by kind, and recent session activity |
| NeoDesk sign-ins and accounts | Successes and failures, brute-force alerts and their latest matches, failures by address and account, lockouts, second-factor events, and account and role changes |
| NeoDesk administration and fleet | Audit entries by category, audit entries at level 7 or higher, access changes, backup and recording activity, task starts by type and account, and fleet run status and failures |
| NeoDesk security events | Security reports over time by type, by reason and by address, relay node reports, device token refusals, waiting join requests, and suppression summaries |

The time picker uses the alert timestamp, when Wazuh handled the event.
Panels for specific event types fill in as those events reach the alerts index.
Panel titles and labels are in English. When several installations share the
same Wazuh index, open a cell in **Alerts by installation** and use **Filter
for value** to narrow the overview to that installation. The installation ID
is the one NeoDesk includes with each event. Correlation panels recognize
`neodesk_correlation` at any exported rule base and match the original
descriptions for alerts already in the index. You can rename an overridden
rule and keep it in the panels by retaining `neodesk` and `neodesk_correlation`,
plus `neodesk_signin` for the two brute-force rules. Import the dashboards
with overwrite enabled before updating the pack and your overrides, or
update in either order if you use the shipped descriptions.
The dashboard file references your tenant's existing `wazuh-alerts-*`
index pattern.

File transfer charts count reports from devices. The latest transfers show
direction, file count and size when recorded. A value too long for its
column ends in an ellipsis; Discover shows the whole alert. Recent tables
show the latest alert per NeoDesk event ID. A list of values that has more
values than rows ends in a row that says how many more. Charts count
a resent event again if Wazuh writes another alert. File names and paths are
available in the underlying event only when the forwarding target enables them.

The security charts count alert records. Relay nodes and device token checks
can report several occurrences in one alert. The **Security event suppression
summaries** table shows separately how many reports a cap omitted.

### Prepare the alert fields

Session duration is shown only in the latest sessions table, in seconds, since
Wazuh 4.x indexes decoded numbers as keywords.

Open the Wazuh home page once in the tenant that will hold the dashboards.
Its health check creates the default index pattern with the ID
`wazuh-alerts-*`, which these saved objects reference. A pattern created
by hand can have the same title with a different ID. If that prevents the
health check from creating the default, a dashboard administrator can
create the default in that tenant through the Saved Objects API. Send
`POST /api/saved_objects/index-pattern/wazuh-alerts-%2A` with
`{"attributes":{"title":"wazuh-alerts-*","timeFieldName":"timestamp"}}`. Then
open the Wazuh app once: its health check fills in the field list, and on a
pattern created this way it also replaces the field formats. Set the link
format described below after that visit.

Import the dashboards after NeoDesk's first event has reached Wazuh: turn on
[sending events](#sending-events-to-wazuh) and wait until the connection's
arrival check passes. Before that, the alerts index has no NeoDesk field,
and the charts and tables built on the fields every NeoDesk event carries
show "Could not locate that index-pattern-field" instead of **No results
found**. The import script says so when it finds no NeoDesk field. The
panels recover once the first event is indexed and someone opens the Wazuh
app.

After that, the panels don't need any more NeoDesk fields in the index
pattern. Wazuh adds a field to the alerts index when the first alert that
carries it arrives, and the Wazuh app's health check rebuilds the pattern's
field list from the index each time it runs. Tables that need a field only
some events carry are Vega panels that query the alerts index directly, and
charts split by such a field use Lucene filters. On a Wazuh that hasn't seen
those events yet, these panels show **No results found**.

The Vega tables (the lists of values and the "Latest" tables) can't filter
the dashboard by a clicked value, sort by a column or download as CSV. Their
**Alert time** is in the browser's time zone, not the one set in the
dashboard's advanced settings. Discover has all of that for the same alerts.

### Import or update

In the dashboard UI, open **Dashboard Management →
Saved objects → Import** and select
[`neodesk-dashboards.ndjson`](dashboards/neodesk-dashboards.ndjson). Enable
overwrite for updates. The five dashboards appear under **Dashboards**. Use
the import script to clean up saved searches from earlier versions.

To import with the script, run this from `contrib/wazuh/` with the dashboard
URL and a login that can write saved objects in your tenant.

```sh
bash dashboards/import.sh --url https://dashboard.example.com --user analyst \
  --password-file /path/to/password
```

If multitenancy is enabled, select the target tenant in the UI or pass
`--tenant TENANT` to the script. Leave out `--password-file` to read one
password line from stdin. Use `--cacert` if the dashboard uses a private
CA. The script requires HTTPS unless you pass `--allow-http`.

On Windows, run the script in Git Bash. It needs a Python 3 that runs as
`python3` or `python` in that shell; the Microsoft Store placeholder for
`python` doesn't count. Without one, the script stops before it changes
anything. If curl uses Windows Schannel and reports a revocation error with
your private CA, `--ssl-no-revoke` turns off revocation checks for the import.

The recent tables show console links as text, because the dashboard opens
no link from a Vega panel unless `vis_type_vega.enableExternalUrls: true` is
set in `opensearch_dashboards.yml`. To make console links clickable in
Discover, edit `data.neodesk.link` on `wazuh-alerts-*`. Set the format to
**Url** and type to **Link**, use `{{rawValue}}` as the URL template and as
the label template, so the link shows its address, then save. The optional
`--link-format` import flag applies those settings to that field in the
selected tenant and preserves the other field formats. Wazuh's health check keeps field formats
when it refreshes the field list of a pattern the Wazuh app created.

### Remove

Run the same import command with `--remove` to delete these dashboards
and their panels by saved object ID. In the UI, you can delete the five
dashboards and their NeoDesk searches and visualizations under **Saved
objects**. The script also removes the NeoDesk searches from older dashboard
imports. The alerts index pattern and its field formats stay in place.

## Rule ids

The pack uses the 1000 rule ids from 117000 to 117999:

| Ids | Rules |
|---|---|
| 117000 | The root rule: every NeoDesk event (level 0, no alert) |
| 117001 to 117049 | A rule per kind of event: sessions, sign-ins, administration, fleet, devices, security, responses, alerts, support, the integration itself (level 0) |
| 117050 to 117199 | A rule per event type, such as `session.started` |
| 117200 to 117899 | A rule per audit log action, such as `role_changed` |
| 117900 to 117999 | Correlation rules, which look at several events together or at a list |

An id always means the same event in every release, so rules of your own
can rely on it. When ids of this range are taken on your manager, export
the pack with another base. Every id moves by the same amount, and the
1000 ids must stay inside Wazuh's range for custom rules, 100000 to 120000:

```sh
neodesk-server wazuh pack export --base 101000 --out neodesk-wazuh-pack
sudo bash install.sh --pack neodesk-wazuh-pack
```

## Levels and groups

| Level | What it means | Examples |
|---|---|---|
| 3 | Routine work | A session started, a ticket changed |
| 4 | Routine work that failed or touches monitoring and recordings | An alert rule paused |
| 5 to 6 | Access starts, ends or widens | A sign-in failed, a device password shown, an access policy changed |
| 7 to 8 | Strong changes to access | A role or API token created, two-factor sign-in reset by an admin, a backup restored |
| 10 | Something that looks like an attack | Locked out after failed sign-ins, a banned device signing in, many failed sign-ins from one address |
| 11 | An attack that likely worked | A sign-in that works right after many failed ones from the same address |

Wazuh stores alerts from level 3 by default, so every event with a rule of its own
shows up. MITRE ATT&CK techniques are only on rules of level 8 and up.

Every rule is in the group `neodesk` and in one group of its kind:
`neodesk_session`, `neodesk_signin`, `neodesk_admin`, `neodesk_fleet`,
`neodesk_device`, `neodesk_security`, `neodesk_response`, `neodesk_alert`,
`neodesk_support` or `neodesk_integration`. Sign-ins are also in Wazuh's
`authentication_success` or `authentication_failed`. Compliance tags
(PCI DSS, GDPR, HIPAA, NIST 800-53, TSC) are on the rules where the event
is what the control asks to log, and show in alerts as `rule.pci_dss`,
`rule.gdpr` and so on.

An audit log action or a sign-in that the pack has no rule for, for
example from a newer NeoDesk server, still raises the rule of its event
type: 117069 for audit log entries, 117070 to 117075 for sign-ins.

## Check that it works

Paste an event into `wazuh-logtest` on the manager:

```sh
echo '{"integration":"neodesk","neodesk":{"schema":1,"event":{"type":"session.started","category":"session","action":"session_started"}}}' |
    sudo /var/ossec/bin/wazuh-logtest
```

The end of the output names the rule:

```
**Phase 3: Completed filtering (rules).
	id: '117063'
	level: '3'
	description: 'NeoDesk: Remote session started'
	groups: '['neodesk', 'neodesk_session']'
```

To check every rule at once, run the test events and the tests of the
correlation rules through logtest, as the install does:

```sh
sudo /var/ossec/framework/python/bin/python3 neodesk_pack.py logtest \
    --vectors pack/neodesk_vectors.jsonl --sequences pack/neodesk_sequences.jsonl
```

Each test of a correlation rule takes a logtest session of its own, about
1.5 seconds; with `<threads>` raised in the `<rule_test>` section of
`ossec.conf`, `--threads 4` runs four at a time.

## Rules of your own

Hang them on the pack's ids with `if_sid`, in a file of your own (not in
`0011-neodesk_rules.xml`, which an update replaces; `local_rules.xml` works,
since it loads after the pack). For example, a louder alert
when a role changes outside office hours:

```xml
<group name="local,">
  <rule id="100100" level="12">
    <if_sid>117575</if_sid>
    <time>6 pm - 8 am</time>
    <description>NeoDesk role changed outside office hours</description>
  </rule>
</group>
```

## Correlation rules

The shipped correlation rules carry the `neodesk_correlation` group at
every rule base. Select it in your own Wazuh rules and dashboards. The
shipped dashboards also match the original descriptions so that alerts
already indexed before the group was added still appear.

These rules look at more than one event, or at one event and a list.
Wazuh keeps the earlier events in its memory for the time frame (a restart
of the manager forgets them) and counts per agent: NeoDesk's events come
from the agent on the NeoDesk host or from the manager, so they count
together. Every counting rule also counts per NeoDesk server: it compares
`neodesk.server.instance`, so two NeoDesk servers that send to one Wazuh
never add up. Each rule hangs on the rules of the events it looks at, and
when its condition holds its alert takes the place of that event's own.

| Id | Level | Raises an alert when | Thresholds | MITRE |
|---|---|---|---|---|
| 117900 | 10 | 6 sign-ins fail from one address within 300 s: failed passwords, sign-ins blocked while an account or address is locked, and wrong second factors, at the console and the client, also for different accounts | 6 failures, 300 s | T1110 |
| 117901 | 11 | A sign-in works from an address after 5 or more failed ones from it within 900 s; once, not for every later sign-in | 5 failures before it, 900 s | T1110 |
| 117902 | 7 | One account (or API token) deletes or bans 10 devices within 600 s; a bulk delete counts once | 10 removals, 600 s | |
| 117903 | | Kept for a large fleet task by an account that never started one; not in the pack yet | 50 or more devices | |
| 117904 | 7 | A remote session starts to a device in `neodesk-work-hours` before 07:00 or after 19:00 on the manager's clock | 07:00 to 19:00 | |
| 117905 | 7 | A remote session starts to a device in `neodesk-work-hours` on a Saturday or Sunday by day (working days Monday to Friday) | Monday to Friday | |
| 117906 | 8 | A remote session starts to a device in `neodesk-critical-devices` | none | |
| 117907 | 7 | Two audit entries of one NeoDesk server arrive with the same sequence number and different contents within 21600 s (six hours) | 21600 s | |

Why these values: six failures is more than a person mistyping a password
and below NeoDesk's own limits (10 per account and address, 30 per address
in 15 minutes), so Wazuh sees the attempt while NeoDesk still lets it
through; 900 s is NeoDesk's own window for failed sign-ins; ten removals
is more than a cleanup by hand; six hours of audit entries covers a
database put back to a backup of the same working day, and Wazuh keeps
every audit entry of that window in memory.

What they catch and don't:

- 117900 counts per address and NeoDesk server. Guessing spread over many
  addresses, or slower than six tries in five minutes, isn't seen; each
  IPv6 address counts on its own, not by /64 as NeoDesk's own limit does.
  Events without an address don't count. After an alert Wazuh starts
  again: the 12th failure raises it again.
- 117901 raises once per run of failures: the failures it counted don't
  count again, so colleagues signing in from the same office address
  afterwards stay quiet. It misses a sign-in after fewer than five
  failures, from another address or server, or more than 15 minutes
  later. It is level 11, not lower, because Wazuh doesn't show a rule the
  events another counting rule already counted at its own level or above:
  117900 counts the failures at level 10.
- 117902 counts per account and server; a bulk delete is one audit entry,
  whatever number of devices it removed (its own rule raises it).
- 117903 needs memory Wazuh's rules don't have ("an account that never
  started a task"): NeoDesk will keep `neodesk-operators` filled with the
  accounts that did. It waits for a stable account id on the fleet events
  and for that synchronisation, and isn't in the pack until then.
- 117904 and 117905 are a policy signal for devices you put on the list,
  not proof of an attack. They use the manager's local time when it
  processes the event, not the device's time zone; Wazuh counts 07:00 and
  19:00 as working hours, 19:01 is the first minute outside. At night on
  a weekend 117904 answers: of two rules of the same level Wazuh tries the
  one loaded first. 117905 takes the weekday from when analysisd last
  received an event, which on a manager that gets events is now. Public
  holidays aren't known.
- 117906 answers for every session to a listed device; for a device that
  is also in `neodesk-work-hours` it answers outside working hours too,
  since its level is higher than 117904 and 117905.
- 117907 is an integrity anomaly to look at, not proof of tampering: a
  restore from a backup followed by new entries produces it too. Wazuh
  can't compare numbers, so a log that only lost entries at its end, or
  went back further than six hours, isn't seen. The same entry delivered
  twice has the same hash and doesn't count. Entries another counting rule
  already counted (the failures of 117900, the removals of 117902) aren't
  compared.

NeoDesk can act on two of them itself (Rules, Alerts and automation, Responses):

- 117900 bans the address on the server's blocklist for a time, when the
  ban after many failed sign-ins is switched on (it needs
  `device.isolate` and a confirmation). The blocklist keeps the devices
  and NeoDesk Desktop behind the address off the server; console sign-ins
  aren't affected. The ban acts only on alerts of this installation's own
  events that reached the manager through the file NeoDesk's agent reads
  (file mode), with the agent and location of the heartbeat the
  connection's delivery check found. In API mode every event is agent 000
  at `API-Webhook`, whoever sent it, and a syslog sender's address can be
  forged, so in those modes nothing is banned and the console says why.
  It never bans a loopback, private, link-local or shared (CGNAT)
  address, also in its NAT64 or 6to4 form, an address of this server, its
  endpoints or relay nodes, the server's or the console's trusted proxies,
  or a Wazuh manager's. For an address a device or a signed-in NeoDesk
  Desktop connected from in the last 24 hours (also one a device has left
  since) it writes a proposal instead, which a person bans by hand.
- 117902 proposes to revoke the API token; a person revokes it.

A ban ends at its time (60 minutes unless set, at most seven days); the
server then takes the address off the blocklist. A device that comes back
to a banned address meanwhile can't reach the server until then, and
joins again by itself afterwards. An administrator lifts a ban earlier by
removing the address from the blocklist (`DELETE /api/blocklist/<address>`
with the permission `blocklist.edit`); the log of automatic responses then
shows it lifted.

What Wazuh's rules can't express, NeoDesk detects itself and sends as an
event with a rule of its own: a newly raised role used at once
(`security.raised_role_used`, 117108), sessions of one account to many
different devices (`security.session_sweep`, 117109), an account's first
fleet task on many devices (`security.first_fleet_task`, 117110) and a
broken audit log (`security.audit_chain_broken`, 117111). The thresholds
are settings in NeoDesk (`neodesk audit detections`).

### Which rule answers

The rule id a single event raises (the tables above and the test events in
`pack/neodesk_vectors.jsonl`) is what it raises on its own. In a stream of
events, a correlation rule answers instead when its condition holds: the
sixth failed sign-in from one address raises 117900, not the failure's
own rule. A rule of your own that hangs on the session rule (117063) at
level 7 answers for an ordinary session, 117906 still takes over for a
critical device (level 8 is tried first), and a time rule takes over from
both of yours for a listed device outside working hours. Wazuh tries the
children of a rule highest level first and, of the same level, the one
loaded first.

analysisd decodes events in several threads, so events that arrive in one
burst can reach the rules in another order than they were sent. A
follow-up can then be seen before its trigger, and a correlation is missed
or fires on another event of the burst. NeoDesk sends events as they
happen, which keeps this rare; the CI check sends each step after the
alert of the one before.

NeoDesk sends the installation's UUID as `neodesk.server.instance`.
All nodes sharing the database use the same value. Read it as
`server_instance` in the event target's GET response. The ID travels
with the database through backups, restores and database moves. A
parallel copy restored from the same database uses the same ID. NeoDesk
has no reset command for this ID. To keep their events distinct, send
the copy's events to a separate Wazuh manager.

The audit-chain rule also compares `neodesk.server.url`. Give the
cluster one public console URL so the field is present and consistent
across its nodes.

### Change or switch off a correlation rule

Don't edit `0012-neodesk_correlation.xml`; an update replaces it. Replace
a rule in a file of your own with `overwrite="yes"` and the same id. Wazuh
keeps the rule's place (`if_sid`, `if_group`, `if_matched_sid` and
`if_matched_group` stay as the pack wrote them) and takes the rest from
yours. Copy the rule from the pack's file and change what you need, for
example eight failures in ten minutes:

```xml
<group name="local,">
  <rule id="117900" level="10" frequency="8" timeframe="600" overwrite="yes">
    <if_sid>117071, 117072, 117075, 117227, 117228, 117229, 117234, 117439, 117440, 117664, 117666</if_sid>
    <if_matched_group>authentication_failed</if_matched_group>
    <same_field>neodesk.actor.ip</same_field>
    <same_field>neodesk.server.instance</same_field>
    <field name="neodesk.actor.ip" type="pcre2">^.+\z</field>
    <description>NeoDesk: Many failed sign-ins from one address</description>
    <mitre>
      <id>T1110</id>
    </mitre>
    <group>neodesk,neodesk_correlation,neodesk_signin,authentication_failures,</group>
  </rule>
</group>
```

To switch one rule off, overwrite it with a condition no event meets, such
as `<field name="integration" type="pcre2">^off\z</field>`: the event then
raises its own rule as if the correlation rule weren't there. A rule that
looks at a list is off while its list is empty. The working hours of 117904
are its `<time>`; overwrite it with other hours (`<time>!06:00 - 22:00</time>`
means before 06:00 and after 22:00). The days of 117905 are its
`<weekday>` (`weekends`, `weekdays`, a day or a range such as
`saturday - sunday`).

To switch all of them off, leave the file out in `ossec.conf`, next to
Wazuh's own `<rule_exclude>` lines:

```xml
<rule_exclude>0012-neodesk_correlation.xml</rule_exclude>
```

`install.sh` notices both: it lists a replaced rule as yours and doesn't
check its tests, and with the file left out it checks none of them.

## Endpoint rules

The NeoDesk app on a device (Desktop, the Companion, Headless) can write
its own events to a device audit file that the device's Wazuh agent
reads: sessions let in or refused, file transfers, terminals, changes to
unattended access and to the servers. Each line raises its own rule
(117094 to 117107, `client.*` in the rule table), with
`neodesk.event.origin` `device`. Add the file to the agent with
`log_format` `json`:

```xml
<localfile>
  <log_format>json</log_format>
  <location>/var/lib/neodesk-audit/device-audit.json</location>
</localfile>
```

The location is `C:\Program Files\NeoDesk Audit\device-audit.json` on
Windows and `/Library/Logs/NeoDesk Audit/device-audit.json` on macOS. The
rules 117094 to 117107 take a line only from these paths: a JSON line
someone puts in syslog (`logger -t neodesk`) or in another file an agent
reads raises no device rule. Who administers the device can still write
the file itself.

The device decoder (`neodesk-device`, in alerts as `decoder.name`) takes
these lines before Wazuh's JSON decoder: lines that start like the app
writes them and whose event object has `"origin":"device"`. Every other
line, the server's own events included, still goes to Wazuh's JSON
decoder. It decodes the line as JSON and adds the host of the session's ID
server and relay without scheme, port, brackets or a trailing dot, as
`neodesk_hosts.rendezvous` and `neodesk_hosts.relay`, so the rules below
can look them up in `neodesk-servers`. The app writes host names in lower
case, and Wazuh's decoders can't change case, so the list holds them in
lower case too.

The rules in `1000-neodesk_endpoint.xml`:

| Id | Level | Raises an alert when | Thresholds | MITRE |
|---|---|---|---|---|
| 117908 | 12 | A device lets in a session that came through an ID server whose host isn't in `neodesk-servers` | none | T1219 |
| 117909 | 12 | A device lets in a relayed session whose relay isn't in `neodesk-servers` | none | T1219 |
| 117910 | 13 | Wazuh's rule 60154 for event 4732 (a member added to a Windows device's local Administrators group; a removal, 4733, doesn't count) within 1800 s after the device let in a session, on the same agent | 1800 s | T1098 |
| 117911 | 13 | Wazuh's rule 2946 (usermod added a user to a group) for sudo, wheel or admin within 1800 s after the device let in a session, on the same agent; Wazuh 4.14 and later | 1800 s; sudo, wheel, admin | T1098 |
| 117912 | 13 | Wazuh's rule 63103 (Security log cleared) or 63104 (another log cleared) within 1800 s after the device let in a session, on the same agent | 1800 s | T1070.001 |
| 117913 | 13 | Wazuh's rule 62152, 62157 or 62159 (Defender switched off) within 1800 s after the device let in a session, on the same agent | 1800 s | T1562.001 |
| 117914 | 13 | Wazuh's rule 67005 (Windows firewall switched off) within 1800 s after the device let in a session, on the same agent | 1800 s | T1562.004 |
| 117915 | 13 | Wazuh's rule 2960 (gpasswd added a user to a group) for sudo, wheel or admin within 1800 s after the device let in a session, on the same agent | 1800 s; sudo, wheel, admin | T1098 |
| 117916 | 5 | A device lets in a direct session to its own port, through no ID server or relay | route direct | |
| 117917 | 10 | A device lets in a direct session while `neodesk-servers` is kept: the session came past every server the list names | route direct | T1219 |

"After a session" means after any rule of the group
`neodesk_session_let_in` on the same agent: 117094 itself, or 117908,
117909, 117916 or 117917, which answer for it. All the endpoint rules
are in the group `neodesk_endpoint`; NeoDesk's alert import takes their
alerts as detections on a device, so NeoDesk's own "Wazuh alert" rules
(the server-made level 12 rule too) raise them, while the device's plain
session lines (117094 to 117107) count as NeoDesk events.

117908, 117909 and 117917 stay quiet until `neodesk-servers` holds the line
`neodesk:maintained` next to your hosts. While the list holds only its
placeholder (or hosts without that line) every session would look like
one through an unknown server, so the rules wait for someone to keep the
list. Fill it with every ID server and relay your devices use, by host
name or address as the devices have it set, without port, in lower case,
IPv6 in its short form (`2001:db8::7`, not `2001:0db8:0:0:0:0:0:7`) in
double quotes without brackets. An entry in another form never matches:
`install.sh` and the console's install name such entries with a warning
and the form to write, and install the pack anyway. A kept list:

```
neodesk:maintained
desk.example.com:server
relay-fra.example.com:relay
"2001:db8::7":relay
```

Then have Wazuh read it again (see Lists). A direct session to the
device's own port names no server and raises neither rule; its own rule
117094 shows it.

117910 to 117915 need Wazuh's own rules they hang on, and what those
need: the agent reading the Windows Security channel with security group
management audited (60154), the authentication log on Linux (2946, 2960;
Wazuh 4.10 has no rule 2946, so 117911 answers only on 4.14 and later),
the Eventlog provider's events in the Security and System channels (63103,
63104), Defender's channel (62152, 62157, 62159) and the firewall's
(67005). Wazuh looks only at the same agent's earlier events, so a
session on one device and a change on another never add up. When a
site's ruleset leaves out one of these stock rules (`rule_exclude`),
Wazuh drops the endpoint rule that hangs on it with a warning (7620), and
the other rules load as before. Wazuh drops a rule when any one of its
parents is missing, so each endpoint rule hangs on rules of one of
Wazuh's files only. NeoDesk's installer lists the rules Wazuh left out
this way after an install, each with the Wazuh rule it needs; with
`install.sh` the warning is in the manager's log. Wazuh has no stock rules for a cleared log or
switched-off protection on Linux and macOS, nor for a new administrator
on macOS, so these rules don't cover them. Thirty minutes is what someone
does right after getting in; a change late in a long session is not tied
to it.

### The NeoDesk client's configuration checks

For an agent NeoDesk doesn't manage, `neodesk wazuh sca-policy <connection> --os linux --product neodesk-headless --format deb` (or the download on the connection's page) prints the policy the agent job places; save it under the name in its `file:` line next to `ossec.conf` (`/var/ossec/etc/`, on Windows `C:\Program Files (x86)\ossec-agent\`) and add `<sca><policies><policy>/var/ossec/etc/neodesk-client-1a2b3c4d.yml</policy></policies></sca>` with its full path to `ossec.conf`.
Its checks (ids 950000 to 950099) read the client's config files and the registry; with a minimum version on the connection they also ask `dpkg-query` or `rpm` (`--format`), the only commands in it; NeoDesk Headless from the tar.gz has no package and fails that check. On Windows the check reads the version NeoDesk Desktop and Headless keep in `HKEY_LOCAL_MACHINE\SOFTWARE\NeoDesk\<app name>` (value `Version`); clients released up to 1.6.0 don't write it and fail the check, and the Companion gets no version check. A pre-release of the minimum itself fails it (1.6.0-rc.4 against 1.6.0). They show in the device's configuration checks.
On Linux the `wazuh` group can write `/var/ossec/etc`, so Wazuh's own account could change the policy and the commands root runs for it; it can already do that through `ossec.conf`.
A new policy from NeoDesk has a new name: replace the file and the line, or the agent keeps the old one.

## Lists

| List | Key | Value | Used by |
|---|---|---|---|
| `neodesk-servers` | Host name or address of a NeoDesk server or relay | `server` or `relay` | 117908, 117909 |
| `neodesk-critical-devices` | NeoDesk device id | Device name | 117906 |
| `neodesk-operators` | NeoDesk account id | User name | 117903, when it ships |
| `neodesk-device-agents` | Wazuh agent id | NeoDesk device id | dashboards and later rules |
| `neodesk-work-hours` | NeoDesk device id | Device name | 117904, 117905 |

Each list ships with one placeholder line, `_neodesk_none:no entries yet`,
and nothing else: Wazuh's API (`PUT /lists/files`) refuses an empty list
and lines without a colon, so a list can't ship empty or with a comment.
No device id, account id, host name or agent id starts with an
underscore, so the placeholder never matches and the rules that use a list
raise nothing until it is filled; the placeholder can stay or go when you
add entries. What each list holds is in `pack/manifest.json` under `lists`
(`description`, `key`, `value`). NeoDesk keeps them in sync through
Wazuh's API once it is connected to Wazuh (the device groups you pick for
critical devices and working hours, the agents linked to devices). An
update of the pack keeps a list with entries as it is. `install.sh
--uninstall` keeps it too and says so, and it never deletes the `.cdb`
files Wazuh compiles from the lists: it names them, and you may remove
lists and `.cdb` files you don't need by hand.

To fill a list by hand, add one line per entry, the key, a colon and the
value (no empty lines and no comments), then have Wazuh read it again (`sudo bash install.sh` again, a
reload with `neodesk_pack.py reload` on 4.13 and later, or a restart of the
manager):

```
123456789:Domain controller
"2001:db8::10":relay
```

Each key appears once. A key ends at its first colon, so a key with
a colon (an IPv6 address) goes in double quotes; a double quote inside a
key breaks the lookup, and spaces at either end belong to the key. Keys
are matched exactly, in the case given: write host names in lower case.
`pack/manifest.json` gives, under `lists`, what NeoDesk writes into each
list (`key_pattern`, `value_pattern`), and keys and values outside them
are not supported.

`neodesk-operators` and `neodesk-servers` are the lists rules check for
a missing entry. An empty list would make every large fleet task look new
and every session come through an unknown server, so those rules also
need the line `neodesk:maintained` in the list, which says someone keeps
it. Until it is there they stay quiet.

### Lists with NeoDesk's own installer

NeoDesk's installer creates the lists through Wazuh's API where the
manager has none, and never changes the manager's `ossec.conf`. It installs `0012-neodesk_correlation.xml`
and `1000-neodesk_endpoint.xml`, the files that need lists (`needs_lists` in the manifest), once these
lines are inside the `<ruleset>` section of `/var/ossec/etc/ossec.conf`,
and shows them until then:

```xml
<list>etc/lists/neodesk-servers</list>
<list>etc/lists/neodesk-critical-devices</list>
<list>etc/lists/neodesk-operators</list>
<list>etc/lists/neodesk-device-agents</list>
<list>etc/lists/neodesk-work-hours</list>
```

Add them inside the existing `<ruleset>` section (a second one replaces
the lists of the first), check with `sudo /var/ossec/bin/wazuh-analysisd -t`
and restart the manager or reload analysisd. `install.sh` writes the same
lines between its marks itself; use one or the other.

On a cluster, the master copies the lists and rule files to the workers.
Each worker has its own `ossec.conf`. Add the pack's `<list>` lines to
each worker's file, check it with `wazuh-analysisd -t` and reload or
restart the worker. Take those lines out again after an uninstall. A worker without them
drops the rules that use the lists with a warning only (7616), and those
rules then never answer there.

## Update

Get the files of the new NeoDesk release (this folder, or
`neodesk-server wazuh pack export` from the new server) and run
`install.sh` again. It replaces the rule and decoder files, keeps lists
with entries, and keeps the previous files when the new pack doesn't
pass. `pack/manifest.json` has the pack's version; the header of each XML
file names it too.

## Remove

```sh
sudo bash install.sh --uninstall
```

It removes the rule and decoder files, the lists it installed that nobody
changed since and its lines in `ossec.conf`, checks the configuration and reloads or restarts the
manager like the install. Lists with entries stay, and the script names
them, and names the `.cdb` files Wazuh compiled, which it leaves. When
rules of your own still hang on the pack's ids or use its lists,
Wazuh would drop them without an error, so the script names them, keeps the
pack and stops; remove or change those rules first. Afterwards
`/var/ossec/var/neodesk-pack` is gone.

## Sending events to Wazuh

Open the event settings of a connection with `neodesk wazuh events-show <id>`.
The target starts switched off. To enable it in the default file mode, run
`neodesk wazuh events-update <id> -F enabled=true`. An empty event list
subscribes to every eligible type. An organization connection receives
only its organization's events and excludes audit entries and sign-ins.
File paths and file names are off by default. Enable them explicitly
with `--include-file-names=true`. Custom device fields are off by default. When enabled, restricted fields
and fields from other organizations are excluded.

Pending deliveries keep their order and use the current settings when
sent. Switching off pauses the backlog. A known unsupported Wazuh version
pauses API delivery. Pending deliveries survive a NeoDesk restart or an
extended receiver outage. Use `neodesk wazuh events-deliveries <id>` to
see the queue. A delivery is at least once up to the acknowledgment each
transport offers below. Use `neodesk.event.id` to identify duplicates.

### File

A delivery is acknowledged when NeoDesk has written and synced its line
to `<data dir>/wazuh/neodesk.json`. The target's GET response reports
the absolute path as `file_path`. Wazuh attributes the events to the
agent that reads the file.

On a native installation, use `file_path` as the `location` in the
[localfile.xml](localfile.xml) example. The path is `wazuh/neodesk.json`
under the console's `DATA_DIR`, which defaults to `data` under
`CONSOLE_DIR`. With the Compose example, NeoDesk writes
`/app/data/wazuh/neodesk.json` in the container. The host agent uses
`/var/lib/neodesk/wazuh/neodesk.json` as shown in the example.

Keep `only-future-events` set to `no`. Configure the agent on every
host in a NeoDesk cluster with the path it can read. One NeoDesk
instance holds the `wazuh-file` lease and appends lines.

Set `WAZUH_FILE_GID` on the NeoDesk server to the numeric group of the
agent. The NeoDesk process must be allowed to assign that group, and the
agent must be able to traverse the host data directory. For Docker,
[compose.file.yml](compose.file.yml) bind mounts just the event directory.
Create `/var/lib/neodesk/wazuh` on the host with the NeoDesk process's UID
and group, and give the Wazuh agent access to that group. On an existing
installation, use NeoDesk's current `PGID` as `WAZUH_FILE_GID`. Point the
agent at the host path and restart it after changing its configuration.

Only one connection can enable file mode. The agent reading this path
has a single destination. Even for a connection scoped to an organization,
the file goes to the manager the host agent is enrolled with. Before moving the file to a different Wazuh
server, account for the events already in the current and rotated files.

The writer rotates by rename at 50 MB and keeps five rotated files.
It waits five minutes between rotations and pauses delivery if the
current file reaches 200 MB during that wait. An agent that is down
across a rotation never reads the lines in the file it missed. A write
acknowledgment confirms the sync to disk. The agent's uptake is checked
separately.

### API and syslog

Use API mode with Wazuh 4.8 or later in the 4.x series and a Wazuh API
user with `event:ingest`. NeoDesk sends at most 100 lines per request,
defaulting to 20 requests per minute and allowing up to 30. The
connection's own request budget also applies and reserves five requests
per minute for other operations. Wazuh's answer confirms
which lines it passed to analysisd. NeoDesk retries transient refusals
and keeps confirmed lines out of subsequent attempts. This mode attributes
events to the manager.

For syslog, configure the manager's input to accept the NeoDesk server
addresses. Set `mode=syslog` and `syslog_address=tcp://manager:514` or
`udp://manager:514`. The input accepts no TLS. NeoDesk sends the JSON line
with the RFC 3164 header, a UTC timestamp and the tag `neodesk`. A
successful write confirms that the local socket accepted the frame.
TCP sends a newline after each frame and UDP sends one frame per datagram.

### Checking the delivery path

Run `neodesk wazuh events-test <id>` to send a heartbeat through the
ordered queue and look for it in the indexer. The command returns a
pending check. Read the result with `neodesk wazuh events-show <id>`.
A cluster checks enabled targets hourly, up to four at a time. The
result appears on the event target and in Prometheus metrics.

A connection with no indexer reader is reported as `not_checked`.
The check distinguishes a heartbeat that was never sent, a failed or
incomplete indexer search, a heartbeat missing after the wait, and an
alert found with its elapsed time. When the search works but the
heartbeat is missing, the check also looks for any recent NeoDesk alert.
If other events are arriving, verify the heartbeat rule from the
current content pack.

## Reading alerts from Wazuh

Switch the import on with `neodesk wazuh alert-import-update <id> -F enabled=true`
(add `-F backfill_hours=24` to read the last day too). NeoDesk then reads the
connection's indexer every 15 seconds: alerts of `min_level` (7) and higher,
from the switch-on up to now, of the connection's own manager only. Several
managers can write into one indexer, so NeoDesk asks for `cluster.name` when
the manager is a cluster and for `manager.name` otherwise, the names the
manager's API reports. It learns them when you test the connection and keeps
them current with the agent sync; until then it reads nothing.

Sweeps reread for alerts the indexer took in late. Each sweep rereads from
the start of the previous one minus `reach_minutes` (60 unless set, at most
1440), so every alert the indexer takes in at most `reach_minutes` after its
own time is read by the first sweep that starts after it arrived, however
long sweeps take. When a sweep runs longer than the reach, the state is
`rereading` with `reread_lag_seconds`: what comes late is read with that
delay. An alert that reaches the indexer later than the reach after its own
time is missed: Wazuh's alert documents carry no time of indexing.
`neodesk wazuh alert-import <id>` shows the reader's state and what it
counted, `late_count` among it.

A connection of an organization imports only the alerts of agents in its
own inventory, so it needs the agent sync and an agent group (without a
group, every agent of a shared manager would count as its own), and it
reads nothing until the agent sync read the whole agent list of that group
once.

An alert about an event this NeoDesk installation sent to Wazuh is kept and
shown, and never raises a NeoDesk alert. A NeoDesk alert raised from a Wazuh
alert, and the ticket and audit entries that follow from it, are never sent
to a Wazuh target. A plain syslog or CEF target pointed at a Wazuh manager is
your own wiring: NeoDesk can't tell where it leads, so leave the alert events
out of such a target, or let a rule of yours on the manager drop them.

### Wazuh alert rules

An alert rule of the type `wazuh_alert` raises NeoDesk alerts from imported
alerts, through maintenance windows, quiet hours and the cooldown like every
rule. The first import makes the rule "Wazuh alert of level 12 or higher":
critical, also for agents linked to no device, no recipients, and a cooldown
of 15 minutes per device or agent. A rule's `neodesk_events` lets alerts about
other NeoDesk installations' events match. `open_ticket` opens one ticket per
alert on the device the alert's agent is linked to when the ticket is opened;
an alert without a device opens nothing. A rule that raises more than
`brake_per_hour_count` alerts (60 unless set) within an hour pauses itself
with no end date (shown as paused by `brake`), writes `alert_rule_paused` to
the audit log and raises one alert about that. Resume the rule once the cause
is found.

What a raised alert sends (its event, its ticket, the ticket's event and audit
entry) is queued with it and sent by a job of its own, each step once. A step
that keeps failing gives up after eight tries; `alert-import` shows how many
steps wait (`work_waiting_count`) and gave up (`work_failed_count`).

A channel gets an alert raised from Wazuh only when the alert's organization
fits the channel's scope, also when the rule names the channel. The scope and
the device's organization are read again as each delivery goes out.
