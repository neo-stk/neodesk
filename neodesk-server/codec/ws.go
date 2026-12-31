// WebSocket framing adapter for RustDesk protobuf messages.
// WebSocket provides its own message framing, so we do NOT add
// the 2-byte length header used by TCP — raw protobuf goes directly
// into binary WS frames.
package codec

import (
	"context"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
	"google.golang.org/protobuf/proto"
)

// WSConn wraps a WebSocket connection for protobuf message I/O.
type WSConn struct {
	WS               *websocket.Conn
	Ctx              context.Context
	Addr             string // remote address string (for logging)
	writeMu          sync.Mutex
	keepAliveHandler func()
	readTimeout      time.Duration
	cipher           Cipher
	connectedAt      time.Time
	// The counts are read from other goroutines than the one that reads
	// or writes: the signal server's keepalive loop asks FramesRead while
	// the read loop counts, and the read loop asks SessionSummary while
	// the keepalive loop writes.
	framesRead  atomic.Int64
	framesWrite atomic.Int64
	gotRead     atomic.Bool
	gotWrite    atomic.Bool
}

// Cipher seals and opens the messages of a connection after its key exchange.
type Cipher interface {
	Seal(plain []byte) []byte
	Open(sealed []byte) ([]byte, error)
}

// NewWSConn creates a WSConn from an accepted WebSocket connection.
func NewWSConn(ws *websocket.Conn, ctx context.Context, remoteAddr string) *WSConn {
	return &WSConn{WS: ws, Ctx: ctx, Addr: remoteAddr, connectedAt: time.Now()}
}

// SetKeepAliveHandler registers a callback for empty binary keepalive frames.
func (c *WSConn) SetKeepAliveHandler(handler func()) {
	c.keepAliveHandler = handler
}

// SetReadTimeout bounds the wait for each frame ReadMessage reads, empty
// keepalive frames included; zero waits without limit. A frame that does not
// arrive in time closes the connection.
func (c *WSConn) SetReadTimeout(d time.Duration) {
	c.readTimeout = d
}

// SetCipher seals every message from now on. Empty keepalive frames stay
// empty, as on TCP. It is set before anyone else reads or writes.
func (c *WSConn) SetCipher(cipher Cipher) {
	c.cipher = cipher
}

// WSOpening is a connection during its key exchange (Opening).
type WSOpening struct {
	*WSConn
	ctx context.Context
}

// Opening is c until its key exchange is done, within limit for all of it.
// done ends that time.
func (c *WSConn) Opening(limit time.Duration) (opening WSOpening, done context.CancelFunc) {
	ctx, cancel := context.WithTimeout(c.Ctx, limit)
	return WSOpening{c, ctx}, cancel
}

// WriteMessage is WSConn's, within the limit.
func (o WSOpening) WriteMessage(msg *pb.RendezvousMessage) error {
	data, err := proto.Marshal(msg)
	if err != nil {
		return fmt.Errorf("ws marshal: %w", err)
	}
	o.framesWrite.Add(1)
	o.logFirstWriteFrame(data)
	return o.WS.Write(o.ctx, websocket.MessageBinary, data)
}

// ReadMessage reads the next frame. An empty one is an error: nothing keeps
// a connection open whose key exchange isn't done.
func (o WSOpening) ReadMessage() (*pb.RendezvousMessage, error) {
	typ, data, err := o.WS.Read(o.ctx)
	if err != nil {
		return nil, fmt.Errorf("ws read: %w", err)
	}
	if typ != websocket.MessageBinary {
		return nil, fmt.Errorf("ws: expected binary frame, got %v", typ)
	}
	o.framesRead.Add(1)
	o.logFirstReadFrame(typ, data)
	if len(data) == 0 {
		return nil, ErrEmptyFrame
	}
	msg := &pb.RendezvousMessage{}
	if err := proto.Unmarshal(data, msg); err != nil {
		return nil, fmt.Errorf("ws unmarshal: %w", err)
	}
	return msg, nil
}

func (c *WSConn) readFrame() (websocket.MessageType, []byte, error) {
	if c.readTimeout <= 0 {
		return c.WS.Read(c.Ctx)
	}
	ctx, cancel := context.WithTimeout(c.Ctx, c.readTimeout)
	defer cancel()
	return c.WS.Read(ctx)
}

// ReadMessage reads one binary WS frame and decodes it as a RendezvousMessage.
func (c *WSConn) ReadMessage() (*pb.RendezvousMessage, error) {
	for {
		typ, data, err := c.readFrame()
		if err != nil {
			return nil, fmt.Errorf("ws read: %w", err)
		}
		if typ != websocket.MessageBinary {
			return nil, fmt.Errorf("ws: expected binary frame, got %v", typ)
		}
		c.framesRead.Add(1)
		c.logFirstReadFrame(typ, data)
		if len(data) == 0 {
			if c.keepAliveHandler != nil {
				c.keepAliveHandler()
			}
			continue
		}
		if c.cipher != nil {
			if data, err = c.cipher.Open(data); err != nil {
				return nil, fmt.Errorf("ws read: %w", err)
			}
		}

		msg := &pb.RendezvousMessage{}
		if err := proto.Unmarshal(data, msg); err != nil {
			return nil, fmt.Errorf("ws unmarshal: %w", err)
		}
		return msg, nil
	}
}

// WriteMessage encodes a RendezvousMessage and sends it as a binary WS frame.
func (c *WSConn) WriteMessage(msg *pb.RendezvousMessage) error {
	data, err := proto.Marshal(msg)
	if err != nil {
		return fmt.Errorf("ws marshal: %w", err)
	}
	return c.WriteRaw(data)
}

// WriteRaw sends raw bytes as a binary WS frame (for relay passthrough).
func (c *WSConn) WriteRaw(data []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	c.framesWrite.Add(1)
	if c.cipher != nil && len(data) > 0 {
		data = c.cipher.Seal(data)
	}
	c.logFirstWriteFrame(data)
	return c.WS.Write(c.Ctx, websocket.MessageBinary, data)
}

// WriteKeepAlive sends an empty binary WS frame. RustDesk clients treat empty
// signal-stream frames as keepalive pings and reply with an empty frame.
func (c *WSConn) WriteKeepAlive() error {
	return c.WriteRaw(nil)
}

// ReadRaw reads one binary WS frame and returns raw bytes.
func (c *WSConn) ReadRaw() ([]byte, error) {
	typ, data, err := c.WS.Read(c.Ctx)
	if err != nil {
		return nil, err
	}
	if typ != websocket.MessageBinary {
		return nil, fmt.Errorf("ws: expected binary frame, got %v", typ)
	}
	return data, nil
}

// RemoteAddr returns the remote address string.
func (c *WSConn) RemoteAddr() string {
	return c.Addr
}

// FramesRead returns how many binary frames have been read on this connection.
// Used by signal keepalive to avoid sending empty frames on ephemeral
// RequestRelay sessions that already exchanged real protobuf.
func (c *WSConn) FramesRead() int {
	return int(c.framesRead.Load())
}

// Close closes the WebSocket connection with a normal closure status.
func (c *WSConn) Close() error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.WS.Close(websocket.StatusNormalClosure, "")
}

// WSToNetConn returns a net.Conn adapter for the WebSocket.
// Useful for relay relay pipe where io.Copy needs a standard net.Conn.
func WSToNetConn(ws *websocket.Conn) net.Conn {
	return websocket.NetConn(context.Background(), ws, websocket.MessageBinary)
}
