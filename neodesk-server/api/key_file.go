package api

import (
	"encoding/json"
	"log"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/cluster"
)

// Every server of an installation needs the same .device_vault_key: saved
// sign-ins, device passwords and the keys of sealed heartbeats open with it
// only. Each server notes the fingerprint of its file under its instance
// name, so that they can tell when one has another.

// keyFilesRow is the row of server_private with the notes, by instance.
const keyFilesRow = "key_files"

// keyFileNoteKept is how long the note of a server that is gone stays.
const keyFileNoteKept = 24 * time.Hour

type keyFileNote struct {
	Fingerprint string `json:"fingerprint"`
	// At is when the server last said so, in Unix seconds
	At int64 `json:"at"`
}

// SetInstanceName names this server among those of its installation, as in
// server_instances. Before SetKeyPair.
func (s *Server) SetInstanceName(name string) { s.instanceName = name }

func (s *Server) readKeyFiles() (raw string, notes map[string]keyFileNote, err error) {
	raw, err = s.db.GetPrivate(keyFilesRow)
	notes = map[string]keyFileNote{}
	if err == nil && raw != "" {
		err = json.Unmarshal([]byte(raw), &notes)
	}
	return raw, notes, err
}

// noteKeyFile writes this server's note and drops old ones.
func (s *Server) noteKeyFile(now time.Time) {
	if s.deviceVault == nil || s.instanceName == "" {
		return
	}
	// A lost swap means another server wrote its own
	for range 10 {
		raw, notes, err := s.readKeyFiles()
		if err != nil {
			log.Printf("[key-file] reading the servers' key files: %v", err)
			return
		}
		for name, note := range notes {
			if now.Sub(time.Unix(note.At, 0)) > keyFileNoteKept {
				delete(notes, name)
			}
		}
		notes[s.instanceName] = keyFileNote{Fingerprint: s.deviceVault.Fingerprint(), At: now.Unix()}
		text, err := json.Marshal(notes)
		if err != nil {
			return
		}
		var written bool
		if raw == "" {
			written, err = s.db.InsertPrivate(keyFilesRow, string(text))
		} else {
			written, err = s.db.CompareAndSwapPrivate(keyFilesRow, raw, string(text))
		}
		if err != nil {
			log.Printf("[key-file] noting this server's key file: %v", err)
			return
		}
		if written {
			return
		}
	}
}

// keyFileProblem says what is wrong with this server's .device_vault_key:
// "unreadable" when it could not be read or made, "differs" when another
// running server of the installation has another one, "" when all is well.
func (s *Server) keyFileProblem() string {
	if s.deviceVaultFailed {
		return "unreadable"
	}
	if s.deviceVault == nil || s.instanceName == "" {
		return ""
	}
	running, err := s.db.ListServerInstances(time.Now().Add(-cluster.InstanceLive))
	if err != nil || len(running) < 2 {
		return ""
	}
	_, notes, err := s.readKeyFiles()
	if err != nil {
		return ""
	}
	for _, other := range running {
		note, known := notes[other.Name]
		if known && other.Name != s.instanceName && note.Fingerprint != s.deviceVault.Fingerprint() {
			return "differs"
		}
	}
	return ""
}
