# Recordings of the old console for console/alerts

The files here are fixed records of what the Node console's alert rules
engine (`web-nodejs/services/alertRulesEngine.js`) did, made while it still
existed. They can't be recorded again. The Go tests replay every record
and need no Node. Don't edit them: when a fix changes a result on purpose,
the test lists that record as an intended difference with the row id.

| File | What it holds | Replayed by |
|---|---|---|
| `mem.json.gz` | 10,940 calls of `evaluateRules`, `evaluateTelemetry` and `periodicCheck` with the adapter's `getAlertRules`, `getRecentAlert` and `createAlert` replaced by functions that hand out rules with members of every type and write down their arguments; three runs of `evaluateInBackground` | `TestEngineAsNodeWithoutDatabase` |
| `db_sqlite.json.gz`, `db_postgres.json.gz` | the same three functions on the real adapter: 1,076 cases on SQLite and 856 on PostgreSQL, each with its rule rows (limits and cooldowns as each database keeps them), alerts raised some seconds ago, the rows written, the mails and the log | `TestEngineAsNodeOnRows` |

## What is recorded

The engine ran with the mail service and the device list replaced by fakes
that recorded their calls. Values of any JavaScript type are written as the
recorder's `dump` wrote them, which `dumpBind` in `oracle_test.go` repeats.
The random sources were seeded.

The cases on real rows depend on the clock where a cooldown is involved:
alerts were seeded "N seconds ago" at run time, with at least two seconds
between N and the cooldown.

Many recorded device lists hold a `last_online` the API server never sends
(`11/9/26`, a number, a list), which Node read with `Date.parse`. The sweep
passes such a device over, and the test leaves out what Node did for it.
