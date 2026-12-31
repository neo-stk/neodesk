// Package crypto — secure TCP handshake for the NeoDesk signal server.
//
// Implements the RustDesk "secure TCP" protocol used by newer clients (≥1.2.x):
//
// Protocol flow:
//  1. Server accepts TCP connection
//  2. Server sends KeyExchange{keys: [ed25519_sign(server_curve25519_pubkey)],
//     version: 1, signed_params: ed25519_sign("rdkx-params" || KxParams{pk, 1})}.
//     The signed key is 96 bytes: [64-byte Ed25519 signature][32-byte Curve25519 pubkey]
//     (matches libsodium crypto_sign combined mode). The Curve25519 key is made
//     for this connection, as hbbs does; only the signature uses the server's
//     long-term key, so a leaked id_ed25519 does not open recorded sessions.
//     Bit 255 of the key is set: X25519 ignores it, and a client that knows
//     key exchange versions then requires signed_params (see kx.go).
//  3. Client verifies Ed25519 signature, extracts server's Curve25519 pubkey
//  4. Client sends KeyExchange{keys: [client_curve25519_pubkey, nacl_box_encrypted_sym_key],
//     version: the version it picked}. A client from before versions sends no
//     version, which is 0.
//  5. Server decrypts symmetric key using NaCl box
//  6. All subsequent messages encrypted with NaCl secretbox: under the one
//     key both ways at version 0, under one derived key per direction from
//     version 1 on
//
// KxParams also offers version 2 with a hybrid key (kx2.go). A client that
// knows it sends KeyExchange{nd_kem_ct} in step 4 and nothing else, and there
// is no symmetric key to decrypt.
//
// Backward compatible: if client sends a non-KeyExchange message (old client),
// the server processes it directly without encryption.
//
// The ID server's WebSocket runs the same exchange with an app that asks for
// it (NegotiateSecureWS).
package crypto

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"net"
	"sync"
	"time"

	"golang.org/x/crypto/curve25519"
	"golang.org/x/crypto/nacl/box"
	"golang.org/x/crypto/nacl/secretbox"

	"github.com/neodeskapp/neodesk/neodesk-server/codec"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto/hybrid"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
	"google.golang.org/protobuf/proto"
)

// Cipher seals and opens the messages of one connection after its key
// exchange, on the server's side.
type Cipher struct {
	// sendKey seals what the server sends and recvKey opens what the client
	// sends. At key exchange version 0 both are the exchanged key; at
	// version 1 they are the responder's and the initiator's derived key.
	sendKey   [32]byte
	recvKey   [32]byte
	version   uint32
	sendNonce uint64
	recvNonce uint64
	sendMu    sync.Mutex
	recvMu    sync.Mutex
}

// KxVersion is the key exchange version the connection runs.
func (c *Cipher) KxVersion() uint32 {
	return c.version
}

// Seal encrypts the next message the server sends.
func (c *Cipher) Seal(plain []byte) []byte {
	// RustDesk uses pre-increment: first message uses nonce=1
	c.sendMu.Lock()
	c.sendNonce++
	nonce := makeNonce(c.sendNonce)
	c.sendMu.Unlock()
	return secretbox.Seal(nil, plain, &nonce, &c.sendKey)
}

// Open decrypts the next message of the client.
func (c *Cipher) Open(sealed []byte) ([]byte, error) {
	c.recvMu.Lock()
	c.recvNonce++
	n := c.recvNonce
	c.recvMu.Unlock()
	nonce := makeNonce(n)
	plain, ok := secretbox.Open(nil, sealed, &nonce, &c.recvKey)
	if !ok {
		return nil, fmt.Errorf("secure: decryption failed (nonce=%d)", n)
	}
	return plain, nil
}

// SecureTCPConn wraps a net.Conn with NaCl secretbox encryption/decryption.
// After the key exchange, all reads and writes go through this wrapper.
type SecureTCPConn struct {
	conn net.Conn
	*Cipher
}

// makeNonce builds a 24-byte NaCl nonce from a sequential counter.
// Format: [u64 LE counter][16 zero bytes] — matches RustDesk convention.
func makeNonce(counter uint64) [24]byte {
	var nonce [24]byte
	binary.LittleEndian.PutUint64(nonce[:8], counter)
	return nonce
}

// Read reads and decrypts data from the underlying connection.
// This implements the io.Reader interface at the raw level, but for
// the RustDesk protocol we use ReadMessage instead.
func (sc *SecureTCPConn) Read(p []byte) (int, error) {
	return sc.conn.Read(p)
}

// Write writes data to the underlying connection.
func (sc *SecureTCPConn) Write(p []byte) (int, error) {
	return sc.conn.Write(p)
}

// Close closes the underlying connection.
func (sc *SecureTCPConn) Close() error {
	return sc.conn.Close()
}

// RemoteAddr returns the remote address.
func (sc *SecureTCPConn) RemoteAddr() net.Addr {
	return sc.conn.RemoteAddr()
}

// LocalAddr returns the local address.
func (sc *SecureTCPConn) LocalAddr() net.Addr {
	return sc.conn.LocalAddr()
}

// SetDeadline sets the read and write deadlines.
func (sc *SecureTCPConn) SetDeadline(t time.Time) error {
	return sc.conn.SetDeadline(t)
}

// SetReadDeadline sets the read deadline.
func (sc *SecureTCPConn) SetReadDeadline(t time.Time) error {
	return sc.conn.SetReadDeadline(t)
}

// SetWriteDeadline sets the write deadline.
func (sc *SecureTCPConn) SetWriteDeadline(t time.Time) error {
	return sc.conn.SetWriteDeadline(t)
}

// ReadMessage reads a framed message, decrypts it, and unmarshals the protobuf.
func (sc *SecureTCPConn) ReadMessage(timeout time.Duration) (*pb.RendezvousMessage, error) {
	if timeout > 0 {
		if err := sc.conn.SetReadDeadline(time.Now().Add(timeout)); err != nil {
			return nil, fmt.Errorf("secure: set deadline: %w", err)
		}
		defer sc.conn.SetReadDeadline(time.Time{})
	}

	// Read the framed ciphertext
	ciphertext, err := codec.ReadRawBytes(sc.conn, 0) // deadline already set above
	if err != nil {
		return nil, err
	}

	if len(ciphertext) == 0 {
		// Apps send it as it is and don't count it (Encrypt::dec in hbb_common)
		return nil, codec.ErrEmptyFrame
	}

	plaintext, err := sc.Open(ciphertext)
	if err != nil {
		return nil, err
	}

	// Unmarshal protobuf
	msg := &pb.RendezvousMessage{}
	if err := proto.Unmarshal(plaintext, msg); err != nil {
		return nil, fmt.Errorf("secure: unmarshal: %w", err)
	}
	return msg, nil
}

// WriteMessage marshals a protobuf, encrypts it, and writes a framed message.
func (sc *SecureTCPConn) WriteMessage(msg *pb.RendezvousMessage) error {
	data, err := proto.Marshal(msg)
	if err != nil {
		return fmt.Errorf("secure: marshal: %w", err)
	}

	return codec.WriteRawBytes(sc.conn, sc.Seal(data))
}

// ReadRawDecrypted reads a framed encrypted message and decrypts it to raw bytes.
// Useful for relay scenarios where we decrypt, then re-encrypt for another connection.
func (sc *SecureTCPConn) ReadRawDecrypted(timeout time.Duration) ([]byte, error) {
	if timeout > 0 {
		if err := sc.conn.SetReadDeadline(time.Now().Add(timeout)); err != nil {
			return nil, fmt.Errorf("secure: set deadline: %w", err)
		}
		defer sc.conn.SetReadDeadline(time.Time{})
	}

	ciphertext, err := codec.ReadRawBytes(sc.conn, 0)
	if err != nil {
		return nil, err
	}

	return sc.Open(ciphertext)
}

// WriteRawEncrypted encrypts raw bytes and writes a framed message.
// Useful for relay scenarios where we received decrypted data from another connection.
func (sc *SecureTCPConn) WriteRawEncrypted(data []byte) error {
	return codec.WriteRawBytes(sc.conn, sc.Seal(data))
}

// HandshakeResult holds the outcome of the TCP security handshake.
type HandshakeResult struct {
	// Secure is true if encryption was negotiated.
	Secure bool

	// SecureConn is set when Secure is true — use for encrypted I/O.
	SecureConn *SecureTCPConn

	// FirstMsg is set when Secure is false — the first (unencrypted) message
	// already read from the client (old client that doesn't do key exchange).
	FirstMsg *pb.RendezvousMessage
}

// NegotiateSecureTCP performs the secure TCP handshake on a newly accepted
// signal connection.
//
// Flow:
//  1. Send server's Curve25519 public key as KeyExchange
//  2. Read the client's first response
//  3. If KeyExchange → complete handshake, return SecureConn
//  4. If other message → old client, return that message for direct handling
//
// The edPriv parameter is the server's Ed25519 private key (64 bytes); it
// signs a Curve25519 key made for this connection.
func NegotiateSecureTCP(conn net.Conn, edPriv ed25519.PrivateKey) (*HandshakeResult, error) {
	curvePub, curvePriv, kem, err := connectionKeys()
	if err != nil {
		return nil, err
	}
	return negotiateSecureTCP(conn, edPriv, curvePub, curvePriv, kxWireLatest, kem)
}

// NegotiateSecureWS runs the exchange of NegotiateSecureTCP on a WebSocket
// whose app asked for it, and seals the connection from then on. It has to be
// done within limit. The app asked, so its first message has to be its
// KeyExchange, of version 2: every app that asks knows it.
func NegotiateSecureWS(ws *codec.WSConn, edPriv ed25519.PrivateKey, limit time.Duration) error {
	curvePub, curvePriv, kem, err := connectionKeys()
	if err != nil {
		return err
	}
	opening, done := ws.Opening(limit)
	defer done()
	cipher, first, err := exchangeKeys(opening, ws.RemoteAddr(), edPriv, curvePub, curvePriv, kxWireLatest, kem)
	if err != nil {
		return err
	}
	if cipher == nil {
		return fmt.Errorf("secure: the client asked for the key exchange and sent %T", first.GetUnion())
	}
	if cipher.version != KxVersion2 {
		return fmt.Errorf("secure: key exchange version %d on a WebSocket, which takes %d", cipher.version, KxVersion2)
	}
	ws.SetCipher(cipher)
	log.Printf("[signal] Secure WebSocket established with %s (key exchange version %d)", ws.RemoteAddr(), cipher.version)
	return nil
}

// connectionKeys makes the key pairs of one connection.
func connectionKeys() (curvePub, curvePriv [32]byte, kem *hybrid.PrivateKey, err error) {
	if curvePub, curvePriv, err = GenerateEphemeralX25519(); err == nil {
		kem, err = hybrid.GenerateKey()
	}
	if err != nil {
		err = fmt.Errorf("secure: generate connection key: %w", err)
	}
	return curvePub, curvePriv, kem, err
}

// messages is a connection before its key exchange: whole messages, in the
// frames of TCP or of a WebSocket.
type messages interface {
	ReadMessage() (*pb.RendezvousMessage, error)
	WriteMessage(*pb.RendezvousMessage) error
}

type tcpMessages struct{ net.Conn }

func (c tcpMessages) ReadMessage() (*pb.RendezvousMessage, error) {
	return codec.ReadRawProto(c.Conn, 30*time.Second)
}

func (c tcpMessages) WriteMessage(msg *pb.RendezvousMessage) error {
	return codec.WriteRawProto(c.Conn, msg)
}

// negotiateSecureTCP is NegotiateSecureTCP with the connection's ephemeral
// key pairs and the advertised version given, so tests can replay fixed
// handshakes and play a server from before versions. Without kem it doesn't
// offer version 2.
func negotiateSecureTCP(conn net.Conn, edPriv ed25519.PrivateKey, curvePub, curvePriv [32]byte, advertised uint32, kem *hybrid.PrivateKey) (*HandshakeResult, error) {
	cipher, first, err := exchangeKeys(tcpMessages{conn}, conn.RemoteAddr().String(), edPriv, curvePub, curvePriv, advertised, kem)
	if err != nil {
		return nil, err
	}
	if cipher == nil {
		// Step 4: Not a KeyExchange — old client, return the message for direct handling
		log.Printf("[signal] Non-secure TCP from %s (old client, no KeyExchange; got %T)", conn.RemoteAddr(), first.GetUnion())
		return &HandshakeResult{FirstMsg: first}, nil
	}
	log.Printf("[signal] Secure TCP established with %s (key exchange version %d)", conn.RemoteAddr(), cipher.version)
	return &HandshakeResult{Secure: true, SecureConn: &SecureTCPConn{conn: conn, Cipher: cipher}}, nil
}

// exchangeKeys sends the server's KeyExchange and reads the client's answer.
// It returns the keys, or the client's message when that is no KeyExchange.
func exchangeKeys(conn messages, remote string, edPriv ed25519.PrivateKey, curvePub, curvePriv [32]byte, advertised uint32, kem *hybrid.PrivateKey) (*Cipher, *pb.RendezvousMessage, error) {
	// Step 1: Send Ed25519-signed Curve25519 public key as KeyExchange.
	// RustDesk clients expect libsodium crypto_sign combined format:
	// [64-byte Ed25519 signature][32-byte Curve25519 pubkey] = 96 bytes.
	keMsg, sentPub, err := serverKeyExchange(edPriv, curvePub, advertised, kem)
	if err != nil {
		return nil, nil, err
	}
	if err := conn.WriteMessage(keMsg); err != nil {
		return nil, nil, fmt.Errorf("secure: send KeyExchange: %w", err)
	}
	log.Printf("[signal] Sent signed KeyExchange to %s (version %d)", remote, advertised)

	// Step 2: Read client's first response (30s timeout)
	resp, err := conn.ReadMessage()
	if err != nil {
		// A silent peer here means it never completed our KeyExchange. Log the
		// transport detail so a systematic handshake failure (every new client,
		// zero "secure established") is distinguishable from ordinary churn.
		return nil, nil, fmt.Errorf("secure: read client response: %w", err)
	}

	// Step 3: Check if it's a KeyExchange
	if ke := resp.GetKeyExchange(); ke != nil {
		// New client completing secure handshake
		keys := ke.GetKeys()
		log.Printf("[signal] client KeyExchange from %s: keys=%d version=%d signedParams=%d kem=%d bytes",
			remote, len(keys), ke.GetVersion(), len(ke.GetSignedParams()), len(ke.GetNdKemCt()))
		if ct := ke.GetNdKemCt(); len(ct) > 0 {
			if kem == nil || len(keys) > 0 || ke.GetVersion() != 0 || len(ke.GetSignedParams()) > 0 {
				return nil, nil, fmt.Errorf("secure: client mixes key exchange version 2 with another, or it was not offered")
			}
			secret, err := kem.Decapsulate(ct)
			if err != nil {
				return nil, nil, fmt.Errorf("secure: %w", err)
			}
			sendKey, recvKey, err := Kx2SessionKeys(secret, false, signedBytes(keMsg.GetKeyExchange().GetSignedParams()), ct)
			if err != nil {
				return nil, nil, fmt.Errorf("secure: %w", err)
			}
			return &Cipher{sendKey: sendKey, recvKey: recvKey, version: KxVersion2}, nil, nil
		}
		if len(keys) < 2 {
			return nil, nil, fmt.Errorf("secure: KeyExchange from client has %d keys (expected ≥2)", len(keys))
		}

		// Client sends: keys[0] = ephemeral Curve25519 public key (32 bytes)
		//               keys[1] = NaCl box-encrypted symmetric key (48 bytes = 32 + 16 MAC)
		clientPubKeyBytes := keys[0]
		encryptedSymKey := keys[1]

		if len(clientPubKeyBytes) != 32 {
			return nil, nil, fmt.Errorf("secure: client public key is %d bytes (expected 32)", len(clientPubKeyBytes))
		}
		if len(encryptedSymKey) != 48 {
			log.Printf("[signal] Warning: encrypted sym key is %d bytes (expected 48)", len(encryptedSymKey))
		}

		var clientPub [32]byte
		copy(clientPub[:], clientPubKeyBytes)

		// A client from before versions sends none, which is 0. More than
		// was offered is a bug or tampering; less than was offered from a
		// client that knows versions is caught by the transcript, since the
		// client derives its keys from the version it put on the wire.
		picked := ke.GetVersion()
		if picked > advertised {
			return nil, nil, fmt.Errorf("secure: client picked key exchange version %d, %d was offered", picked, advertised)
		}

		// Decrypt the symmetric key using NaCl box
		// box.Open(out, box, nonce, senderPublicKey, recipientPrivateKey)
		var zeroNonce [24]byte
		symKeyBytes, ok := box.Open(nil, encryptedSymKey, &zeroNonce, &clientPub, &curvePriv)
		if !ok {
			return nil, nil, fmt.Errorf("secure: failed to decrypt symmetric key from client")
		}
		if len(symKeyBytes) != 32 {
			return nil, nil, fmt.Errorf("secure: symmetric key is %d bytes (expected 32)", len(symKeyBytes))
		}

		var symKey [32]byte
		copy(symKey[:], symKeyBytes)

		sendKey, recvKey, err := SplitSessionKeys(symKey, false, KxTranscript{
			InitiatorPK: clientPubKeyBytes,
			ResponderPK: sentPub[:],
			Advertised:  advertised,
			Picked:      picked,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("secure: %w", err)
		}

		return &Cipher{sendKey: sendKey, recvKey: recvKey, version: picked}, nil, nil
	}
	return nil, resp, nil
}

// serverKeyExchange is the server's first message: its ephemeral key with the
// marker bit set, signed, and the version it speaks with KxParams signed
// beside it. It returns the key as it went out, which is what both sides put
// into the transcript.
//
// At version 0 it is the message of a server from before versions: the key
// without the marker and nothing else.
func serverKeyExchange(edPriv ed25519.PrivateKey, curvePub [32]byte, advertised uint32, kem *hybrid.PrivateKey) (*pb.RendezvousMessage, [32]byte, error) {
	sentPub := curvePub
	if advertised == KxVersion0 {
		return &pb.RendezvousMessage{
			Union: &pb.RendezvousMessage_KeyExchange{
				KeyExchange: &pb.KeyExchange{
					Keys: [][]byte{append(ed25519.Sign(edPriv, sentPub[:]), sentPub[:]...)},
				},
			},
		}, sentPub, nil
	}
	sentPub[31] |= kxMarkerBit
	signedPubKey := make([]byte, 0, ed25519.SignatureSize+32)
	signedPubKey = append(signedPubKey, ed25519.Sign(edPriv, sentPub[:])...) // first 64 bytes: signature
	signedPubKey = append(signedPubKey, sentPub[:]...)                       // last 32 bytes: pubkey

	kxParams := &pb.KxParams{Pk: sentPub[:], Version: advertised}
	if kem != nil {
		kxParams.NdKemPk = kem.PublicKey()
	}
	params, err := proto.Marshal(kxParams)
	if err != nil {
		return nil, sentPub, fmt.Errorf("secure: marshal KxParams: %w", err)
	}
	payload := append(append([]byte{}, KxParamsDomain...), params...)
	signedParams := append(ed25519.Sign(edPriv, payload), payload...)

	return &pb.RendezvousMessage{
		Union: &pb.RendezvousMessage_KeyExchange{
			KeyExchange: &pb.KeyExchange{
				Keys:         [][]byte{signedPubKey},
				Version:      advertised,
				SignedParams: signedParams,
			},
		},
	}, sentPub, nil
}

// GenerateEphemeralX25519 generates a random X25519 keypair for one
// connection.
func GenerateEphemeralX25519() (publicKey, privateKey [32]byte, err error) {
	_, err = io.ReadFull(rand.Reader, privateKey[:])
	if err != nil {
		return
	}
	pub, err := curve25519.X25519(privateKey[:], curve25519.Basepoint)
	if err != nil {
		return
	}
	copy(publicKey[:], pub)
	return
}
