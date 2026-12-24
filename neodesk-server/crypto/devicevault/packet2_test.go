package devicevault

import (
	"bytes"
	"encoding/json"
	"testing"

	"golang.org/x/crypto/nacl/secretbox"

	"github.com/neodeskapp/neodesk/neodesk-server/crypto/hybrid"
)

// openPacket2 is the device's side (docs/hybrid-encryption.md, The packet).
func openPacket2(t *testing.T, key *hybrid.PrivateKey, label, id string, edPub, packet []byte) (map[string]any, bool) {
	t.Helper()
	kem, box := packet[:1120], packet[1120:]
	secret, err := key.Decapsulate(kem)
	if err != nil {
		t.Fatal(err)
	}
	k, err := secret.Key(label, []byte(id), edPub, key.PublicKey(), kem)
	if err != nil {
		t.Fatal(err)
	}
	plain, ok := secretbox.Open(nil, box, new([24]byte), &k)
	if !ok {
		return nil, false
	}
	var out map[string]any
	if err := json.Unmarshal(plain, &out); err != nil {
		t.Fatal(err)
	}
	return out, true
}

func TestPacketsOfFormat2OpenOnTheirDeviceOnly(t *testing.T) {
	key, err := hybrid.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	ed := bytes.Repeat([]byte{3}, 32)
	to := DeviceKeys{Ed25519: ed, Hybrid: key.PublicKey()}
	signin, err := SealSignin2(to, SigninPacket{V: 1, DeviceID: "123456789", Password: "<ä&>"})
	if err != nil {
		t.Fatal(err)
	}
	password, err := SealPassword2(to, PasswordPacket{V: 1, DeviceID: "123456789", Serial: 7})
	if err != nil {
		t.Fatal(err)
	}
	const signinUse, passwordUse = "neodesk packet2 signin", "neodesk packet2 password"
	if got, ok := openPacket2(t, key, signinUse, "123456789", ed, signin); !ok || got["v"] != 2.0 || got["password"] != "<ä&>" {
		t.Errorf("the sign-in opens to %v", got)
	}
	if got, ok := openPacket2(t, key, passwordUse, "123456789", ed, password); !ok || got["v"] != 2.0 || got["serial"] != 7.0 {
		t.Errorf("the password opens to %v", got)
	}
	for name, open := range map[string]func() bool{
		"as the other packet": func() bool { _, ok := openPacket2(t, key, passwordUse, "123456789", ed, signin); return ok },
		"for another ID":      func() bool { _, ok := openPacket2(t, key, signinUse, "123456780", ed, signin); return ok },
		"for another registered key": func() bool {
			_, ok := openPacket2(t, key, signinUse, "123456789", key.PublicKey()[:32], signin)
			return ok
		},
	} {
		if open() {
			t.Errorf("a packet opened %s", name)
		}
	}
	if _, err := SealSignin2(DeviceKeys{Ed25519: ed}, SigninPacket{}); err == nil {
		t.Error("sealed without the device's hybrid key")
	}
}
