// Package encode turns an event of NeoDesk's queue into the one JSON line
// Wazuh gets, and writes such lines to the file a Wazuh agent reads.
//
// # The line
//
// Encode takes an integrations.Event and an Input: what the target knows
// beyond the event (the server's name, address, version and instance, the
// organization's name, what the inventory knows of the device, and the
// custom device fields when the target sends them). It returns one line
// in the form of package catalogue's field table, without the newline, or
// an error.
//
// Every line passes catalogue.Check before Encode returns it. A line that
// fails is the encoder's own bug: Encode returns a *FinalError with the
// field's path (errors.Is ErrOwnBug) instead and counts it
// (CheckFailures).
//
// # Errors
//
// OutcomeOf sorts every error of Encode and of FileWriter.Write into one
// of three:
//
//   - Skip: a *LoopError, an event made of data from Wazuh. Counted as
//     handled, never sent, never retried.
//   - Final: a *FinalError (an unknown type or source, no id or time, an
//     audit entry without its action, a number that isn't a valid value
//     of its field, a value that is never cut but too long, the encoder's
//     own check failing) or a *LineError of the writer. Trying again gives
//     the same answer, so the target counts it and goes on: one bad event
//     can't hold up an ordered target.
//   - Retry: everything else, the writer's errors of the disk and the file
//     and ErrFull. The event stays in the queue.
//
// # Fields
//
// The blocks of each event type come from what its producer puts into
// Event.Data (mappers.go names the producer of each), read with
// Event.ExactData, so numbers are as the producer wrote them. The event
// block is the same for all:
//
//   - type and id are the event's; time is OccurredAt in UTC with
//     milliseconds.
//   - action is the audit action for audit.entry and signin.* events,
//     otherwise the type with an underscore for the dot.
//   - category is the action's own row's category for audit entries and
//     sign-ins, otherwise the type's. An action the catalogue doesn't know
//     (a newer server, an older content pack) still goes out with its
//     type's category and reaches its type's rule.
//   - severity is the event's own where it has one (alert.raised and
//     workflow.alert: the alert's; alert.summary: the highest of its
//     alerts'), otherwise catalogue.Severity of the row's level. An
//     acknowledgement keeps its row's level and carries the alert's
//     severity in alert.severity only.
//   - outcome is catalogue.Outcome, for a response action that ended by
//     the status in its details (unknown for not_known); origin is server.
//   - subject is the event's, or the row's description where the event
//     has none or only repeats the action (audit entries and sign-ins).
//
// Who acted: actor.kind is account only where the producer names an
// account. A fleet schedule's run ("schedule:<owner>") is kind schedule
// with the owner as name; a name of the server's own (the Web Remote
// viewer's web_remote) is kind system; a join request's address is the
// requester's, kind device, never device.ip, which is the last address of
// a device the server has. device.name comes from the inventory: Input,
// or the name Emit read from it, never what a device says of itself (a
// help request's host name, quick support's own name).
//
// Values: everything is a string except the field table's numbers. A
// boolean becomes yes or no. A value is trimmed of white space; one left
// empty is left out, and so is a block left empty. A number field takes a
// whole number between -2^53 and 2^53 (Wazuh reads numbers as doubles),
// also given as text ("754"). A value that is no number at all is
// unknown and left out, never written as 0; a number that isn't whole,
// is too big or is out of the field's range (an audit sequence below 1, a
// negative duration) is refused as final: written as it is it would say
// something else. Ids the data holds as numbers go out as their digits.
// Bytes that are not UTF-8 become U+FFFD and control characters a space,
// except line feed and tab, which the JSON escapes: Wazuh drops a line
// with a raw NUL and cuts a value at an escaped one.
//
// Keys go out in the field table's order and custom device fields by
// key, so the same event always gives the same bytes; the content pack's
// vectors and the loopback check compare lines.
//
// Custom device fields are off unless the target switches them on
// (Input.SendFields). The wiring takes them from
// integrations.Service.FieldsFor, which applies the organization rules
// and never returns a restricted field; the encoder keeps keys of the
// catalogue's form with values that are text, numbers or yes and no, at
// most MaxCustomFields (50) of them, the first by key. Wazuh's JSON
// decoder keeps 256 fields of an event, so more would push out the
// fields after them; an event that lost some is marked truncated. The
// indexer also limits the fields it maps over all events (10000); the
// wiring bounds the custom fields across targets.
//
// What each type leaves out on purpose (fields can be added later, never
// retyped):
//
//	alert.raised           metric, value, op, threshold, triggered_at; a date field
//	                       alert's field, label, date and days
//	alert.acknowledged     nothing beyond the alert
//	alert.summary          count and the list of alerts (their messages are the message)
//	maintenance.*          window id, name, note, scope, schedule, start, end, grace
//	                       minutes, fleet task, held alerts
//	device.deleted         whether the deletion was hard
//	device.join_requested  nothing
//	help_request.*         the request's id and the app's host name
//	ticket.*               description, category, assignee, creator, source, reporter,
//	                       comment id, author and action, internal comments' text,
//	                       reopened
//	session.*              the operator's user name beyond actor.name
//	quick_support.feedback the person's name and mail, times, every answer but the
//	                       first rating
//	chat.waiting           conversation id, wait start, assignee
//	workflow.*             workflow id, step, devices, channels
//	audit.entry, signin.*  the entry's row id and the time as the table writes it
//	webhook.test           nothing
//
// # Size
//
// No string value is longer than MaxValue (8000) bytes, counted before
// JSON escaping: the indexer maps strings as keywords and Lucene refuses
// a term over 32766 bytes, which drops the whole document. A longer value
// is cut on a character boundary with an ellipsis and the event marked
// event.truncated yes. A value that is never cut (below) and is longer is
// refused.
//
// A line stays under catalogue.MaxLine bytes. When it would not, it is
// marked truncated and texts are cut on a character boundary, with an
// ellipsis, in this order until the line fits:
//
//  1. audit.details, event.message, alert.message: cut as far as needed,
//     to nothing if it has to be;
//  2. the custom device fields, by key, the same way;
//  3. ticket.title, event.subject, event.reason, alert.rule_name,
//     task.name, file.path, file.name, actor.user_agent,
//     actor.full_name, session.from_name, target_user.name, org.name,
//     the same way;
//  4. every other text, in the field table's order, down to 256 bytes
//     and never left out: ids, names, addresses, links.
//
// The event's id, type, category, action and time, the audit action and
// the two hashes, the numbers and the fields with a fixed list of values
// are never cut. An event that is too long with only those is refused.
//
// # Where an event came from
//
// Event.Source is "" for NeoDesk's own events and integrations.SourceWazuh
// for what NeoDesk made of data from Wazuh (part B of the plan, a Wazuh
// alert raised as a NeoDesk alert). Encode refuses such an event with a
// *LoopError (errors.Is ErrLoop), so nothing goes back to Wazuh. The
// refusal is final: the same event is refused every time.
//
// # A new event type
//
// TestEveryTypeHasAMapping fails for a type of integrations.Types that
// mappers lacks. Add a line to mappers (mappers.go) with a function that
// writes the type's blocks from its Data, add the producer's event to
// producerEvents (producers_test.go), and run the package's tests: the
// line must reach the type's row (TestEveryEventReachesItsRule) and have
// the fields of the catalogue's sample (TestLinesHaveTheSamplesFields). A
// field the table doesn't have goes into the catalogue first.
//
// # The file
//
// FileWriter appends lines to <data dir>/wazuh/neodesk.json, one per
// line, for the Wazuh agent on the server's host. Write returns how many
// lines are written and synced; the target retries the rest.
//
//   - Durable: a line counts once it and the file's name are synced. The
//     sink hands over up to 200 events a round, which costs one fsync; at
//     100 events a second emitted one by one it is 100 fsyncs a second,
//     well under a millisecond each on an SSD, and a disk that can't keep
//     up makes the batches larger. After a failed sync nothing more is
//     written until the sync succeeds.
//   - Never shrinks: Wazuh's logcollector reads a file that got shorter
//     again from its start, so a failed write is not cut back. Half a
//     line left by a failed write or a crash is ended with a line break
//     before the next line. It is no JSON, reaches no rule and is
//     harmless.
//   - At least once: a retry looks at the file's end first, and the lines
//     there that equal the batch's first ones (a write that reached the
//     file before its sync failed, or before the process stopped) are
//     counted, not written again. Wazuh can still get a line twice, for
//     example when the agent read a line whose sync then failed; every
//     line carries event.id, which tells a duplicate.
//   - Exactly one line each: a line that is empty, holds a line break or
//     is catalogue.MaxLine bytes or longer is refused (ErrNotOneLine)
//     after the lines before it.
//   - Files and folder: 0640 and 0750, with the group FileOptions.Group
//     when it is set (the group of the Wazuh agent's user). The folder
//     must be a folder of the server's user, not a link; one of the
//     server's user with other modes gets 0750, one of another user is
//     refused. The file is opened through a handle on the folder without
//     following a link, and only a regular file of the server's user is
//     taken. A file someone deleted or replaced is let go: the next Write
//     opens the path again.
//   - One writer per file: another writer in the process gets ErrInUse,
//     and so does another process, through an advisory lock (flock) held
//     while the file is open. A file system without such locks (some
//     network file systems) gets no lock and the writer goes on; the
//     lease wazuh-file of the wiring is then the only guard. Windows takes
//     no lock and has no folder sync.
//
// Rotation: at 50 MB the file is renamed to neodesk.json.1 (the older
// ones one number up, five kept) and a new one is opened. Wazuh 4.14.11's
// logcollector, measured: it reads the renamed file to its end through
// the handle it holds, then opens the path again and reads the new file
// from its start, so nothing is lost or read twice. A second rename
// before it opened the new file makes it skip that file entirely, so a
// file is never rotated within five minutes of the last rotation
// (FileOptions.MinAge), counted from when neodesk.json.1 was last written,
// so a restart doesn't reset it. The file grows past 50 MB meanwhile, up
// to 200 MB (FileOptions.HardMaxBytes); then Write returns ErrFull and the
// events wait in the queue until the file may be rotated. Disk use is 50
// MB times six in normal use and six files of 200 MB at most. Never copy
// and truncate the file, and never point the agent at neodesk.json* (it
// would read the rotated files again).
//
// Rate: logcollector queues 1024 lines per file; a file that grows by
// more between two reads loses lines ("message queue is full"), and the
// agent sends 500 events a second by default. The writer writes at most
// 200 lines a second with bursts of 500 (FileOptions.Rate and Burst).
// 100 lines a second arrived complete in the measurement, a burst of 3000
// didn't.
//
// The agent's ossec.conf (or the agent group's agent.conf):
//
//	<localfile>
//	  <log_format>json</log_format>
//	  <location>/var/lib/neodesk/wazuh/neodesk.json</location>
//	  <only-future-events>no</only-future-events>
//	</localfile>
//
// with the server's data folder (DATA_DIR) in place of
// /var/lib/neodesk, and the agent's user in the file's group. Without
// only-future-events the agent starts at the end of the file after its own
// restart and skips what was written while it was down. An agent that is
// down across a rotation still never reads the lines of the file it
// missed: it follows the one path. The file mode promises written and
// synced, not read by Wazuh; the hourly loopback check (plan A3) is what
// reports a broken chain.
package encode
