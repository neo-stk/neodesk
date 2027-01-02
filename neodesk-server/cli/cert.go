package cli

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"flag"
	"fmt"
	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/files"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"time"
)

const certUsage = "Usage: neodesk-server cert --out DIR [--host NAME]... [--days N] [--force]"

// certDays is how long a certificate of "cert" is valid, on every install.
const certDays = 3650

// hostList collects the repeated --host flag.
type hostList []string

func (h *hostList) String() string { return fmt.Sprint(*h) }

func (h *hostList) Set(v string) error {
	*h = append(*h, v)
	return nil
}

// Cert is "cert --out DIR [--host NAME]... [--days N] [--force]": the
// self-signed certificate of an install, for the console's HTTPS and for
// TLS on the signal and relay ports, so neither installer needs OpenSSL
// (DECISIONS A107). It writes DIR/neodesk.crt and DIR/neodesk.key
// (RSA 2048, the key readable by its owner only), valid for the hosts
// given and for localhost and 127.0.0.1, the first host as its common
// name. An existing pair is kept unless --force is given. Exit status: 0
// written, 1 the pair exists or cannot be written, 2 a usage error.
func Cert(args []string, env Env) int {
	fs := flag.NewFlagSet("cert", flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	out := fs.String("out", "", "folder for neodesk.crt and neodesk.key")
	days := fs.Int("days", certDays, "days the certificate is valid")
	force := fs.Bool("force", false, "replace an existing pair")
	var hosts hostList
	fs.Var(&hosts, "host", "a host name or IP address the certificate is for (repeatable)")
	if err := fs.Parse(args); err != nil || *out == "" || *days < 1 || fs.NArg() > 0 {
		fmt.Fprintln(env.Stderr, certUsage)
		return 2
	}
	crt, key := filepath.Join(*out, "neodesk.crt"), filepath.Join(*out, "neodesk.key")
	if !*force {
		for _, p := range []string{crt, key} {
			if _, err := os.Stat(p); err == nil {
				fmt.Fprintf(env.Stderr, "neodesk-server cert: %s exists; --force replaces it\n", p)
				return 1
			}
		}
	}
	certPEM, keyPEM, notAfter, err := selfSigned(hosts, env.Now(), *days)
	if err != nil {
		fmt.Fprintf(env.Stderr, "neodesk-server cert: %v\n", err)
		return 1
	}
	if err := os.MkdirAll(*out, 0o750); err != nil {
		fmt.Fprintf(env.Stderr, "neodesk-server cert: %v\n", err)
		return 1
	}
	if err := files.Replace(key, keyPEM, 0o600); err != nil {
		fmt.Fprintf(env.Stderr, "neodesk-server cert: write %s: %v\n", key, err)
		return 1
	}
	if err := files.Replace(crt, certPEM, 0o644); err != nil {
		fmt.Fprintf(env.Stderr, "neodesk-server cert: write %s: %v\n", crt, err)
		return 1
	}
	fmt.Fprintf(env.Stdout, "wrote %s and %s, valid until %s\n", crt, key, humanize.System(time.UTC).DateTimeZone(notAfter))
	return 0
}

// selfSigned makes the certificate and its key in PEM.
func selfSigned(hosts []string, now time.Time, days int) (certPEM, keyPEM []byte, notAfter time.Time, err error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, nil, time.Time{}, fmt.Errorf("make the key: %w", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, nil, time.Time{}, fmt.Errorf("make the serial number: %w", err)
	}
	all := append(slices.Clone(hosts), "localhost", "127.0.0.1")
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: all[0], Organization: []string{"NeoDesk"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(0, 0, days),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	for _, h := range all {
		if ip := net.ParseIP(h); ip != nil {
			if !slices.ContainsFunc(tmpl.IPAddresses, ip.Equal) {
				tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
			}
		} else if h != "" && !slices.Contains(tmpl.DNSNames, h) {
			tmpl.DNSNames = append(tmpl.DNSNames, h)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, time.Time{}, fmt.Errorf("sign the certificate: %w", err)
	}
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	return certPEM, keyPEM, tmpl.NotAfter, nil
}
