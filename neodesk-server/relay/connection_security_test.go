package relay

import (
	"crypto/ed25519"
	"crypto/rand"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/sessiongrant"
)

// Connection security suite — local loopback only.
// Covers unauthorized relay access, ticket consumption, and server-key impersonation guards.

func TestConnectionSecurity_SessionGrantRejectsWrongKeyAndDevice(t *testing.T) {
	now := time.Now().UTC()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := sessiongrant.NewSigner(priv)
	if err != nil {
		t.Fatal(err)
	}

	token, err := signer.Issue(sessiongrant.Claims{
		DeviceID:     "BD-12345",
		OperatorID:   "op-1",
		SessionID:    "sess-1",
		Transport:    "relay",
		Initiator:    "operator",
		Capabilities: []string{"desktop"},
		ExpiresAt:    now.Add(5 * time.Minute).Unix(),
		Nonce:        "n1",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Wrong device → reject (session hijack / retarget)
	if _, err := sessiongrant.Verify(token, signer.PublicKey(), "BD-OTHER", "relay", now); err == nil {
		t.Fatal("expected device binding rejection")
	}
	// Wrong transport → reject
	if _, err := sessiongrant.Verify(token, signer.PublicKey(), "BD-12345", "cdap", now); err == nil {
		t.Fatal("expected transport binding rejection")
	}

	// Impersonation: different server key must not verify
	_, evilPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	evilPub := evilPriv.Public().(ed25519.PublicKey)
	if _, err := sessiongrant.Verify(token, evilPub, "BD-12345", "relay", now); err == nil {
		t.Fatal("expected rejection under attacker public key")
	}
}
