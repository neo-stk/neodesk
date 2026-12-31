package db

import (
	"errors"
	"strings"
	"time"
)

// Device response actions (docs/device-response.md): what a person asked
// of a device (end its sessions, lock it, message its user, block new
// sessions, isolate it from the network) and the device's lasting
// response state.
//
//	device_response_actions  one row per action, with how it travels (a
//	                         telemetry command for the one-shot actions, a
//	                         revision of the state for the lasting ones),
//	                         the key it is bound to, its outcome and who
//	                         asked
//	device_response_state    per device: the revision, the block and the
//	                         isolation in force on the server's side, and
//	                         the device's last report
//
// Times are RFC 3339 UTC strings.

// Kinds of action.
const (
	ResponseEndSessions   = "end_sessions"
	ResponseLockScreen    = "lock_screen"
	ResponseMessage       = "message"
	ResponseBlockSessions = "block_sessions"
	ResponseAllowSessions = "allow_sessions"
	ResponseIsolate       = "isolate"
	ResponseRelease       = "release"
)

// Outcomes of an action. Pending and running are open; every other one is
// final.
const (
	ResponsePending    = "pending"
	ResponseRunning    = "running"
	ResponseDone       = "done"
	ResponseRefused    = "refused"
	ResponseFailed     = "failed"
	ResponseExpired    = "expired"
	ResponseWithdrawn  = "withdrawn"
	ResponseSuperseded = "superseded"
)

// ResponseOpen reports whether an action in status still waits for its
// device.
func ResponseOpen(status string) bool {
	return status == ResponsePending || status == ResponseRunning
}

// ResponseLockUnconfirmed is the code of a failed lock whose device can't
// tell whether the screen is locked (docs/device-response.md 4.3).
const ResponseLockUnconfirmed = "lock_unconfirmed"

// ErrResponseStateChanged is a state change that lost against another
// one: the caller reads the state again.
var ErrResponseStateChanged = errors.New("response: the device's state changed meanwhile")

// ResponseAction is one action on one device.
type ResponseAction struct {
	ID       int64
	ActionID string
	DeviceID string
	OrgID    string
	Kind     string
	// Args are the command's own members as JSON (message title and
	// text); "{}" for none
	Args string
	// Revision is the state's revision a lasting action made; 0 for a
	// one-shot action
	Revision int64
	// KeyFP is the fingerprint of the device key the action is bound to
	KeyFP string
	// CommandID is the telemetry command of a one-shot action (0 for an
	// old client's end sessions, which goes as disconnect)
	CommandID int64
	// LegacyConns are the connection ids an old client's disconnect
	// named, as a JSON list; "" while not sent
	LegacyConns string
	Status      string
	Code        string
	Message     string
	// Result is the device's result data as JSON
	Result string
	// Override is set when a person isolated a protected host on purpose
	Override  bool
	CreatedBy string
	CreatedAt string
	ExpiresAt string
	SentAt    string
	// ShownAt is when a message window was shown (status running)
	ShownAt    string
	FinishedAt string
}

// ResultNotKnown reports whether a's result is not known: the device was
// told to lock and can't say whether it did. Whoever puts the status into
// words says "not known" then, never "failed", and nothing locks again
// because of it.
func (a *ResponseAction) ResultNotKnown() bool {
	return a.Kind == ResponseLockScreen && a.Status == ResponseFailed && a.Code == ResponseLockUnconfirmed
}

// ResponseState is a device's lasting response state as the server keeps
// it.
type ResponseState struct {
	DeviceID string
	OrgID    string
	Revision int64
	KeyFP    string

	Blocked       bool
	BlockedSince  string
	BlockedBy     string
	BlockActionID string

	Isolated        bool
	IsolatedSince   string
	IsolatedUntil   string
	IsolatedBy      string
	IsolateActionID string

	// AllowList and AllowVersion are the last allow list built for the
	// isolation, as JSON, and its version
	AllowList    string
	AllowVersion string

	// Report is the device's last response_report as JSON, ReportAt the
	// time of the heartbeat it came in
	Report    string
	ReportAt  string
	UpdatedAt string
}

// ClearIsolation takes the isolation and its allow list off the state.
func (st *ResponseState) ClearIsolation() {
	st.Isolated, st.IsolatedSince, st.IsolatedUntil, st.IsolatedBy, st.IsolateActionID = false, "", "", "", ""
	st.AllowList, st.AllowVersion = "", ""
}

// ResponseStore is the response tables.
type ResponseStore interface {
	// CreateResponseAction stores a new action and sets its ID.
	CreateResponseAction(a *ResponseAction) error
	GetResponseAction(actionID string) (*ResponseAction, error)
	GetResponseActionByCommand(deviceID string, commandID int64) (*ResponseAction, error)
	// ListResponseActions are the device's actions, newest first, at most
	// limit.
	ListResponseActions(deviceID string, limit int) ([]*ResponseAction, error)
	// ListOpenResponseActions are the device's actions that wait for it.
	ListOpenResponseActions(deviceID string) ([]*ResponseAction, error)
	// ListExpiredResponseActions are open one-shot actions of any device
	// whose time passed at now: to be delivered while pending, to be
	// answered while running.
	ListExpiredResponseActions(now time.Time) ([]*ResponseAction, error)
	// ListAllOpenResponseActions are the open actions of every device, at
	// most limit, oldest first.
	ListAllOpenResponseActions(limit int) ([]*ResponseAction, error)
	// DeleteFinishedResponseActions deletes the actions that ended before
	// before, and answers how many.
	DeleteFinishedResponseActions(before time.Time) (int64, error)
	// SetResponseCommand notes the telemetry command of an action.
	SetResponseCommand(actionID string, commandID int64) error
	// MarkResponseSent notes that an old client's disconnect went out
	// with conns (a JSON list).
	MarkResponseSent(actionID, conns, at string) error
	// MarkResponseRunning notes a message window shown at shownAt that
	// waits for its answer until until.
	MarkResponseRunning(actionID, shownAt, until string) (bool, error)
	// FinishResponseAction ends an open action; false when it was no
	// longer open.
	FinishResponseAction(actionID, status, code, message, result, at string) (bool, error)

	GetResponseState(deviceID string) (*ResponseState, error)
	// SaveResponseState writes st when the stored revision is still
	// prev (0 with no row yet); ErrResponseStateChanged otherwise.
	SaveResponseState(st *ResponseState, prev int64) error
	// SaveResponseReport stores the device's report.
	SaveResponseReport(deviceID, report, at string) error
	// SaveResponseAllowList keeps the last allow list built for the
	// device's isolation.
	SaveResponseAllowList(deviceID, list, version string) error
	// ListResponseStates are the states with a block or an isolation in
	// force, of the given devices (nil: all).
	ListResponseStates(deviceIDs []string) (map[string]*ResponseState, error)

	// AddResponseAuto logs what a rule or workflow did on its own.
	AddResponseAuto(e *ResponseAutoEntry) error
	// CountResponseAuto counts the log's entries of kind and outcome
	// since a time, of one source ("" for every source).
	CountResponseAuto(kind, outcome, source string, since time.Time) (int, error)
	// ListResponseAuto are the log's entries, newest first, of one source
	// and outcome ("" for any), at most limit.
	ListResponseAuto(source, outcome string, limit int) ([]*ResponseAutoEntry, error)
	// DeleteResponseAutoBefore deletes the entries made before before.
	DeleteResponseAutoBefore(before time.Time) (int64, error)
	// UpdateResponseAuto writes an entry's outcome, reason, action id and
	// end.
	UpdateResponseAuto(e *ResponseAutoEntry) error
	// CountResponseAutoGroup counts the entries of any of kinds whose
	// outcome is one of outcomes, made since a time, of one source ("" for
	// every source), up to and with the entry upTo (0 for all). An entry
	// claimed first and counted after counts every one claimed before it,
	// in every process: a cap holds across server processes.
	CountResponseAutoGroup(kinds, outcomes []string, source string, since time.Time, upTo int64) (int, error)
	// CountResponseAutoOrg is CountResponseAutoGroup for the entries of one
	// organization, "" for those of none.
	CountResponseAutoOrg(kinds, outcomes []string, source, orgID string, since time.Time, upTo int64) (int, error)
	// GetResponseAutoByAction is the issued entry that made a response
	// action; nil when no rule or workflow made it.
	GetResponseAutoByAction(actionID string) (*ResponseAutoEntry, error)
	// ListResponseAutoEnded are the issued entries of kind whose end is at
	// or before now: what is still in force and should end.
	ListResponseAutoEnded(kind string, now time.Time, limit int) ([]*ResponseAutoEntry, error)
	// RecentAddressUse counts the devices whose last connection came from
	// ip and the desktop clients signed in from it, each seen since then.
	RecentAddressUse(ip string, since time.Time) (devices, clients int, err error)
	// PruneAddressHistory deletes the earlier addresses of devices seen
	// last before then.
	PruneAddressHistory(before time.Time) error
}

// Response returns the response tables of the SQLite database.
func (s *SQLiteDB) Response() ResponseStore { return &responseStore{b: sqliteFleet{s}} }

// Response returns the response tables of the PostgreSQL database.
func (pg *PostgresDB) Response() ResponseStore { return &responseStore{b: pgFleet{pg}} }

// responseSchema is the two tables, with serial the id column of the
// engine.
func responseSchema(serial, bigint string) []string {
	return []string{
		`CREATE TABLE IF NOT EXISTS device_response_actions (
			id ` + serial + `,
			action_id TEXT NOT NULL UNIQUE,
			device_id TEXT NOT NULL,
			org_id TEXT NOT NULL DEFAULT '',
			kind TEXT NOT NULL,
			args TEXT NOT NULL DEFAULT '{}',
			revision ` + bigint + ` NOT NULL DEFAULT 0,
			key_fp TEXT NOT NULL DEFAULT '',
			command_id ` + bigint + ` NOT NULL DEFAULT 0,
			legacy_conns TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'pending',
			code TEXT NOT NULL DEFAULT '',
			message TEXT NOT NULL DEFAULT '',
			result TEXT NOT NULL DEFAULT '{}',
			override ` + bigint + ` NOT NULL DEFAULT 0,
			created_by TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT '',
			expires_at TEXT NOT NULL DEFAULT '',
			sent_at TEXT NOT NULL DEFAULT '',
			shown_at TEXT NOT NULL DEFAULT '',
			finished_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_device_response_actions_device ON device_response_actions(device_id, id)`,
		`CREATE INDEX IF NOT EXISTS idx_device_response_actions_status ON device_response_actions(status, expires_at)`,
		// Every heartbeat asks for the device's open actions
		`CREATE INDEX IF NOT EXISTS idx_device_response_actions_open ON device_response_actions(device_id, status)`,
		`CREATE TABLE IF NOT EXISTS device_response_state (
			device_id TEXT PRIMARY KEY,
			org_id TEXT NOT NULL DEFAULT '',
			revision ` + bigint + ` NOT NULL DEFAULT 0,
			key_fp TEXT NOT NULL DEFAULT '',
			blocked ` + bigint + ` NOT NULL DEFAULT 0,
			blocked_since TEXT NOT NULL DEFAULT '',
			blocked_by TEXT NOT NULL DEFAULT '',
			block_action_id TEXT NOT NULL DEFAULT '',
			isolated ` + bigint + ` NOT NULL DEFAULT 0,
			isolated_since TEXT NOT NULL DEFAULT '',
			isolated_until TEXT NOT NULL DEFAULT '',
			isolated_by TEXT NOT NULL DEFAULT '',
			isolate_action_id TEXT NOT NULL DEFAULT '',
			report TEXT NOT NULL DEFAULT '',
			report_at TEXT NOT NULL DEFAULT '',
			allow_list TEXT NOT NULL DEFAULT '',
			allow_version TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		// What a rule or workflow did on its own, or would have done in a
		// dry run, or was kept from doing (response_auto.go)
		`CREATE TABLE IF NOT EXISTS device_response_auto (
			id ` + serial + `,
			created_at TEXT NOT NULL DEFAULT '',
			device_id TEXT NOT NULL DEFAULT '',
			org_id TEXT NOT NULL DEFAULT '',
			kind TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL DEFAULT '',
			source_name TEXT NOT NULL DEFAULT '',
			account TEXT NOT NULL DEFAULT '',
			alert TEXT NOT NULL DEFAULT '',
			outcome TEXT NOT NULL DEFAULT '',
			reason TEXT NOT NULL DEFAULT '',
			action_id TEXT NOT NULL DEFAULT '',
			until TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_device_response_auto_count ON device_response_auto(kind, outcome, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_device_response_auto_source ON device_response_auto(source, id)`,
		`CREATE INDEX IF NOT EXISTS idx_device_response_auto_device ON device_response_auto(device_id)`,
		// What has to end: the issued states with an end, by kind
		`CREATE INDEX IF NOT EXISTS idx_device_response_auto_ends ON device_response_auto(kind, outcome, until)`,
		`CREATE INDEX IF NOT EXISTS idx_device_response_auto_action ON device_response_auto(action_id)`,
		// The addresses a device connected from before its current one, for
		// a day: a ban never takes one of them (RecentAddressUse). A row is
		// written when the address changes, not per heartbeat, and pruned
		// after a day
		`CREATE TABLE IF NOT EXISTS device_response_addresses (
			device_id TEXT NOT NULL,
			ip TEXT NOT NULL,
			last_seen TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (device_id, ip)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_device_response_addresses_ip ON device_response_addresses(ip)`,
	}
}

type responseStore struct{ b fleetBackend }

const responseActionColumns = `id, action_id, device_id, org_id, kind, args, revision, key_fp, command_id, legacy_conns,
	status, code, message, result, override, created_by, created_at, expires_at, sent_at, shown_at, finished_at`

func scanResponseAction(scan func(dest ...any) error) (*ResponseAction, error) {
	var a ResponseAction
	var override int64
	if err := scan(&a.ID, &a.ActionID, &a.DeviceID, &a.OrgID, &a.Kind, &a.Args, &a.Revision, &a.KeyFP, &a.CommandID,
		&a.LegacyConns, &a.Status, &a.Code, &a.Message, &a.Result, &override, &a.CreatedBy, &a.CreatedAt,
		&a.ExpiresAt, &a.SentAt, &a.ShownAt, &a.FinishedAt); err != nil {
		return nil, err
	}
	a.Override = override != 0
	return &a, nil
}

func (r *responseStore) actions(query string, args ...any) ([]*ResponseAction, error) {
	var out []*ResponseAction
	err := r.b.each(`SELECT `+responseActionColumns+` FROM device_response_actions `+query, args, func(scan func(dest ...any) error) error {
		a, err := scanResponseAction(scan)
		if err != nil {
			return err
		}
		out = append(out, a)
		return nil
	})
	return out, err
}

func (r *responseStore) one(query string, args ...any) (*ResponseAction, error) {
	list, err := r.actions(query+` LIMIT 1`, args...)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return list[0], nil
}

func (r *responseStore) CreateResponseAction(a *ResponseAction) error {
	if a == nil || a.ActionID == "" || a.DeviceID == "" || a.Kind == "" {
		return errors.New("db: CreateResponseAction: missing action, device or kind")
	}
	if a.Args == "" {
		a.Args = "{}"
	}
	if a.Result == "" {
		a.Result = "{}"
	}
	if a.Status == "" {
		a.Status = ResponsePending
	}
	id, err := r.b.insert(`INSERT INTO device_response_actions (action_id, device_id, org_id, kind, args, revision, key_fp,
		command_id, legacy_conns, status, code, message, result, override, created_by, created_at, expires_at, sent_at,
		shown_at, finished_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		a.ActionID, a.DeviceID, a.OrgID, a.Kind, a.Args, a.Revision, a.KeyFP, a.CommandID, a.LegacyConns, a.Status,
		a.Code, a.Message, a.Result, boolInt(a.Override), a.CreatedBy, a.CreatedAt, a.ExpiresAt, a.SentAt, a.ShownAt,
		a.FinishedAt)
	if err != nil {
		return err
	}
	a.ID = id
	return nil
}

func (r *responseStore) GetResponseAction(actionID string) (*ResponseAction, error) {
	return r.one(`WHERE action_id = ?`, actionID)
}

func (r *responseStore) GetResponseActionByCommand(deviceID string, commandID int64) (*ResponseAction, error) {
	if commandID <= 0 {
		return nil, nil
	}
	return r.one(`WHERE device_id = ? AND command_id = ?`, deviceID, commandID)
}

func (r *responseStore) ListResponseActions(deviceID string, limit int) ([]*ResponseAction, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	return r.actions(`WHERE device_id = ? ORDER BY id DESC LIMIT ?`, deviceID, limit)
}

func (r *responseStore) ListOpenResponseActions(deviceID string) ([]*ResponseAction, error) {
	return r.actions(`WHERE device_id = ? AND status IN ('pending', 'running') ORDER BY id`, deviceID)
}

func (r *responseStore) ListExpiredResponseActions(now time.Time) ([]*ResponseAction, error) {
	return r.actions(`WHERE status IN ('pending', 'running') AND revision = 0 AND expires_at <> '' AND expires_at < ? ORDER BY id LIMIT 500`,
		now.UTC().Format(time.RFC3339Nano))
}

func (r *responseStore) ListAllOpenResponseActions(limit int) ([]*ResponseAction, error) {
	if limit <= 0 || limit > 5000 {
		limit = 1000
	}
	return r.actions(`WHERE status IN ('pending', 'running') ORDER BY id LIMIT ?`, limit)
}

func (r *responseStore) DeleteFinishedResponseActions(before time.Time) (int64, error) {
	return r.b.exec(`DELETE FROM device_response_actions WHERE status NOT IN ('pending', 'running')
		AND finished_at <> '' AND finished_at < ?`, before.UTC().Format(time.RFC3339Nano))
}

func (r *responseStore) SetResponseCommand(actionID string, commandID int64) error {
	_, err := r.b.exec(`UPDATE device_response_actions SET command_id = ? WHERE action_id = ?`, commandID, actionID)
	return err
}

func (r *responseStore) MarkResponseSent(actionID, conns, at string) error {
	_, err := r.b.exec(`UPDATE device_response_actions SET legacy_conns = ?, sent_at = ? WHERE action_id = ? AND status = 'pending'`,
		conns, at, actionID)
	return err
}

func (r *responseStore) MarkResponseRunning(actionID, shownAt, until string) (bool, error) {
	n, err := r.b.exec(`UPDATE device_response_actions SET status = 'running', shown_at = ?, expires_at = ? WHERE action_id = ? AND status IN ('pending', 'running')`,
		shownAt, until, actionID)
	return n > 0, err
}

func (r *responseStore) FinishResponseAction(actionID, status, code, message, result, at string) (bool, error) {
	if ResponseOpen(status) {
		return false, errors.New("db: FinishResponseAction: status is not final")
	}
	if result == "" {
		result = "{}"
	}
	n, err := r.b.exec(`UPDATE device_response_actions SET status = ?, code = ?, message = ?, result = ?, finished_at = ?
		WHERE action_id = ? AND status IN ('pending', 'running')`, status, code, message, result, at, actionID)
	return n > 0, err
}

const responseStateColumns = `device_id, org_id, revision, key_fp, blocked, blocked_since, blocked_by, block_action_id,
	isolated, isolated_since, isolated_until, isolated_by, isolate_action_id, report, report_at, allow_list, allow_version, updated_at`

func scanResponseState(scan func(dest ...any) error) (*ResponseState, error) {
	var st ResponseState
	var blocked, isolated int64
	if err := scan(&st.DeviceID, &st.OrgID, &st.Revision, &st.KeyFP, &blocked, &st.BlockedSince, &st.BlockedBy,
		&st.BlockActionID, &isolated, &st.IsolatedSince, &st.IsolatedUntil, &st.IsolatedBy, &st.IsolateActionID,
		&st.Report, &st.ReportAt, &st.AllowList, &st.AllowVersion, &st.UpdatedAt); err != nil {
		return nil, err
	}
	st.Blocked, st.Isolated = blocked != 0, isolated != 0
	return &st, nil
}

func (r *responseStore) states(query string, args ...any) ([]*ResponseState, error) {
	var out []*ResponseState
	err := r.b.each(`SELECT `+responseStateColumns+` FROM device_response_state `+query, args, func(scan func(dest ...any) error) error {
		st, err := scanResponseState(scan)
		if err != nil {
			return err
		}
		out = append(out, st)
		return nil
	})
	return out, err
}

func (r *responseStore) GetResponseState(deviceID string) (*ResponseState, error) {
	list, err := r.states(`WHERE device_id = ?`, deviceID)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return list[0], nil
}

func (r *responseStore) SaveResponseState(st *ResponseState, prev int64) error {
	if st == nil || st.DeviceID == "" {
		return errors.New("db: SaveResponseState: no device")
	}
	args := []any{st.OrgID, st.Revision, st.KeyFP, boolInt(st.Blocked), st.BlockedSince, st.BlockedBy, st.BlockActionID,
		boolInt(st.Isolated), st.IsolatedSince, st.IsolatedUntil, st.IsolatedBy, st.IsolateActionID, st.AllowList,
		st.AllowVersion, st.UpdatedAt}
	if prev == 0 {
		n, err := r.b.exec(`INSERT INTO device_response_state (org_id, revision, key_fp, blocked, blocked_since, blocked_by,
			block_action_id, isolated, isolated_since, isolated_until, isolated_by, isolate_action_id, allow_list,
			allow_version, updated_at, device_id)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (device_id) DO NOTHING`, append(args, st.DeviceID)...)
		if err != nil {
			return err
		}
		if n == 1 {
			return nil
		}
	}
	n, err := r.b.exec(`UPDATE device_response_state SET org_id = ?, revision = ?, key_fp = ?, blocked = ?, blocked_since = ?,
		blocked_by = ?, block_action_id = ?, isolated = ?, isolated_since = ?, isolated_until = ?, isolated_by = ?,
		isolate_action_id = ?, allow_list = ?, allow_version = ?, updated_at = ? WHERE device_id = ? AND revision = ?`, append(args, st.DeviceID, prev)...)
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrResponseStateChanged
	}
	return nil
}

func (r *responseStore) SaveResponseReport(deviceID, report, at string) error {
	n, err := r.b.exec(`UPDATE device_response_state SET report = ?, report_at = ? WHERE device_id = ?`, report, at, deviceID)
	if err != nil || n == 1 {
		return err
	}
	_, err = r.b.exec(`INSERT INTO device_response_state (device_id, report, report_at, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (device_id) DO UPDATE SET report = excluded.report, report_at = excluded.report_at`, deviceID, report, at, at)
	return err
}

func (r *responseStore) SaveResponseAllowList(deviceID, list, version string) error {
	_, err := r.b.exec(`UPDATE device_response_state SET allow_list = ?, allow_version = ? WHERE device_id = ?`, list, version, deviceID)
	return err
}

func (r *responseStore) ListResponseStates(deviceIDs []string) (map[string]*ResponseState, error) {
	out := map[string]*ResponseState{}
	query, args := `WHERE (blocked = 1 OR isolated = 1)`, []any{}
	if deviceIDs != nil {
		if len(deviceIDs) == 0 {
			return out, nil
		}
		query += ` AND device_id IN (` + strings.TrimSuffix(strings.Repeat("?, ", len(deviceIDs)), ", ") + `)`
		for _, id := range deviceIDs {
			args = append(args, id)
		}
	}
	list, err := r.states(query, args...)
	for _, st := range list {
		out[st.DeviceID] = st
	}
	return out, err
}
