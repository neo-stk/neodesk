package clientaudit

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode"
)

// The typ of the reports that aren't alarms either: an administrator of the
// computer allowed its server to use full rights there, or took that back.
// ParseAlarm refuses them as it does TypeMissing.
const (
	TypeServerAllowed   = 13
	TypeServerWithdrawn = 14
)

// maxRightSessions is how many running sessions of a report are looked at.
const maxRightSessions = 50

// serverRightWays are the ways an administrator allows or withdraws the
// server: the Server page of the app, its command line, or an installer.
var serverRightWays = []string{"server_page", "command_line", "installer"}

// RunningSession is a session that ran when the report's event happened.
type RunningSession struct {
	// AuditRef is the reference signal gave the connection, ConnID the
	// device's own number of it, as in the reports of connections.
	AuditRef, ConnID string
	// Account and PeerID are who the app says was connected, "" when it
	// doesn't know.
	Account, PeerID string
}

// ServerRight is a device's report that its server was allowed to use full
// rights, or no longer is.
type ServerRight struct {
	HostID  string
	Allowed bool
	// At is the time on the computer, zero when the report names none.
	At time.Time
	// Way is one of serverRightWays, "" for one this server doesn't know.
	Way string
	// Admin is the administrator's account on the computer, "" when the app
	// doesn't know it.
	Admin    string
	Sessions []RunningSession
}

// IsServerRight reports whether body is a report about the server's rights.
func IsServerRight(body map[string]any) bool {
	t, ok := first(body["alarm_type"], body["typ"]).(float64)
	return ok && (t == TypeServerAllowed || t == TypeServerWithdrawn)
}

// ParseServerRight reads the report; the second result is why it is refused,
// "" when it is taken. An app drops a refused report for good, so what this
// server can't read in info is left out and only info that is no JSON object
// is refused.
func ParseServerRight(body map[string]any) (ServerRight, string) {
	t, _ := first(body["alarm_type"], body["typ"]).(float64)
	s := ServerRight{HostID: Cut(Text(first(body["host_id"], body["id"])), MaxIDLen), Allowed: t == TypeServerAllowed}
	var info map[string]any
	text, _ := body["info"].(string)
	if json.Unmarshal([]byte(text), &info) != nil || info == nil {
		return s, "Invalid info (JSON text of an object)"
	}
	if at, err := time.Parse(time.RFC3339, oneLine(info["at"], 64)); err == nil {
		s.At = at
	}
	if way := oneLine(info["way"], 32); slices.Contains(serverRightWays, way) {
		s.Way = way
	}
	s.Admin = oneLine(info["admin"], MaxHostnameLen)
	sessions, _ := info["sessions"].([]any)
	for _, v := range sessions {
		if len(s.Sessions) == maxRightSessions {
			break
		}
		if one, ok := v.(map[string]any); ok {
			s.Sessions = append(s.Sessions, RunningSession{
				AuditRef: oneLine(one["conn_audit_ref"], 64), ConnID: oneLine(one["conn_id"], MaxIDLen),
				Account: oneLine(one["account"], MaxHostnameLen), PeerID: oneLine(one["peer_id"], MaxIDLen),
			})
		}
	}
	return s, ""
}

// oneLine is a text or number of a report without control characters, at
// most max long; "" for anything else.
func oneLine(v any, max int) string {
	switch v.(type) {
	case string, float64:
	default:
		return ""
	}
	return Cut(strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, Text(v))), max)
}
