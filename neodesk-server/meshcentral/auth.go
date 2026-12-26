package meshcentral

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha512"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
)

// AgentCredentials holds the MeshCentral agent-server RSA certificate used
// for binary handshake (separate from public web TLS).
type AgentCredentials struct {
	PrivateKey  *rsa.PrivateKey
	CertDER     []byte // ASN.1 DER certificate for AuthVerify response
	ServerID    string // hex SHA-384 of cert public key (for .msh ServerID=)
	ServerIDBin []byte // 48-byte binary hash
}

// LoadOrCreateAgentCredentials loads the RSA-3072 agent-server credentials,
// or makes new ones when certFile does not exist. Every MeshAgent trusts only
// the key it was set up with, so a file that can't be read is an error and
// stays as it is.
func LoadOrCreateAgentCredentials(certFile string) (*AgentCredentials, error) {
	if certFile != "" {
		cred, err := loadAgentCredentials(certFile)
		if err == nil {
			return cred, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("the MeshAgent key %s can't be read and was left as it is. "+
				"Put it back from a backup, or remove it to make a new one, which every MeshAgent has to be set up with again: %w", certFile, err)
		}
	}
	key, err := rsa.GenerateKey(rand.Reader, 3072)
	if err != nil {
		return nil, fmt.Errorf("mesh: generate rsa key: %w", err)
	}
	if certFile != "" {
		if err := saveAgentKey(certFile, key); err != nil {
			return nil, fmt.Errorf("store the MeshAgent key: %w", err)
		}
	}
	return credentialsFromKey(key)
}

func loadAgentCredentials(path string) (*AgentCredentials, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("mesh: invalid pem")
	}
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		k, err2 := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err2 != nil {
			return nil, fmt.Errorf("mesh: parse key: %w", err)
		}
		rk, ok := k.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("mesh: not rsa private key")
		}
		key = rk
	}
	return credentialsFromKey(key)
}

func credentialsFromKey(key *rsa.PrivateKey) (*AgentCredentials, error) {
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		return nil, err
	}
	tmpl := x509.Certificate{
		SerialNumber:          serial,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}
	certDER, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("mesh: create cert: %w", err)
	}
	cert, err := x509.ParseCertificate(certDER)
	if err != nil {
		return nil, err
	}
	hash, err := keyHash(cert)
	if err != nil {
		return nil, err
	}
	serverIDHex := strings.ToUpper(fmt.Sprintf("%x", hash))
	return &AgentCredentials{
		PrivateKey:  key,
		CertDER:     certDER,
		ServerID:    serverIDHex,
		ServerIDBin: hash,
	}, nil
}

// saveAgentKey writes the key beside path first, so a write that breaks off
// leaves no half file there.
func saveAgentKey(path string, key *rsa.PrivateKey) error {
	dir := filepath.Dir(path)
	if dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	})
	f, err := os.CreateTemp(dir, filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	_, err = f.Write(pemBytes)
	if err = errors.Join(err, f.Sync(), f.Close()); err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

// keyHash is SHA-384 of a certificate's public key as MeshCentral and its
// agents take it (OpenSSL's X509_pubkey_digest): of the key itself, without
// the SPKI structure around it that names its algorithm.
func keyHash(cert *x509.Certificate) ([]byte, error) {
	var spki struct {
		Algorithm pkix.AlgorithmIdentifier
		Key       asn1.BitString
	}
	if _, err := asn1.Unmarshal(cert.RawSubjectPublicKeyInfo, &spki); err != nil {
		return nil, fmt.Errorf("mesh: read public key: %w", err)
	}
	h := sha512.Sum384(spki.Key.RightAlign())
	return h[:], nil
}

// WebCertHash returns SHA-384 (48 bytes) of a TLS certificate's public key (keyHash).
// Accepts PEM (first CERTIFICATE block, e.g. fullchain.pem) or raw DER.
// Returns nil if the input is empty or cannot be parsed as an X.509 certificate.
func WebCertHash(certBytes []byte) []byte {
	cert := webCert(certBytes)
	if cert == nil {
		return nil
	}
	h, err := keyHash(cert)
	if err != nil {
		return nil
	}
	return h
}

// WebCertFullHash is SHA-384 of the whole certificate, which today's agents
// send for the web certificate they see; older ones send WebCertHash.
func WebCertFullHash(certBytes []byte) []byte {
	cert := webCert(certBytes)
	if cert == nil {
		return nil
	}
	h := sha512.Sum384(cert.Raw)
	return h[:]
}

// webCert reads the first certificate of a PEM file, or a DER one; nil for
// anything else.
func webCert(certBytes []byte) *x509.Certificate {
	if len(certBytes) == 0 {
		return nil
	}
	der := certBytes
	rest := certBytes
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type == "CERTIFICATE" && len(block.Bytes) > 0 {
			der = block.Bytes
			break
		}
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil
	}
	return cert
}

// SignServerAuth signs serverHash+agentNonce+serverNonce for the MeshCommand
// AuthVerify answer. The agent checks it over its own nonce, so an answer
// recorded from another connection is worth nothing, and stays silent when
// it doesn't fit.
func (c *AgentCredentials) SignServerAuth(serverHash, agentNonce, serverNonce []byte) ([]byte, error) {
	data := make([]byte, 0, len(serverHash)+len(agentNonce)+len(serverNonce))
	data = append(data, serverHash...)
	data = append(data, agentNonce...)
	data = append(data, serverNonce...)
	sum := sha512.Sum384(data)
	sig, err := rsa.SignPKCS1v15(rand.Reader, c.PrivateKey, crypto.SHA384, sum[:])
	if err != nil {
		return nil, err
	}
	return sig, nil
}

// VerifyAgentSignature verifies agent signature over webHash+serverNonce+agentNonce.
func VerifyAgentSignature(certDER, signature, webHash, serverNonce, agentNonce []byte) (string, error) {
	if len(webHash) != sha384Size || len(serverNonce) != sha384Size || len(agentNonce) != sha384Size {
		return "", errors.New("mesh: invalid nonce/hash length")
	}
	cert, err := x509.ParseCertificate(certDER)
	if err != nil {
		return "", fmt.Errorf("mesh: parse agent cert: %w", err)
	}
	pub, ok := cert.PublicKey.(*rsa.PublicKey)
	if !ok {
		return "", errors.New("mesh: agent cert not rsa")
	}
	data := make([]byte, 0, sha384Size*3)
	data = append(data, webHash...)
	data = append(data, serverNonce...)
	data = append(data, agentNonce...)
	sum := sha512.Sum384(data)
	signature, err = rsaSignature(signature)
	if err != nil {
		return "", err
	}
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA384, sum[:], signature); err != nil {
		return "", fmt.Errorf("mesh: bad signature: %w", err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return "", err
	}
	h := sha512.Sum384(pubDER)
	// MeshCentral nodeid: base64 of hash with + -> @ and / -> $
	nodeID := base64NodeID(h[:])
	return nodeID, nil
}

// rsaSignature is the RSA signature an agent sent: on Linux and macOS the
// bare one, of 2048 or 3072 bits, on Windows in a PKCS #7 message around the
// signed data. The message's data and certificates are not used.
func rsaSignature(sent []byte) ([]byte, error) {
	if len(sent) == 256 || len(sent) == 384 {
		return sent, nil
	}
	bad := errors.New("mesh: the agent's signature is neither RSA nor PKCS #7")
	// ContentInfo: type, [0] SignedData
	message := asn1Children(sent)
	if len(message) != 1 {
		return nil, bad
	}
	info := asn1Children(message[0].Bytes)
	if len(info) != 2 {
		return nil, bad
	}
	content := asn1Children(info[1].Bytes)
	if len(content) != 1 {
		return nil, bad
	}
	// SignedData: ..., the set of signers last
	signed := asn1Children(content[0].Bytes)
	if len(signed) < 4 {
		return nil, bad
	}
	signers := asn1Children(signed[len(signed)-1].Bytes)
	if len(signers) != 1 {
		return nil, bad
	}
	// SignerInfo: version, certificate, digest, algorithm, signature. Signed
	// attributes, [0] before the algorithm, would make it one of the
	// attributes and not of the data; agents send none.
	signer := asn1Children(signers[0].Bytes)
	if len(signer) < 5 || signer[4].Class != asn1.ClassUniversal || signer[4].Tag != asn1.TagOctetString {
		return nil, bad
	}
	return signer[4].Bytes, nil
}

// asn1Children are the values one after another in b, nil when it holds
// anything else.
func asn1Children(b []byte) []asn1.RawValue {
	var out []asn1.RawValue
	for len(b) > 0 {
		var v asn1.RawValue
		rest, err := asn1.Unmarshal(b, &v)
		if err != nil {
			return nil
		}
		out, b = append(out, v), rest
	}
	return out
}

func base64NodeID(hash []byte) string {
	s := encodeBase64(hash)
	s = strings.ReplaceAll(s, "+", "@")
	s = strings.ReplaceAll(s, "/", "$")
	return s
}

func encodeBase64(b []byte) string {
	const enc = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	out := make([]byte, 0, (len(b)+2)/3*4)
	for i := 0; i < len(b); i += 3 {
		var n uint32
		rem := len(b) - i
		if rem >= 3 {
			n = uint32(b[i])<<16 | uint32(b[i+1])<<8 | uint32(b[i+2])
			out = append(out, enc[n>>18&63], enc[n>>12&63], enc[n>>6&63], enc[n&63])
		} else if rem == 2 {
			n = uint32(b[i])<<16 | uint32(b[i+1])<<8
			out = append(out, enc[n>>18&63], enc[n>>12&63], enc[n>>6&63], '=')
		} else {
			n = uint32(b[i]) << 16
			out = append(out, enc[n>>18&63], enc[n>>12&63], '=', '=')
		}
	}
	return string(out)
}

// NodeIDFromCertDER derives MeshCentral nodeid from agent certificate DER.
func NodeIDFromCertDER(certDER []byte) (string, error) {
	cert, err := x509.ParseCertificate(certDER)
	if err != nil {
		return "", err
	}
	pubDER, err := x509.MarshalPKIXPublicKey(cert.PublicKey)
	if err != nil {
		return "", err
	}
	h := sha512.Sum384(pubDER)
	return base64NodeID(h[:]), nil
}
