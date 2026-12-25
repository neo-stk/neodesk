package api

import (
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// The two options of the device audit file (plan part E, W59): the app
// writes its own events to a local file a Wazuh agent reads, and with the
// second one the names of transferred files. Both are off unless set to Y
// and are server-managed options in the app: while the server sends one
// the device can't change it, and when the server stops sending it the
// device goes back to its own value.
const (
	optionAuditFile      = "nd-audit-file"
	optionAuditFileNames = "nd-audit-file-names"
)

// deviceAuditOptions takes the two audit file options out of the options
// the access rules give a device and returns what the device gets:
//
//   - a rule's own value, Y or N, for each option it sets (the strongest
//     rule wins, as for every option);
//   - nd-audit-file Y when no rule sets it and NeoDesk registered the
//     device's Wazuh agent through a connection whose switch "write the
//     device audit file" is on (WazuhAuditFileWanted);
//   - nothing while the server doesn't know the device's system yet, or
//     when it is one whose app has no such file (Android, iOS).
//
// The options go out with the update policy's options, which reach the
// Companion as well: it writes the file like NeoDesk Desktop. The error is
// a connection that can't be read.
func (s *Server) deviceAuditOptions(deviceID string, peer *db.Peer, strategy map[string]string) (map[string]string, error) {
	out := map[string]string{}
	for _, key := range []string{optionAuditFile, optionAuditFileNames} {
		if v, ok := strategy[key]; ok {
			out[key] = v
			delete(strategy, key)
		}
	}
	if auditFileHeldBack(peer) {
		return map[string]string{}, nil
	}
	if _, set := out[optionAuditFile]; !set && s.db != nil {
		wanted, err := s.db.WazuhAuditFileWanted(deviceID)
		if err != nil {
			return nil, err
		}
		if wanted {
			out[optionAuditFile] = "Y"
		}
	}
	return out, nil
}

// auditFileHeldBack reports whether the server holds the audit file
// options back from a device: the app writes the file on Windows, macOS and
// Linux.
func auditFileHeldBack(peer *db.Peer) bool {
	return peer == nil || osFamily(peer) == ""
}
