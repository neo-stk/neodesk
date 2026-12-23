package catalogue

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
)

// deviceEventsJSON is the NeoDesk app's own description of the device
// audit file: every event the app writes there, the fields it may write
// and a sample line each. Its source is src/audit/device-events.json in
// neo-stk/hbb_common, the library the app's writer lives in;
// device-events.sh copies it here. TestDeviceRowsFollowTheApp fails when
// this copy and the catalogue disagree.
//
//go:generate bash device-events.sh
//go:embed device-events.json
var deviceEventsJSON []byte

// DeviceEvent is one event of the device audit file as the app describes
// it.
type DeviceEvent struct {
	Type        string   `json:"type"`
	Category    string   `json:"category"`
	Severity    string   `json:"severity"`
	Outcome     string   `json:"outcome"`
	Description string   `json:"description"`
	Fields      []string `json:"fields"`
	// Sample is a line as the app's writer writes it.
	Sample string `json:"sample"`
}

// DeviceField is one field of the device audit file as the app describes
// it.
type DeviceField struct {
	Path        string   `json:"path"`
	Type        string   `json:"type"`
	Values      []string `json:"values"`
	Description string   `json:"description"`
}

// DeviceFile is the app's description of the device audit file.
type DeviceFile struct {
	Schema int           `json:"schema"`
	Fields []DeviceField `json:"fields"`
	Events []DeviceEvent `json:"events"`
}

var deviceFile = func() DeviceFile {
	var f DeviceFile
	dec := json.NewDecoder(bytes.NewReader(deviceEventsJSON))
	if err := dec.Decode(&f); err != nil {
		panic(fmt.Sprintf("catalogue: device-events.json: %v", err))
	}
	return f
}()

// DeviceEvents returns the app's description of the device audit file,
// as vendored.
func DeviceEvents() DeviceFile {
	out := DeviceFile{Schema: deviceFile.Schema}
	for _, f := range deviceFile.Fields {
		f.Values = append([]string(nil), f.Values...)
		out.Fields = append(out.Fields, f)
	}
	for _, e := range deviceFile.Events {
		e.Fields = append([]string(nil), e.Fields...)
		out.Events = append(out.Events, e)
	}
	return out
}

// DeviceAuditLocation is the location a line of the device audit file
// has in Wazuh: the file's path on Windows, macOS or Linux, as the agent
// reads it (W63), after the agent's own prefix ("->", with the > written
// as \x{3e} for the rule file's XML) when there is one. The
// device rows take no line from elsewhere: a local user can put a JSON
// line in syslog (logger -t neodesk) or in another file an agent reads,
// but only an administrator can write this file. Windows takes a path in
// any case and with either separator, so the Windows part does too: an
// agent configured by hand with c:/program files/... names the same file.
const DeviceAuditLocation = `(?:^|-\x{3e})(?:(?:/var/lib/neodesk-audit/|/Library/Logs/NeoDesk Audit/)device-audit\.json|(?i:[a-z]:[\\/]program files[\\/]neodesk audit[\\/]device-audit\.json))\z`

// DeviceAuditPath is the file's path on Linux, where the content job's
// manager reads it.
const DeviceAuditPath = "/var/lib/neodesk-audit/device-audit.json"

// deviceSample is the app's sample line of an event type, nil when the
// app's file has none.
func deviceSample(typ string) []byte {
	for _, e := range deviceFile.Events {
		if e.Type == typ {
			return []byte(e.Sample)
		}
	}
	return nil
}

// deviceRows have a row per event the NeoDesk app writes to its device
// audit file (Row.Device). They are event types like the server's, with
// a client. prefix, so a device's own line never takes the rule of a
// server event about the same session. Offsets come from EventBlock.
// The level of each is set by what the line proves: the device itself
// wrote it, but a caller's id and name are what the caller claimed.
var deviceRows = []def{
	// The rules that follow a session look for any rule of
	// SessionLetInGroup on the agent: this one, or one of the endpoint
	// rules that answer for it (an unknown server, a direct session)
	row(94, "client.session.started", Session, 3, tSession, "Device audit file: incoming session started").device().alsoIn(SessionLetInGroup),
	row(95, "client.session.ended", Session, 3, tSession, "Device audit file: incoming session ended").device(),
	row(96, "client.session.refused", Session, 5, tDetect, "Device audit file: incoming session refused").device(),
	row(97, "client.file_transfer", Session, 3, tData, "Device audit file: files transferred in a session").device(),
	row(98, "client.terminal.opened", Session, 3, tSession, "Device audit file: terminal opened").device(),
	row(99, "client.terminal.closed", Session, 3, tSession, "Device audit file: terminal closed").device(),
	row(100, "client.elevation", Session, 5, tPrivilege, "Device audit file: a caller asked for administrator rights").device(),
	row(101, "client.unattended_changed", Device, 7, tDeviceCredential, "Device audit file: unattended access or the permanent password changed").device(),
	row(102, "client.server_changed", Device, 7, tDeviceAccess, "Device audit file: the ID, relay or API server of the device changed").device(),
	// Switching the device audit file on or off starts and stops that
	// audit log, which is what PCI DSS 10.2.6 asks to record.
	row(103, "client.audit_changed", Device, 7, tServer, "Device audit file: switched on or off, or file names switched").device(),
	row(104, "client.service.started", Device, 3, tLogged, "Device audit file: NeoDesk service started").device(),
	row(105, "client.service.stopped", Device, 3, tLogged, "Device audit file: NeoDesk service stopped").device(),
	// A response NeoDesk put on the device because of an alert, taken
	// back on the device by its administrator: impairs a defence.
	row(106, "client.response.released", Device, 8, tDeviceAccess, "Device audit file: an administrator released a block of sessions or an isolation", "T1562").device().alsoIn("neodesk_response"),
	row(107, "client.audit.dropped", Device, 5, tAuditCheck, "Device audit file: events could not be written").device(),
}
