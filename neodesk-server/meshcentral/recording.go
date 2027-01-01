package meshcentral

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/neodeskapp/neodesk/neodesk-server/serverzone"
)

// relayMeta tracks operator session options for a pending relay ID.
type relayMeta struct {
	PeerID      string
	UserID      string
	SessionType string
	Protocol    int
	Record      bool
	ViewOnly    bool
	// ask holds the relay back until the person at the computer said yes.
	ask askGate
}

// setRelayMeta keeps or (nil) forgets a relay this instance set up. In a
// cluster the relay's sockets meet here: the record tells other instances
// to pass them on (SetRelayRouter).
func (g *Gateway) setRelayMeta(relayID string, meta *relayMeta) {
	if meta == nil {
		if _, had := g.relayMeta.LoadAndDelete(relayID); had && g.presence != nil {
			g.presence.Release("meshrelay", relayID)
		}
		return
	}
	g.relayMeta.Store(relayID, meta)
	if g.presence != nil {
		g.presence.Hold("meshrelay", relayID)
	}
}

func (g *Gateway) getRelayMeta(relayID string) *relayMeta {
	if v, ok := g.relayMeta.Load(relayID); ok {
		if m, ok := v.(*relayMeta); ok {
			return m
		}
	}
	return nil
}

// relayRecorder writes the messages of a relay to a file until the relay
// ends or a write fails.
type relayRecorder struct {
	mu   sync.Mutex
	file *os.File
	// failed is why the recording stopped before the session did
	failed error
}

// startRecording opens the recording of a relay that asked for one. Without
// one it answers nil, and err says why a relay that asked gets none.
func (g *Gateway) startRecording(relayID string, meta *relayMeta) (r *relayRecorder, path string, err error) {
	if meta == nil || !meta.Record {
		return nil, "", nil
	}
	if g.cfg == nil {
		err = errors.New("the server has no data folder")
	} else {
		r, path, err = openRelayRecorder(g.cfg.ServerDataDir(), meta.PeerID, relayID, meta.SessionType)
	}
	if err != nil {
		log.Printf("[mesh] The session of %s with %s is not recorded: %v", meta.UserID, meta.PeerID, err)
	}
	return r, path, err
}

// recordingFailedNotice tells a browser that its session is not recorded
// any more. It goes on the channel of MeshCentral's own control messages, so
// a page that doesn't know it leaves it out.
const recordingFailedNotice = `{"ctrlChannel":"` + relayCtrlChannel + `","type":"recording","state":"failed"}`

// sayNotRecorded sends recordingFailedNotice to the browsers among peers.
func sayNotRecorded(peers ...*relayPeer) {
	for _, p := range peers {
		if p.browser {
			_ = p.ws.Write(p.ctx, websocket.MessageText, []byte(recordingFailedNotice))
		}
	}
}

func openRelayRecorder(dataDir, peerID, relayID, sessionType string) (*relayRecorder, string, error) {
	dir := filepath.Join(dataDir, "mesh-recordings")
	if err := os.MkdirAll(dir, 0750); err != nil {
		return nil, "", err
	}
	name := fmtFilename(peerID, relayID, sessionType, time.Now())
	path := filepath.Join(dir, name)
	if !pathWithinDir(dir, path) {
		return nil, "", fmt.Errorf("invalid recording path")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0640)
	if err != nil {
		return nil, "", err
	}
	return &relayRecorder{file: f}, path, nil
}

// fmtFilename names a recording; the time in it is now in the server's
// time zone.
func fmtFilename(peerID, relayID, sessionType string, now time.Time) string {
	ts := now.In(serverzone.Location()).Format("20060102-150405")
	prefix := relayID
	if len(prefix) > 8 {
		prefix = prefix[:8]
	}
	return sanitizePathSegment(peerID) + "_" + sanitizePathSegment(sessionType) + "_" + ts + "_" + sanitizePathSegment(prefix) + ".mcrec"
}

func sanitizePathSegment(s string) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			out = append(out, c)
		} else {
			out = append(out, '_')
		}
	}
	if len(out) == 0 {
		return "segment"
	}
	return string(out)
}

func pathWithinDir(dir, target string) bool {
	cleanDir := filepath.Clean(dir)
	cleanTarget := filepath.Clean(target)
	if cleanDir == cleanTarget {
		return true
	}
	sep := string(os.PathSeparator)
	return strings.HasPrefix(cleanTarget, cleanDir+sep)
}

// Write adds a message. It reports false once, when the recording stops
// because the file can't be written.
func (r *relayRecorder) Write(messageType int, data []byte) bool {
	if r == nil || len(data) == 0 {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.file == nil {
		return true
	}
	// Simple container: ASCII line prefix + payload (NeoDesk raw capture, not MC-native mcrec).
	header := []byte{byte('T'), byte(messageType), byte(len(data) >> 16), byte(len(data) >> 8), byte(len(data))}
	_, err := r.file.Write(header)
	if err == nil {
		_, err = r.file.Write(data)
	}
	if err == nil {
		return true
	}
	r.failed = err
	log.Printf("[mesh] The recording %s stopped: %v", r.file.Name(), err)
	r.file.Close()
	r.file = nil
	return false
}

// Close ends the recording and answers why it is not complete, nil when it
// is.
func (r *relayRecorder) Close() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.file != nil {
		if err := r.file.Close(); err != nil {
			r.failed = err
			log.Printf("[mesh] The recording %s is not complete: %v", r.file.Name(), err)
		}
		r.file = nil
	}
	return r.failed
}

// recording reports whether the messages still go into the file.
func (r *relayRecorder) recording() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.file != nil
}
