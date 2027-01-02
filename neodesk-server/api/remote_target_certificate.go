package api

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/db"
)

// remoteTargetSecurity is what the certificate check of an RDP target found
// for guacd's connect: the security mode (empty lets guacd choose) and
// whether the server vouches for the certificate. guacd 1.5 can't check it
// itself: it gets the address the name was resolved to, so that it can't
// end up at another one, and it knows no fingerprints.
type remoteTargetSecurity struct {
	mode               string
	certificateChecked bool
}

// remoteTargetCertificateError refuses a target for its certificate. The
// fingerprint is set when a person may trust it.
type remoteTargetCertificateError struct {
	// code is the viewer's reason (web-ui/src/lib/remote/failure-texts.ts),
	// which says what to change; reason is the text for logs and Details.
	code        string
	reason      string
	fingerprint string
}

func (e *remoteTargetCertificateError) Error() string {
	if e.fingerprint == "" {
		return e.reason
	}
	return e.reason + " Fingerprint: " + e.fingerprint
}

// The protocols of an RDP negotiation ([MS-RDPBCGR] 2.2.1.1.1 and 2.2.1.2.1)
const (
	rdpProtocolTLS   = 0x1
	rdpProtocolNLA   = 0x2
	rdpNegotiation   = 0x2
	rdpNegotiateFail = 0x3
)

// checkRemoteTargetSecurity applies a target's TLS mode and certificate
// before guacd connects. host is the address the session is pinned to, name
// what the target was saved with. A saved fingerprint has to match; without
// one the system's authorities have to know the certificate, else the answer
// is an error with the fingerprint a person may trust. VNC has no such
// certificate, so nothing is checked there.
func checkRemoteTargetSecurity(ctx context.Context, target *db.RemoteTarget, host, name string) (remoteTargetSecurity, error) {
	if target.Protocol != "rdp" {
		return remoteTargetSecurity{}, nil
	}
	if target.TLSMode == "disabled" {
		if target.CertFingerprint != "" {
			return remoteTargetSecurity{}, &remoteTargetCertificateError{code: "rdp_tls_off", reason: "TLS encryption is off for this target, so its trusted certificate can't be checked."}
		}
		return remoteTargetSecurity{mode: "rdp"}, nil
	}
	state, err := rdpCertificate(ctx, net.JoinHostPort(host, strconv.Itoa(target.Port)), name)
	if errors.Is(err, errRDPWithoutTLS) {
		if target.TLSMode == "required" || target.CertFingerprint != "" {
			return remoteTargetSecurity{}, &remoteTargetCertificateError{code: "rdp_no_tls", reason: "The computer offers no TLS encryption."}
		}
		return remoteTargetSecurity{mode: "rdp"}, nil
	}
	if err != nil {
		return remoteTargetSecurity{}, err
	}
	checked := remoteTargetSecurity{certificateChecked: true}
	leaf := state.PeerCertificates[0]
	sum := sha256.Sum256(leaf.Raw)
	fingerprint := hex.EncodeToString(sum[:])
	if target.CertFingerprint != "" {
		want := plainFingerprint(target.CertFingerprint)
		if fingerprint != want {
			return remoteTargetSecurity{}, &remoteTargetCertificateError{code: "rdp_other_certificate", reason: "The computer's certificate is not the trusted one."}
		}
		return checked, nil
	}
	intermediates := x509.NewCertPool()
	for _, cert := range state.PeerCertificates[1:] {
		intermediates.AddCert(cert)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: name, Intermediates: intermediates}); err != nil {
		return remoteTargetSecurity{}, &remoteTargetCertificateError{code: "rdp_untrusted_certificate", reason: "The computer's certificate is not trusted.", fingerprint: fingerprint}
	}
	return checked, nil
}

// plainFingerprint is a fingerprint in small letters without the colons,
// spaces and dashes it may be written with.
func plainFingerprint(s string) string {
	return strings.NewReplacer(":", "", " ", "", "-", "").Replace(strings.ToLower(s))
}

var errRDPWithoutTLS = errors.New("the RDP server offers no TLS")

// rdpCertificate asks an RDP server for TLS, as an RDP client starts, and
// returns the TLS state with the certificate it shows.
func rdpCertificate(ctx context.Context, address, name string) (tls.ConnectionState, error) {
	ctx, cancel := context.WithTimeout(ctx, remoteTargetCheckTimeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
	if err != nil {
		return tls.ConnectionState{}, fmt.Errorf("the computer does not answer: %w", err)
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)

	// TPKT, X.224 connection request, RDP_NEG_REQ with TLS and NLA
	if _, err := conn.Write([]byte{
		3, 0, 0, 19,
		14, 0xe0, 0, 0, 0, 0, 0,
		1, 0, 8, 0, rdpProtocolTLS | rdpProtocolNLA, 0, 0, 0,
	}); err != nil {
		return tls.ConnectionState{}, err
	}
	header := make([]byte, 4)
	if _, err := io.ReadFull(conn, header); err != nil {
		return tls.ConnectionState{}, fmt.Errorf("the computer does not answer as an RDP server: %w", err)
	}
	length := int(binary.BigEndian.Uint16(header[2:]))
	if header[0] != 3 || length < 11 || length > 512 {
		return tls.ConnectionState{}, errors.New("the computer does not answer as an RDP server")
	}
	answer := make([]byte, length-len(header))
	if _, err := io.ReadFull(conn, answer); err != nil {
		return tls.ConnectionState{}, err
	}
	// Seven bytes of X.224, then the server's choice; an old server sends none
	if len(answer) < 15 || answer[7] == rdpNegotiateFail {
		return tls.ConnectionState{}, errRDPWithoutTLS
	}
	if answer[7] != rdpNegotiation || binary.LittleEndian.Uint32(answer[11:])&(rdpProtocolTLS|rdpProtocolNLA) == 0 {
		return tls.ConnectionState{}, errRDPWithoutTLS
	}
	secure := tls.Client(conn, &tls.Config{
		// Older Windows versions know nothing newer; this connection carries no data
		MinVersion:         tls.VersionTLS10, //nolint:gosec // only the certificate is read
		ServerName:         name,
		InsecureSkipVerify: true, //nolint:gosec // the caller checks the certificate
	})
	if err := secure.HandshakeContext(ctx); err != nil {
		return tls.ConnectionState{}, fmt.Errorf("TLS with the computer failed: %w", err)
	}
	state := secure.ConnectionState()
	if len(state.PeerCertificates) == 0 {
		return tls.ConnectionState{}, errors.New("the computer shows no certificate")
	}
	return state, nil
}

// guacError is the error instruction the viewer shows, with guacd's code for
// a failure at the target. A refusal has its reason code as a third value.
func guacError(err error) []byte {
	args := []string{err.Error(), "515"}
	var refusal *remoteTargetCertificateError
	if errors.As(err, &refusal) {
		args = append(args, refusal.code)
	}
	return encodeGuacInstruction(guacInstruction{opcode: "error", args: args})
}

// remoteTargetCheckTimeout bounds the question for the certificate, and
// writing a refusal to the browser.
const remoteTargetCheckTimeout = 5 * time.Second
