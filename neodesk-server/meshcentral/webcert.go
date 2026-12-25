package meshcentral

import (
	"encoding/hex"
	"errors"
	"log"
	"os"
	"slices"
	"sync"
)

// webCertHashes are what agents may send for the TLS web certificate they
// see: none when the gateway knows no certificate, and then any is taken.
type webCertHashes struct {
	mu sync.Mutex
	// path is the certificate's file, "" for one set with SetWebCert.
	path   string
	hashes [][]byte
	// unknown: that no certificate is known is in the log.
	unknown bool
	// failed: the file couldn't be read the last time, which is in the log.
	failed bool
}

// SetWebCert sets the public TLS certificate agents see (PEM or DER): an
// agent that saw another one is refused. False when it holds none.
func (g *Gateway) SetWebCert(certBytes []byte) bool {
	g.webCert.mu.Lock()
	defer g.webCert.mu.Unlock()
	return g.webCert.set(certBytes)
}

// SetWebCertFile sets the file with the public TLS certificate agents see.
// It is read again for every agent that signs in, so a renewed certificate
// counts without a restart.
func (g *Gateway) SetWebCertFile(path string) {
	g.webCert.mu.Lock()
	defer g.webCert.mu.Unlock()
	g.webCert.path = path
	g.webCert.read()
}

// knowsWebCert reports whether an agent may have seen the certificate with
// the hash it sent.
func (g *Gateway) knowsWebCert(hash []byte) bool {
	w := &g.webCert
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.path != "" {
		w.read()
	} else if len(w.hashes) == 0 && !w.unknown {
		w.unknown = true
		log.Printf("[mesh] warning: agents can't be checked for the web certificate they see: set MESH_WEB_CERT_FILE to the certificate your reverse proxy uses")
	}
	return len(w.hashes) == 0 || slices.ContainsFunc(w.hashes, func(h []byte) bool { return bytesEqual(hash, h) })
}

// webCertDigest is the SHA-384 of the certificate agents see, in hex; "" when
// the gateway knows none.
func (g *Gateway) webCertDigest() string {
	w := &g.webCert
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.path != "" {
		w.read()
	}
	if len(w.hashes) == 0 {
		return ""
	}
	return hex.EncodeToString(w.hashes[1])
}

func (w *webCertHashes) set(certBytes []byte) bool {
	key, full := WebCertHash(certBytes), WebCertFullHash(certBytes)
	if key == nil || full == nil {
		return false
	}
	w.hashes = [][]byte{key, full}
	return true
}

// read reads the certificate's file. One that can't be read (a renewal is
// writing it) leaves the certificate read before it.
func (w *webCertHashes) read() {
	var before []byte
	if len(w.hashes) > 0 {
		before = w.hashes[1]
	}
	data, err := os.ReadFile(w.path)
	if err == nil && !w.set(data) {
		err = errors.New("it holds no certificate")
	}
	switch {
	case err == nil:
		if !bytesEqual(before, w.hashes[1]) {
			log.Printf("[mesh] web cert hash loaded from %s", w.path)
		}
	case w.failed:
	case before == nil:
		log.Printf("[mesh] warning: cannot read web cert %s: %v — web hash validation skipped", w.path, err)
	default:
		log.Printf("[mesh] warning: cannot read web cert %s: %v — agents are still checked against the one read before", w.path, err)
	}
	w.failed = err != nil
}
