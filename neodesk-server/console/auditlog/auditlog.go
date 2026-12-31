package auditlog

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// Log writes the audit_log table.
type Log struct {
	db *store.DB
	// notify is told after each entry is written (SetNotify)
	notify atomic.Pointer[func()]
}

// SetNotify names what is told after each entry is written: the audit
// feed of the integrations, which then looks at once.
func (l *Log) SetNotify(f func()) {
	if l != nil {
		l.notify.Store(&f)
	}
}

// New returns the audit log of a console database.
func New(db *store.DB) *Log {
	return &Log{db: db}
}

// Entry is one audit entry with every nullable column under the caller's
// control: a nil field is stored as NULL.
type Entry struct {
	// UserID is the account that acted. A pointer to 0 stores 0, which
	// PostgreSQL refuses because no user has that id.
	UserID *int64
	// Action names what happened ("login", "device_deleted"). It is stored
	// as given.
	Action string
	// Details is free text. It is stored after RedactDetails.
	Details *string
	// IP is the client address as the route resolved it. It is stored as
	// given.
	IP *string
	// TargetUserID is the account the entry is about, when it is about
	// one: whose password was reset, who was disabled. nil stores NULL.
	TargetUserID *int64
}

// Write stores an entry for the common call: userID 0 stands for no account
// and is stored as NULL, details (after RedactDetails) and ip are stored as
// given, also when they are empty.
func (l *Log) Write(ctx context.Context, userID int64, action, details, ip string) error {
	e := Entry{Action: action, Details: &details, IP: &ip}
	if userID != 0 {
		e.UserID = &userID
	}
	return l.WriteEntry(ctx, e)
}

// WriteEntry stores an entry. The database sets id and created_at.
//
// The error says which action could not be written and never holds the
// details. Whether a failed entry fails the request is the caller's choice.
func (l *Log) WriteEntry(ctx context.Context, e Entry) error {
	if l == nil || l.db == nil {
		return fmt.Errorf("write audit entry %q: %w", e.Action, errNoDatabase)
	}
	var userID, details, ip, target any
	if e.UserID != nil {
		userID = *e.UserID
	}
	if e.TargetUserID != nil {
		target = *e.TargetUserID
	}
	if e.Details != nil {
		details = RedactDetails(*e.Details)
	}
	if e.IP != nil {
		ip = string([]rune(*e.IP))
	}
	query := `INSERT INTO audit_log (user_id, action, details, ip_address) VALUES (?, ?, ?, ?)`
	args := []any{userID, string([]rune(e.Action)), details, ip}
	if target != nil {
		query = `INSERT INTO audit_log (user_id, action, details, ip_address, target_user_id) VALUES (?, ?, ?, ?, ?)`
		args = append(args, target)
	}
	var err error
	if isChained(ctx, l.db) {
		err = writeChained(ctx, l.db, query, args, refsOf(ctx, l.db))
	} else {
		_, err = l.db.Exec(ctx, query, args...)
	}
	if err != nil {
		return fmt.Errorf("write audit entry %q: %w", e.Action, err)
	}
	if f := l.notify.Load(); f != nil && *f != nil {
		(*f)()
	}
	return nil
}

// WriteAbout stores an entry like Write that is about the account
// target: the account that acted is userID (0 for none), the account the
// action changed or looked at is target.
func (l *Log) WriteAbout(ctx context.Context, userID, target int64, action, details, ip string) error {
	e := Entry{Action: action, Details: &details, IP: &ip, TargetUserID: &target}
	if userID != 0 {
		e.UserID = &userID
	}
	return l.WriteEntry(ctx, e)
}

// ForDevice is the log for entries about a device: Write and WriteAbout
// store them with the device and its organization (refs.go).
func (l *Log) ForDevice(deviceID string) DeviceLog {
	return DeviceLog{l: l, deviceID: deviceID}
}

// DeviceLog writes entries about one device (ForDevice).
type DeviceLog struct {
	l        *Log
	deviceID string
}

// Write stores an entry like Log.Write, about the device.
func (d DeviceLog) Write(ctx context.Context, userID int64, action, details, ip string) error {
	return d.l.Write(WithRefs(ctx, d.deviceID, ""), userID, action, details, ip)
}

// WriteAbout stores an entry like Log.WriteAbout, about the device.
func (d DeviceLog) WriteAbout(ctx context.Context, userID, target int64, action, details, ip string) error {
	return d.l.WriteAbout(WithRefs(ctx, d.deviceID, ""), userID, target, action, details, ip)
}

var errNoDatabase = errors.New("the audit log has no database")
