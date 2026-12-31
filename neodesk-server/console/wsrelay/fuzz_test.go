package wsrelay

import (
	"bytes"
	"encoding/hex"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/codec"
)

// The fuzz tests check properties of their own. The answers of the old
// service for the recorded inputs are pinned by the replays of
// testdata/node_codec.json and testdata/node_relay.json.

// FuzzRendezvousDecode decodes any payload without failing to stop and
// reads it as the signal server does (codec.DecodeUDP): decoded or not,
// and the request with its id. The check reads frames as the servers do
// (RM20), so protobufjs is not asked.
func FuzzRendezvousDecode(f *testing.F) {
	rec := loadCodec(f)
	for _, v := range rec.Vectors {
		b, _ := hex.DecodeString(v.Hex)
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, payload []byte) {
		msg, err := decodeRendezvous(payload)
		if (msg == nil) == (err == nil) {
			t.Fatalf("message %v and error %v", msg, err)
		}
		server, serverErr := codec.DecodeUDP(payload)
		if (serverErr == nil) != (msg != nil) {
			t.Fatalf("%x: decoded %v, the server %v", payload, err, serverErr)
		}
		if msg == nil {
			return
		}
		read := func(r *rendezvousRequest) string {
			if r == nil {
				return "none"
			}
			return "id " + r.ID
		}
		punch, relay := "none", "none"
		if p := server.GetPunchHoleRequest(); p != nil {
			punch = "id " + p.GetId()
		}
		if r := server.GetRequestRelay(); r != nil {
			relay = "id " + r.GetId()
		}
		if read(msg.PunchHoleRequest) != punch || read(msg.RequestRelay) != relay {
			t.Fatalf("%x: the server reads %v, the check %+v %+v", payload, server, msg.PunchHoleRequest, msg.RequestRelay)
		}
	})
}

// FuzzEncodeRelayFrame: every payload up to the limit comes back out of
// the decoder as it went in, with the shortest header.
func FuzzEncodeRelayFrame(f *testing.F) {
	f.Add([]byte{}, 0)
	f.Add([]byte("abc"), 70)
	f.Add([]byte{1}, 16400)
	f.Fuzz(func(t *testing.T, seed []byte, extra int) {
		if extra < 0 {
			extra = -extra
		}
		payload := append(append([]byte{}, seed...), make([]byte, extra%(1<<22+64))...)
		frame, err := EncodeRelayFrame(payload)
		if err != nil {
			t.Fatal(err)
		}
		header := len(frame) - len(payload)
		want := 1
		switch {
		case len(payload) > 0x3FFFFF:
			want = 4
		case len(payload) > 0x3FFF:
			want = 3
		case len(payload) > 0x3F:
			want = 2
		}
		if header != want || int(frame[0]&3)+1 != want {
			t.Fatalf("length %d: header of %d bytes", len(payload), header)
		}
		d := &frameDecoder{}
		frames, err := d.feed(frame)
		if err != nil || len(frames) != 1 || !bytes.Equal(frames[0], payload) || len(d.buf) != 0 {
			t.Fatalf("length %d: round trip failed: %v", len(payload), err)
		}
	})
}
