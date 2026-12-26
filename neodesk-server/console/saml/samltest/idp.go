// Package samltest is an identity provider for tests: crewjam's own, with
// a fresh key, signing its assertions, so the console's checks run on
// genuine SAML responses.
package samltest

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/xml"
	"html"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"time"

	crewjam "github.com/crewjam/saml"
	"github.com/crewjam/saml/samlsp"
)

// IdP is an identity provider that signs in one person.
type IdP struct {
	IDP *crewjam.IdentityProvider
	// Session is the person it signs in; tests change it.
	Session *crewjam.Session
	// SP is the console as Trust read it; tests change it.
	SP *crewjam.EntityDescriptor
}

func (p *IdP) GetServiceProvider(_ *http.Request, id string) (*crewjam.EntityDescriptor, error) {
	if p.SP == nil || id != p.SP.EntityID {
		return nil, os.ErrNotExist
	}
	return p.SP, nil
}

func (p *IdP) GetSession(_ http.ResponseWriter, _ *http.Request, _ *crewjam.IdpAuthnRequest) *crewjam.Session {
	return p.Session
}

// New returns an identity provider at https://<host>, signing in "ada"
// (uid ada, mail ada@example.com, groups staff and neodesk-admins).
func New(host string) (*IdP, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	meta, _ := url.Parse("https://" + host + "/metadata")
	sso, _ := url.Parse("https://" + host + "/sso")
	p := &IdP{Session: &crewjam.Session{
		ID: "s1", CreateTime: time.Now(), ExpireTime: time.Now().Add(time.Hour), Index: "1",
		NameID: "ada@example.com", UserName: "ada", UserEmail: "ada@example.com", UserCommonName: "Ada Lovelace",
		Groups: []string{"staff", "neodesk-admins"},
	}}
	p.IDP = &crewjam.IdentityProvider{Key: key, Certificate: cert, MetadataURL: *meta, SSOURL: *sso,
		ServiceProviderProvider: p, SessionProvider: p}
	return p, nil
}

// MetadataXML is the identity provider's metadata.
func (p *IdP) MetadataXML() (string, error) {
	b, err := xml.Marshal(p.IDP.Metadata())
	return string(b), err
}

// Trust makes the identity provider know the console by its metadata.
func (p *IdP) Trust(spMetadata []byte) error {
	ed, err := samlsp.ParseMetadata(spMetadata)
	if err != nil {
		return err
	}
	p.SP = ed
	return nil
}

var responseField = regexp.MustCompile(`name="SAMLResponse" value="([^"]+)"`)

// Answer handles the console's request (the address it redirected the
// browser to) and returns the SAMLResponse the identity provider posts
// back, "" when it answered none.
func (p *IdP) Answer(requestURL string) string {
	w := httptest.NewRecorder()
	p.IDP.ServeSSO(w, httptest.NewRequest(http.MethodGet, requestURL, nil))
	m := responseField.FindStringSubmatch(w.Body.String())
	if m == nil {
		return ""
	}
	return html.UnescapeString(m[1])
}
