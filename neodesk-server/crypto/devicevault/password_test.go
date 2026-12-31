package devicevault

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/crypto/nacl/box"
)

// passwordVectorFile is the test vector of the device password packet,
// format 1, for the client's side. Made up: the seed opens nothing.
// ND_WRITE_PASSWORD_VECTOR=1 writes it anew.
var passwordVectorFile = filepath.Join("testdata", "device-password-v1.json")

type passwordVector struct {
	Comment          string `json:"comment"`
	Ed25519SeedHex   string `json:"ed25519_seed_hex"`
	Ed25519PublicHex string `json:"ed25519_public_hex"`
	Password         string `json:"password"`
	Challenge        string `json:"challenge"`
	LoginAnswerB64   string `json:"login_answer_base64"`
	Plaintext        string `json:"plaintext"`
	PacketBase64     string `json:"packet_base64"`
}

const vectorPassword = "Made-Up-Vector-Pass-ä€"

func vectorPasswordPacket() PasswordPacket {
	salt := "SaltOfThirtyTwoCharactersMadeUp1"
	return PasswordPacket{
		V: 1, DeviceID: "123456789", Op: PasswordOpSet, Salt: salt,
		H1:     base64.StdEncoding.EncodeToString(PasswordH1(vectorPassword, salt)),
		Serial: 1795000000123, NotAfter: 1795000600, Nonce: "AAECAwQFBgcICQoLDA0ODw",
	}
}

// TestPasswordPacketOpensOnlyForTheDevice: a packet opens with the
// device's key pair to the wire format's JSON (keys in order), carries
// the hash and not the password, and does not open for another device.
func TestPasswordPacketOpensOnlyForTheDevice(t *testing.T) {
	edPub, xPub, xSec := deviceKeys(bytes.Repeat([]byte{3}, 32))
	packet, err := SealPassword(edPub, vectorPasswordPacket(), nil)
	if err != nil {
		t.Fatal(err)
	}
	plain, ok := box.OpenAnonymous(nil, packet, &xPub, &xSec)
	if !ok {
		t.Fatal("the device does not open the packet")
	}
	h1 := base64.StdEncoding.EncodeToString(PasswordH1(vectorPassword, "SaltOfThirtyTwoCharactersMadeUp1"))
	want := `{"v":1,"device_id":"123456789","op":"set","salt":"SaltOfThirtyTwoCharactersMadeUp1","h1":"` + h1 + `","serial":1795000000123,"not_after":1795000600,"nonce":"AAECAwQFBgcICQoLDA0ODw"}`
	if string(plain) != want {
		t.Fatalf("plaintext\n got  %s\n want %s", plain, want)
	}
	if bytes.Contains(plain, []byte("Made-Up")) {
		t.Fatal("the packet carries the password")
	}
	_, otherPub, otherSec := deviceKeys(bytes.Repeat([]byte{4}, 32))
	if _, ok := box.OpenAnonymous(nil, packet, &otherPub, &otherSec); ok {
		t.Error("another device opens the packet")
	}
	cleared, _ := SealPassword(edPub, PasswordPacket{V: 1, DeviceID: "123456789", Op: PasswordOpClear, Serial: 2, NotAfter: 3, Nonce: "n"}, nil)
	plain, _ = box.OpenAnonymous(nil, cleared, &xPub, &xSec)
	if string(plain) != `{"v":1,"device_id":"123456789","op":"clear","salt":"","h1":"","serial":2,"not_after":3,"nonce":"n"}` {
		t.Fatalf("clear: %s", plain)
	}
}

// TestDevicePasswordSealedForItsDevice: a password sealed for one device
// opens for it, and not for another device, as a saved sign-in or as an
// organization's password.
func TestDevicePasswordSealedForItsDevice(t *testing.T) {
	v, err := FromKey(bytes.Repeat([]byte{9}, 32))
	if err != nil {
		t.Fatal(err)
	}
	nonce, cipher, err := v.SealDevicePassword("DEV1", "secret-1")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := v.OpenDevicePassword("DEV1", nonce, cipher, KeyID); err != nil || got != "secret-1" {
		t.Fatalf("open: %q %v", got, err)
	}
	if _, err := v.OpenDevicePassword("DEV2", nonce, cipher, KeyID); err == nil {
		t.Error("opens for another device")
	}
	if _, err := v.Open("DEV1", FieldPassword, nonce, cipher, KeyID); err == nil {
		t.Error("opens as a saved sign-in")
	}
	if _, err := v.OpenOrgPassword("", "DEV1", nonce, cipher, KeyID); err == nil {
		t.Error("opens as an organization's password")
	}
}

// TestDevicePasswordVector: the vector file's packet opens with its keys
// to its plaintext, sealing again with the fixed ephemeral key gives it,
// and its login answer is the one its password, salt and challenge make.
func TestDevicePasswordVector(t *testing.T) {
	seed := bytes.Repeat([]byte{0x42}, 32)
	edPub, xPub, xSec := deviceKeys(seed)
	p := vectorPasswordPacket()
	fresh, err := SealPassword(edPub, p, fixedRand{})
	if err != nil {
		t.Fatal(err)
	}
	plain, ok := box.OpenAnonymous(nil, fresh, &xPub, &xSec)
	if !ok {
		t.Fatal("the vector's packet does not open")
	}
	challenge := "Q7mZ2xYb"
	answer := base64.StdEncoding.EncodeToString(LoginAnswer(vectorPassword, p.Salt, challenge))
	if os.Getenv("ND_WRITE_PASSWORD_VECTOR") == "1" {
		v := passwordVector{
			Comment:          "NeoDesk device password from the console, format 1 (made-up keys and values). packet = crypto_box_seal(plaintext, crypto_sign_ed25519_pk_to_curve25519(ed25519_public)). h1 = SHA-256(password || salt); login answer = SHA-256(h1 || challenge).",
			Ed25519SeedHex:   hex.EncodeToString(seed),
			Ed25519PublicHex: hex.EncodeToString(edPub),
			Password:         vectorPassword,
			Challenge:        challenge,
			LoginAnswerB64:   answer,
			Plaintext:        string(plain),
			PacketBase64:     base64.StdEncoding.EncodeToString(fresh),
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(v); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(passwordVectorFile, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(passwordVectorFile)
	if err != nil {
		t.Fatal(err)
	}
	var v passwordVector
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if v.Ed25519PublicHex != hex.EncodeToString(edPub) || v.Password != vectorPassword || v.Challenge != challenge {
		t.Fatal("the vector's keys or values are not the test's")
	}
	if v.PacketBase64 != base64.StdEncoding.EncodeToString(fresh) || v.Plaintext != string(plain) {
		t.Error("sealing the vector's plaintext no longer gives its packet")
	}
	if v.LoginAnswerB64 != answer {
		t.Error("the vector's login answer is not the one its values make")
	}
}
