// Package heartbeatsize says how large a heartbeat may be, for the three
// places that read one: the client API port, the console's port and the
// server's API.
package heartbeatsize

import (
	"bytes"
	"encoding/json"
)

const (
	// Plain is the most bytes of a heartbeat without an envelope, and what
	// is read of any heartbeat before its device is counted.
	Plain = 8192
	// Sealed is the most bytes of one with an envelope: the 512,000 bytes of
	// telemetry the server takes, sealed and in base64 (682,688), and room
	// for the envelope's other fields. Results of commands and tasks travel
	// in it, a single one with up to 256,000 bytes.
	Sealed = 700_000
)

// Head reads the first bytes of a heartbeat that is longer than Plain: the
// names it gives its device and whether it holds an envelope. The apps write
// id before the envelope. Nothing of it is proven until the envelope opens.
func Head(head []byte) (id, uuid string, sealed bool) {
	d := json.NewDecoder(bytes.NewReader(head))
	if open, err := d.Token(); err != nil || open != json.Delim('{') {
		return "", "", false
	}
	for {
		key, err := d.Token()
		if err != nil {
			return id, uuid, false
		}
		if key == "neodesk_envelope" {
			next, err := d.Token()
			return id, uuid, err == nil && next == json.Delim('{')
		}
		var value any
		if d.Decode(&value) != nil {
			return id, uuid, false
		}
		text, _ := value.(string)
		switch key {
		case "id":
			id = text
		case "uuid":
			uuid = text
		}
	}
}
