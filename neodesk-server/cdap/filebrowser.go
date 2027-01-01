// Package cdap — filebrowser handles file browsing and transfer sessions
// between the admin panel and CDAP devices. Uses a request-response pattern
// over WebSocket for directory listing, file download, and file upload.
package cdap

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// FileSession represents an active file browser session.
type FileSession struct {
	ID       string
	DeviceID string
	Username string
	Role     string

	browser    *websocket.Conn
	deviceConn *DeviceConn

	// pending tracks in-flight requests awaiting device response.
	pending sync.Map // requestID → chan *Message

	mu     sync.Mutex
	closed atomic.Bool
}

// FileEndPayload is sent when a file browser session ends.
type FileEndPayload struct {
	SessionID string `json:"session_id"`
	Reason    string `json:"reason,omitempty"`
}

// StartFileSession creates a new file browser session between the
// browser and a CDAP device.
func (g *Gateway) StartFileSession(ctx context.Context, browserConn *websocket.Conn, deviceID, username, role string) (*FileSession, error) {
	dc := g.GetDeviceConn(deviceID)
	if dc == nil {
		return nil, fmt.Errorf("device %s not connected", deviceID)
	}

	if dc.Manifest != nil {
		hasFile := false
		for _, cap := range dc.Manifest.Capabilities {
			if cap == "file_transfer" {
				hasFile = true
				break
			}
		}
		if !hasFile {
			return nil, fmt.Errorf("device %s does not support file_transfer", deviceID)
		}
	}

	sessionID := newSessionID("file")

	fs := &FileSession{
		ID:         sessionID,
		DeviceID:   deviceID,
		Username:   username,
		Role:       role,
		browser:    browserConn,
		deviceConn: dc,
	}

	// Notify device that a file browser session is starting.
	startPayload, _ := json.Marshal(map[string]string{
		"session_id": sessionID,
	})
	msg := &Message{
		Type:      "file_start",
		ID:        sessionID,
		Timestamp: httpx.ISOTime(time.Now()),
		Payload:   startPayload,
	}

	// The session is known before the device hears of it: a device that
	// answers at once must not find it missing
	g.fileSessions.Store(sessionID, fs)
	if err := dc.WriteMessage(ctx, msg); err != nil {
		g.fileSessions.Delete(sessionID)
		return nil, fmt.Errorf("send file_start to device: %w", err)
	}

	log.Printf("[cdap] File session %s started for device %s by %s", sessionID, deviceID, username)

	if g.auditLog != nil {
		g.auditLog.Log("cdap_file_started", dc.ClientIP, username, map[string]string{
			"session_id": sessionID,
			"device_id":  deviceID,
		})
	}

	return fs, nil
}

// RelayFileRequest forwards a file browser request (list, read, write, delete)
// from the browser to the device.
func (g *Gateway) RelayFileRequest(ctx context.Context, sessionID, requestType string, payload json.RawMessage) error {
	val, ok := g.fileSessions.Load(sessionID)
	if !ok {
		return fmt.Errorf("file session %s not found", sessionID)
	}
	fs := val.(*FileSession)
	if fs.closed.Load() {
		return fmt.Errorf("file session %s is closed", sessionID)
	}

	msg := &Message{
		Type:      requestType, // file_list, file_read, file_write, file_delete
		Timestamp: httpx.ISOTime(time.Now()),
		Payload:   payload,
	}

	return fs.deviceConn.WriteMessage(ctx, msg)
}

// HandleFileResponse is called when the device sends a file browser response.
// It forwards the response to the browser WebSocket.
func (g *Gateway) HandleFileResponse(ctx context.Context, sessionID, responseType string, payload json.RawMessage) error {
	val, ok := g.fileSessions.Load(sessionID)
	if !ok {
		return fmt.Errorf("file session %s not found", sessionID)
	}
	fs := val.(*FileSession)
	if fs.closed.Load() {
		return nil
	}

	output := map[string]any{
		"type":       responseType,
		"session_id": sessionID,
	}

	// Parse the payload to embed it inline
	var raw map[string]any
	if json.Unmarshal(payload, &raw) == nil {
		for k, v := range raw {
			output[k] = v
		}
	}

	outData, _ := json.Marshal(output)

	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.browser.Write(ctx, websocket.MessageText, outData)
}

// EndFileSession terminates a file browser session.
func (g *Gateway) EndFileSession(ctx context.Context, sessionID, reason string) {
	val, ok := g.fileSessions.LoadAndDelete(sessionID)
	if !ok {
		return
	}
	fs := val.(*FileSession)
	if fs.closed.Swap(true) {
		return
	}

	endPayload := FileEndPayload{
		SessionID: sessionID,
		Reason:    reason,
	}
	data, _ := json.Marshal(endPayload)
	msg := &Message{
		Type:      "file_end",
		Timestamp: httpx.ISOTime(time.Now()),
		Payload:   data,
	}
	fs.deviceConn.WriteMessage(ctx, msg)

	endMsg, _ := json.Marshal(map[string]string{
		"type":       "end",
		"session_id": sessionID,
		"reason":     reason,
	})
	fs.mu.Lock()
	fs.browser.Write(ctx, websocket.MessageText, endMsg)
	fs.mu.Unlock()
	fs.browser.Close(websocket.StatusNormalClosure, reason)

	log.Printf("[cdap] File session %s ended: %s", sessionID, reason)

	if g.auditLog != nil {
		g.auditLog.Log("cdap_file_ended", fs.deviceConn.ClientIP, fs.Username, map[string]string{
			"session_id": sessionID,
			"device_id":  fs.DeviceID,
			"reason":     reason,
		})
	}
}
