// Package catalogue lists everything NeoDesk sends to Wazuh: a row per
// event type of the event queue and per audit action, and the field table
// of the event. The content pack (decoders, rules, lists), the docs
// tables and the logtest vectors are generated from it, so a new event
// type or audit action can't ship without its Wazuh rule.
//
// The package imports nothing from the console, so the event queue, the
// pack generator and the docs generator can all import it. Its tests
// type-check the server's sources to hold it to them.
//
// # Rows
//
// A row has its rule id as an offset from the pack's base (DefaultBase,
// 117000, or what the export is given), a category, a Wazuh level, a
// description, MITRE ATT&CK techniques, compliance tags, Wazuh groups,
// its place in the rule tree and a sample event (Sample).
//
// Levels: 3 for routine work; 4 for routine work that failed or that
// touches monitoring or recordings (an alert rule paused, a recording
// watched); 5 to 8 for changes to access (8 for the strongest: two
// factor taken off by an admin, a backup restored); 10 and up for
// detections. MITRE techniques only on rows that describe something
// suspicious, at level 8 and up, so Wazuh's MITRE view isn't filled with
// normal support work. An allowlist or a limiter doing its job is no
// detection; the correlation rules raise the level when such events pile
// up.
//
// # The rule tree
//
// Every rule names its parent and what it matches (Row.Parent, Row.Match,
// Root, Categories), so the generator has nothing to work out:
//
//	root                 integration = neodesk
//	├─ category rules    neodesk.event.category = <category>, type not audit.entry
//	│  └─ event types    neodesk.event.type = <type>
//	│     └─ sign-in steps (signin.* only)   neodesk.audit.action = <action>
//	└─ audit.entry       neodesk.event.type = audit.entry
//	   └─ audit actions  neodesk.audit.action = <action>
//
// An audit action carries its own category in event.category and in its
// groups, so dashboards and group filters see it where it belongs, while
// its rule hangs under audit.entry. The audit.entry and signin.* rules
// themselves catch actions without a rule of their own (from a newer
// server, with an older pack). TestRuleTree walks every sample down the
// tree, and contrib/wazuh/check.sh proves on real managers of every
// version CI tests that Wazuh picks child over parent the way the tree
// assumes: every vector, near misses of every key and events without a
// type or from another integration go through logtest.
//
// For the generator: Wazuh tries a rule's children in order and takes the
// first that matches before it falls back to the parent, and a field the
// event doesn't have fails a match even with negate="yes"; Reach walks a
// line the same way. Every valid
// event has event.type and event.category (Check requires them), so the
// tree holds for valid events. The generator (package pack) writes each
// match as PCRE2, case-sensitive, anchored and with the value escaped
// (<field name="neodesk.audit.action" type="pcre2">^role_changed\z</field>):
// an action keeps the case it is stored in (User_logged_in), which is
// what a rule sees.
//
// # Feeds and historical rows
//
// An audit action is written to the console's sealed audit log, to the
// signal server's server events, or to both (Row.Feeds). The audit feed
// sends the audit log, the server events feed the server events, both as
// audit.entry (sign-in steps of the audit log, and failed sign-ins at the
// API server that the console doesn't record, as signin.*). An action of
// the server events that an event type sends with more than the row holds
// names it (Row.CarriedBy) and has no type, no parent and no vector: one
// rule for one incident. A row whose action no code writes
// any more is historical: it stays, because entries written before can
// still be forwarded.
//
// The tests find the actions by following every call that ends in a
// write to audit_log or server_events (auditlog.Log.WriteEntry,
// audit.Logger.Log, ServerEvent values for the store's AddServerEvents,
// SQL inserts), through wrappers, method expressions, function values in
// variables, fields, slices and maps, interfaces, constants, local
// variables, function results and struct fields like
// DevicePasswordEvent.Action. Every SQL text that inserts into an audit
// table must be run where the scan sees its action, or sit in a root
// writer. A write whose action the scan can't work out (an action built
// from a field at run time) names its actions in a comment on the line
// above:
//
//	// audit actions: api_token_expired api_token_revoked api_token_deleted
//
// The comment is refused on a write the scan follows by itself, and where
// it names no write, so it can't stand in for the scan. Its list is
// checked by hand: an unknown name fails, a wrong list of known names
// doesn't.
//
// The scan type-checks the default build of the module (Linux). The
// server is also released for Windows; files of other builds are only
// read for calls that carry an audit writer's name, which fail the test.
// None of them writes an audit entry today.
//
// For each action of the audit log the scan also records whether its
// entries name an acting account and the account they are about: a row is
// About when every write names a target account and Anonymous when none
// names an acting one, and its sample has that shape.
//
// # Rule ids
//
// The offsets are cut into blocks (Blocks): 0 to 49 for the root rule and
// the category rules, 50 to 199 for event types, 200 to 899 for audit
// actions, 900 to 999 for correlation rules (Correlations). An offset is
// given once and never again: people write their own rules on top of
// ours, so an id must mean the same in every release. testdata/rule-ids.tsv
// records every
// offset ever given; a line is never changed or removed, and an event type
// or action that comes back gets its old offset. CompareLedgers holds a
// changed ledger to the one on main.
//
// New rows only take offsets that were never given (NextFree);
// TestBlocksHaveRoom fails when a block is full. Then new rows go into
// never-used offsets of the other blocks, and when all 1000 ids are used
// a second range, configurable like the base, is added. No offset ever
// moves.
//
// # Adding a row
//
// For a new event type in integrations or a new audit action, the tests
// fail and name what is missing. Then:
//
//  1. Add a line at the end of eventRows (events.go) or auditRows
//     (audit.go) with the offset the failing test names: row(<offset>,
//     "new_action", Admin, 3, tNone, "What happened"). An audit action
//     goes in as the code writes it, with a dot where it has one; add
//     .serverEvents() or .bothFeeds() when it isn't only in the audit log.
//  2. Pick the level and the set of compliance tags (compliance.go) by
//     what the action does, as the rows around it do.
//  3. Run go test ./console/wazuh/catalogue/ -run TestRuleIDsAreGivenOnce
//     -update, which appends the new offsets to testdata/rule-ids.tsv once
//     nothing else is wrong.
//  4. Run the package's tests.
//
// A new event type gets a case in Sample with the blocks its producer
// sends. A new field goes at the end of its block in the field table
// (fields.go) with its type for ever; CompareFields holds a changed table
// to the one on main.
//
// When an event type or audit action is gone, TestNoRowForWhatIsGone
// fails: delete its row. Its offset stays in the ledger.
//
// # The device audit file
//
// The NeoDesk app on a device (Desktop, the Companion, Headless) writes
// its own events to a local file a Wazuh agent reads, with
// neodesk.event.origin device and a client. prefix on the event type.
// The app describes them in hbb_common's src/audit/device-events.json;
// device-events.sh copies it here (go generate ./console/wazuh/catalogue
// takes hbb_common's main, device-events.ref names the commit), and the
// catalogue has a row per event (deviceRows, Row.Device) and the fields
// they write. TestDeviceRowsFollowTheApp and TestDeviceFieldsAreInTheTable
// fail until both follow the copy. A device row's sample is the app's own
// line. Nothing on the server sends these events: the rows are for the
// content pack.
//
// # Correlation rules
//
// CorrelationRow describes a rule over several events, or over one event
// and a list (correlation.go): what it hangs on (On, written as if_sid on
// the rules of those rows and, with Ref.Children, the rows under them),
// what it counts (Frequency, Counts, CountGroup, Timeframe, Same,
// Different), the rule it follows (After), the lists it looks up and the
// manager's clock. Each states its thresholds with their reason
// (Constants), what it catches and misses, and its Sequences: events in
// order with the rule each must raise, one sequence that ends in the rule
// and near misses that must not. A rule whose rows aren't in the
// catalogue yet is Pending: it keeps its offset in the ledger and the
// pack writes it when the rows come.
//
// What Wazuh 4.x does with them, measured on 4.14.11 (the content job
// proves 4.10 too): a frequency rule fires on the Frequency-th event,
// the current one included when it is counted itself, and the events it
// counted don't count again; a rule doesn't see events another counting
// rule counted at or above its own level; if_matched_sid takes one rule
// id, so a rule that counts several rules counts by a group, which build
// adds to the counted rows (CountGroup); an if_sid longer than Wazuh's
// string limit is cut (error 1104), so a rule on many rules hangs on a
// group (OnGroup); the children of a rule are tried highest level first
// and, of the same level, in load order, so a correlation rule hangs on
// the rows that end up as the alert (TestCorrelationRulesAreReachable);
// same_field and different_field compare a field of the current event
// with each counted one; a list must be declared in ossec.conf, and a
// lookup for absence alerts on every event while the list is empty, so
// such a rule also needs ListMaintained in the list. Held rows (Held)
// stay out of the pack until what they need exists.
//
// # Walking the catalogue
//
// Root, Categories, Rows, Blocks, Fields, Vectors and Given return copies
// in a fixed order (rule id order, table order), for generators that
// write files from them.
package catalogue
