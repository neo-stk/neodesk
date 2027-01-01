package codec

import (
	"bytes"
	"net"
	"testing"
	"time"

	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
	"google.golang.org/protobuf/proto"
)

// testConn is a simple in-memory net.Conn backed by a bytes.Buffer for testing.
type testConn struct {
	readBuf  *bytes.Buffer
	writeBuf *bytes.Buffer
}

func newTestConn() *testConn {
	return &testConn{
		readBuf:  &bytes.Buffer{},
		writeBuf: &bytes.Buffer{},
	}
}

func (c *testConn) Read(b []byte) (int, error)         { return c.readBuf.Read(b) }
func (c *testConn) Write(b []byte) (int, error)        { return c.writeBuf.Write(b) }
func (c *testConn) Close() error                       { return nil }
func (c *testConn) LocalAddr() net.Addr                { return &net.TCPAddr{} }
func (c *testConn) RemoteAddr() net.Addr               { return &net.TCPAddr{} }
func (c *testConn) SetDeadline(t time.Time) error      { return nil }
func (c *testConn) SetReadDeadline(t time.Time) error  { return nil }
func (c *testConn) SetWriteDeadline(t time.Time) error { return nil }

func TestWriteReadFrameRoundTrip(t *testing.T) {
	conn := newTestConn()

	// Create a RegisterPeer message
	msg := &pb.RendezvousMessage{
		Union: &pb.RendezvousMessage_RegisterPeer{
			RegisterPeer: &pb.RegisterPeer{
				Id:     "TEST12345",
				Serial: 42,
			},
		},
	}

	// Write to buffer
	if err := WriteRawProto(conn, msg); err != nil {
		t.Fatalf("WriteRawProto error: %v", err)
	}

	// Move written data to read buffer for reading back
	conn.readBuf = bytes.NewBuffer(conn.writeBuf.Bytes())

	// Read back
	decoded, err := ReadRawProto(conn, 0)
	if err != nil {
		t.Fatalf("ReadRawProto error: %v", err)
	}

	rp := decoded.GetRegisterPeer()
	if rp == nil {
		t.Fatal("expected RegisterPeer, got nil")
	}
	if rp.Id != "TEST12345" {
		t.Errorf("id mismatch: got %q, want %q", rp.Id, "TEST12345")
	}
	if rp.Serial != 42 {
		t.Errorf("serial mismatch: got %d, want %d", rp.Serial, 42)
	}
}

func TestRawFrameRoundTrip(t *testing.T) {
	conn := newTestConn()

	original := []byte("hello neodesk relay data")
	if err := WriteRawBytes(conn, original); err != nil {
		t.Fatalf("WriteRawBytes error: %v", err)
	}

	conn.readBuf = bytes.NewBuffer(conn.writeBuf.Bytes())
	decoded, err := ReadRawBytes(conn, 0)
	if err != nil {
		t.Fatalf("ReadRawBytes error: %v", err)
	}

	if !bytes.Equal(decoded, original) {
		t.Errorf("data mismatch: got %v, want %v", decoded, original)
	}
}

func TestUDPRoundTrip(t *testing.T) {
	msg := &pb.RendezvousMessage{
		Union: &pb.RendezvousMessage_PunchHoleRequest{
			PunchHoleRequest: &pb.PunchHoleRequest{
				Id:      "TARGET123",
				NatType: pb.NatType_ASYMMETRIC,
			},
		},
	}

	data, err := proto.Marshal(msg)
	if err != nil {
		t.Fatalf("proto.Marshal error: %v", err)
	}

	decoded, err := DecodeUDP(data)
	if err != nil {
		t.Fatalf("DecodeUDP error: %v", err)
	}

	phr := decoded.GetPunchHoleRequest()
	if phr == nil {
		t.Fatal("expected PunchHoleRequest, got nil")
	}
	if phr.Id != "TARGET123" {
		t.Errorf("id mismatch: got %q", phr.Id)
	}
	if phr.NatType != pb.NatType_ASYMMETRIC {
		t.Errorf("nat_type mismatch: got %v", phr.NatType)
	}
}

func TestFrameTooLarge(t *testing.T) {
	conn := newTestConn()

	// One byte over MaxFrameSize is refused
	bigPayload := make([]byte, MaxFrameSize+1)
	err := WriteRawBytes(conn, bigPayload)
	if err == nil {
		t.Error("expected error for oversized payload, got nil")
	}
}

func TestWriteReadRawBytesMaxPeerFrame(t *testing.T) {
	// Peer relay frames may exceed MaxFrameSize (64 KiB) but stay under MaxPeerFrameSize.
	conn := newTestConn()
	payload := make([]byte, MaxFrameSize+1024)
	for i := range payload {
		payload[i] = byte(i % 251)
	}
	if err := WriteRawBytesMax(conn, payload, MaxPeerFrameSize); err != nil {
		t.Fatalf("WriteRawBytesMax: %v", err)
	}
	conn.readBuf = bytes.NewBuffer(conn.writeBuf.Bytes())
	got, err := ReadRawBytesMax(conn, 0, MaxPeerFrameSize)
	if err != nil {
		t.Fatalf("ReadRawBytesMax: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("round-trip mismatch: len got=%d want=%d", len(got), len(payload))
	}
	if err := WriteRawBytesMax(conn, make([]byte, MaxPeerFrameSize+1), MaxPeerFrameSize); err == nil {
		t.Fatal("expected error for payload above MaxPeerFrameSize")
	}
}

func TestZeroLengthFrame(t *testing.T) {
	conn := newTestConn()

	// Write a 1-byte header encoding zero payload length: (0 << 2) | 0x00 = 0x00
	conn.readBuf.Write([]byte{0x00})

	_, err := ReadRawProto(conn, 0)
	if err == nil {
		t.Error("expected control frame error for zero-length frame, got nil")
	}
}

func TestZeroLengthRawFrame(t *testing.T) {
	conn := newTestConn()

	// RustDesk BytesCodec permits an empty raw payload as a valid 0x00 frame.
	conn.readBuf.Write([]byte{0x00})

	got, err := ReadRawBytesMax(conn, 0, MaxPeerFrameSize)
	if err != nil {
		t.Fatalf("ReadRawBytesMax: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected empty payload, got %d bytes", len(got))
	}
}

func BenchmarkWriteFrame(b *testing.B) {
	conn := newTestConn()
	msg := &pb.RendezvousMessage{
		Union: &pb.RendezvousMessage_RegisterPeer{
			RegisterPeer: &pb.RegisterPeer{Id: "BENCH123", Serial: 1},
		},
	}
	for i := 0; i < b.N; i++ {
		conn.writeBuf.Reset()
		WriteRawProto(conn, msg)
	}
}

func TestEncodeHeaderSizes(t *testing.T) {
	tests := []struct {
		payloadLen  int
		wantHeadLen int
	}{
		{0, 1},
		{1, 1},
		{63, 1},      // max for 1-byte header
		{64, 2},      // needs 2-byte header
		{16383, 2},   // max for 2-byte header
		{16384, 3},   // needs 3-byte header
		{4194303, 3}, // max for 3-byte header
		{4194304, 4}, // needs 4-byte header
	}

	for _, tt := range tests {
		hdr := encodeHeader(tt.payloadLen)
		if len(hdr) != tt.wantHeadLen {
			t.Errorf("encodeHeader(%d) = %d bytes, want %d bytes", tt.payloadLen, len(hdr), tt.wantHeadLen)
		}

		// Verify round-trip: decode header should give back the same payload length
		headLen := int(hdr[0]&0x03) + 1
		if headLen != tt.wantHeadLen {
			t.Errorf("decoded headLen=%d, want %d for payload=%d", headLen, tt.wantHeadLen, tt.payloadLen)
		}

		var n uint32
		switch headLen {
		case 1:
			n = uint32(hdr[0])
		case 2:
			n = uint32(hdr[0]) | uint32(hdr[1])<<8
		case 3:
			n = uint32(hdr[0]) | uint32(hdr[1])<<8 | uint32(hdr[2])<<16
		case 4:
			n = uint32(hdr[0]) | uint32(hdr[1])<<8 | uint32(hdr[2])<<16 | uint32(hdr[3])<<24
		}
		decoded := int(n >> 2)
		if decoded != tt.payloadLen {
			t.Errorf("encodeHeader(%d) round-trip: decoded=%d", tt.payloadLen, decoded)
		}
	}
}
