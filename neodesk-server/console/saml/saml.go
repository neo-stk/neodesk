// Package saml is the console's SAML 2.0 service provider: people sign in
// to the console through an identity provider (Keycloak, Entra ID, Okta,
// ADFS, ...) with the Web Browser SSO profile, HTTP-Redirect for the
// request and HTTP-POST for the response.
//
// The identity provider is set by its metadata, imported from a URL or
// pasted from a file. Every assertion must carry its own valid signature
// by a signing certificate of that metadata; a signed response around an
// unsigned assertion is refused. The response must answer a request this
// browser started (InResponseTo, kept in the session), name this console
// as audience and destination, be inside its validity window, and its
// assertion ID is used once on every instance (the cluster's key-value
// store). The XML signature checks, and the defences against signature
// wrapping, are github.com/crewjam/saml's and goxmldsig's.
//
// The console signs its requests with its own key: an RSA key and a
// self-signed certificate it makes the first time and keeps in
// server_config, which its metadata (GET /api/auth/saml/metadata) shows.
//
// Accounts: the username comes from a configured attribute or the NameID;
// groups from a configured attribute map to roles with the same rule as
// single sign-on with OIDC (auth.ResolveGroupRole). Accounts made by SAML
// have the provider "saml" and no console password.
package saml

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"encoding/xml"
	"errors"
	"fmt"
	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
	"math/big"
	"net/url"
	"strconv"
	"strings"
	"time"

	crewjam "github.com/crewjam/saml"
	"github.com/crewjam/saml/samlsp"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/cluster"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// The keys of server_config.
const (
	KeyEnabled      = "saml.enabled"
	KeyDisplayName  = "saml.display_name"
	KeyButtonIcon   = "saml.button_icon"
	KeyMetadataURL  = "saml.metadata_url"
	KeyMetadataXML  = "saml.metadata_xml"
	KeyAttrUsername = "saml.attr_username"
	KeyAttrEmail    = "saml.attr_email"
	KeyAttrName     = "saml.attr_name"
	KeyAttrGroups   = "saml.attr_groups"
	KeyDefaultRole  = "saml.default_role"
	KeyGroupRoleMap = "saml.group_role_map"
	KeyAllowSignup  = "saml.allow_signup"
	keySPKey        = "saml.sp_key"
	keySPCert       = "saml.sp_cert"
)

// MaxMetadataBytes is the largest metadata document the console reads.
const MaxMetadataBytes = 1_000_000

// RequestLifetime is how long a sign-in may take at the identity provider.
const RequestLifetime = 10 * time.Minute

// Config is the identity provider and how its answers map to accounts.
type Config struct {
	Enabled     bool   `json:"enabled"`
	DisplayName string `json:"display_name"`
	// ButtonIcon is the icon on the sign-in button, a data URL
	// (auth.NormalizeButtonIcon); "" for none.
	ButtonIcon string `json:"button_icon"`
	// MetadataURL is where the metadata was imported from; "" for a file.
	MetadataURL string `json:"metadata_url"`
	// MetadataXML is the identity provider's metadata.
	MetadataXML string `json:"-"`
	// The attributes: AttrUsername "" is the NameID.
	AttrUsername string `json:"attr_username"`
	AttrEmail    string `json:"attr_email"`
	AttrName     string `json:"attr_name"`
	AttrGroups   string `json:"attr_groups"`
	DefaultRole  string `json:"default_role"`
	// GroupRoleMap is "Group=role|Group=role", as for OIDC.
	GroupRoleMap string `json:"group_role_map"`
	// AllowSignup makes an account for a person who has none yet.
	AllowSignup bool `json:"allow_signup"`
}

// Defaults are the attribute names when none is set.
var Defaults = Config{AttrEmail: "email", AttrName: "displayName", AttrGroups: "groups", DefaultRole: auth.RoleViewer}

// Errors with their own answer.
var (
	// ErrNotSetUp: SAML is off or has no metadata.
	ErrNotSetUp = errors.New("saml: not set up")
	// ErrBadMetadata: the metadata is no identity provider's, or names no
	// signing certificate or no sign-in address.
	ErrBadMetadata = errors.New("saml: the metadata is not usable")
	// ErrRejected: the response does not pass (signature, audience, time,
	// request, replay). The routes log the detail.
	ErrRejected = errors.New("saml: the response was not accepted")
	// ErrUnsignedAssertion: the assertion carries no signature of its own.
	ErrUnsignedAssertion = errors.New("saml: the assertion is not signed")
	// ErrNoUsername: the attribute named for the username is missing.
	ErrNoUsername = errors.New("saml: no username in the assertion")
)

// Service reads the settings and runs sign-ins.
type Service struct {
	db  *store.DB
	kv  cluster.KV
	now func() time.Time
}

// New returns a Service. A nil kv keeps the replay cache in the process; a
// nil now is time.Now.
func New(db *store.DB, kv cluster.KV, now func() time.Time) *Service {
	if kv == nil {
		kv = cluster.NewMemKV()
	}
	if now == nil {
		now = time.Now
	}
	return &Service{db: db, kv: kv, now: now}
}

func (s *Service) get(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRow(ctx, `SELECT value FROM server_config WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

func (s *Service) set(ctx context.Context, q interface {
	Exec(context.Context, string, ...any) (sql.Result, error)
}, key, value string) error {
	_, err := q.Exec(ctx, `INSERT INTO server_config (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// Load reads the settings; attribute names and the role that are not set
// are the defaults.
func (s *Service) Load(ctx context.Context) (Config, error) {
	var c Config
	read := func(key string, dst *string) error {
		v, err := s.get(ctx, key)
		*dst = v
		return err
	}
	var enabled, signup string
	for _, f := range []struct {
		key string
		dst *string
	}{
		{KeyEnabled, &enabled}, {KeyDisplayName, &c.DisplayName}, {KeyButtonIcon, &c.ButtonIcon}, {KeyMetadataURL, &c.MetadataURL},
		{KeyMetadataXML, &c.MetadataXML}, {KeyAttrUsername, &c.AttrUsername}, {KeyAttrEmail, &c.AttrEmail},
		{KeyAttrName, &c.AttrName}, {KeyAttrGroups, &c.AttrGroups}, {KeyDefaultRole, &c.DefaultRole},
		{KeyGroupRoleMap, &c.GroupRoleMap}, {KeyAllowSignup, &signup},
	} {
		if err := read(f.key, f.dst); err != nil {
			return Config{}, fmt.Errorf("saml: read %s: %w", f.key, err)
		}
	}
	c.Enabled, c.AllowSignup = enabled == "true", signup == "true"
	if c.AttrEmail == "" {
		c.AttrEmail = Defaults.AttrEmail
	}
	if c.AttrName == "" {
		c.AttrName = Defaults.AttrName
	}
	if c.AttrGroups == "" {
		c.AttrGroups = Defaults.AttrGroups
	}
	if c.DefaultRole == "" {
		c.DefaultRole = Defaults.DefaultRole
	}
	return c, nil
}

// Save writes the settings in one transaction.
func (s *Service) Save(ctx context.Context, c Config) error {
	return s.db.InTx(ctx, func(tx *store.Tx) error {
		for _, kv := range [][2]string{
			{KeyEnabled, strconv.FormatBool(c.Enabled)}, {KeyDisplayName, c.DisplayName}, {KeyButtonIcon, c.ButtonIcon}, {KeyMetadataURL, c.MetadataURL},
			{KeyMetadataXML, c.MetadataXML}, {KeyAttrUsername, c.AttrUsername}, {KeyAttrEmail, c.AttrEmail},
			{KeyAttrName, c.AttrName}, {KeyAttrGroups, c.AttrGroups}, {KeyDefaultRole, c.DefaultRole},
			{KeyGroupRoleMap, c.GroupRoleMap}, {KeyAllowSignup, strconv.FormatBool(c.AllowSignup)},
		} {
			if err := s.set(ctx, tx, kv[0], kv[1]); err != nil {
				return fmt.Errorf("saml: store %s: %w", kv[0], err)
			}
		}
		return nil
	})
}

// IdP is what the console shows of the imported metadata.
type IdP struct {
	EntityID string `json:"entity_id"`
	SSOURL   string `json:"sso_url"`
	// Certificates are the signing certificates' subjects and ends.
	Certificates []Certificate `json:"certificates"`
}

// Certificate is a signing certificate of the identity provider.
type Certificate struct {
	Subject  string     `json:"subject"`
	NotAfter httpx.Time `json:"not_after"`
}

// ParseMetadata checks the metadata of an identity provider: valid XML
// that survives a round trip, an IDPSSODescriptor with an HTTP-Redirect
// sign-in address and at least one signing certificate.
func ParseMetadata(data []byte) (*crewjam.EntityDescriptor, IdP, error) {
	if len(data) == 0 || len(data) > MaxMetadataBytes {
		return nil, IdP{}, fmt.Errorf("%w: empty or larger than %s", ErrBadMetadata, humanize.System(time.UTC).Bytes(MaxMetadataBytes))
	}
	ed, err := samlsp.ParseMetadata(data)
	if err != nil {
		return nil, IdP{}, fmt.Errorf("%w: %v", ErrBadMetadata, err)
	}
	info := IdP{EntityID: ed.EntityID}
	if len(ed.IDPSSODescriptors) == 0 {
		return nil, IdP{}, fmt.Errorf("%w: no identity provider in it", ErrBadMetadata)
	}
	for _, d := range ed.IDPSSODescriptors {
		for _, sso := range d.SingleSignOnServices {
			if sso.Binding == crewjam.HTTPRedirectBinding && info.SSOURL == "" {
				info.SSOURL = sso.Location
			}
		}
		for _, kd := range d.KeyDescriptors {
			if kd.Use != "" && kd.Use != "signing" {
				continue
			}
			for _, c := range kd.KeyInfo.X509Data.X509Certificates {
				cert, err := parseCert(c.Data)
				if err != nil {
					return nil, IdP{}, fmt.Errorf("%w: a signing certificate does not parse: %v", ErrBadMetadata, err)
				}
				info.Certificates = append(info.Certificates, Certificate{Subject: cert.Subject.String(), NotAfter: httpx.TimeOf(cert.NotAfter.UTC())})
			}
		}
	}
	if info.SSOURL == "" {
		return nil, IdP{}, fmt.Errorf("%w: no HTTP-Redirect sign-in address", ErrBadMetadata)
	}
	if u, err := url.Parse(info.SSOURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, IdP{}, fmt.Errorf("%w: the sign-in address is not a web address", ErrBadMetadata)
	}
	if len(info.Certificates) == 0 {
		return nil, IdP{}, fmt.Errorf("%w: no signing certificate", ErrBadMetadata)
	}
	return ed, info, nil
}

func parseCert(b64 string) (*x509.Certificate, error) {
	clean := strings.Map(func(r rune) rune {
		if r == ' ' || r == '\n' || r == '\r' || r == '\t' {
			return -1
		}
		return r
	}, b64)
	der, err := decodeBase64(clean)
	if err != nil {
		return nil, err
	}
	return x509.ParseCertificate(der)
}

// spKeys returns the console's own key and certificate, made the first
// time.
func (s *Service) spKeys(ctx context.Context) (*rsa.PrivateKey, *x509.Certificate, error) {
	keyPEM, err := s.get(ctx, keySPKey)
	if err != nil {
		return nil, nil, err
	}
	certPEM, err := s.get(ctx, keySPCert)
	if err != nil {
		return nil, nil, err
	}
	if keyPEM == "" || certPEM == "" {
		if err := s.makeSPKeys(ctx); err != nil {
			return nil, nil, err
		}
		if keyPEM, err = s.get(ctx, keySPKey); err != nil {
			return nil, nil, err
		}
		if certPEM, err = s.get(ctx, keySPCert); err != nil {
			return nil, nil, err
		}
	}
	kb, _ := pem.Decode([]byte(keyPEM))
	cb, _ := pem.Decode([]byte(certPEM))
	if kb == nil || cb == nil {
		return nil, nil, errors.New("saml: the stored key or certificate does not parse")
	}
	key, err := x509.ParsePKCS1PrivateKey(kb.Bytes)
	if err != nil {
		return nil, nil, err
	}
	cert, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return nil, nil, err
	}
	return key, cert, nil
}

// makeSPKeys makes the key and certificate. Of two instances that make
// them at once, the first stored pair stays.
func (s *Service) makeSPKeys(ctx context.Context) error {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	if err != nil {
		return err
	}
	now := s.now()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "NeoDesk SAML service provider"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.AddDate(20, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return s.db.InTx(ctx, func(tx *store.Tx) error {
		for _, kv := range [][2]string{{keySPKey, string(keyPEM)}, {keySPCert, string(certPEM)}} {
			if _, err := tx.Exec(ctx, `INSERT INTO server_config (key, value) VALUES (?, ?) ON CONFLICT (key) DO NOTHING`, kv[0], kv[1]); err != nil {
				return err
			}
		}
		return nil
	})
}

// Addresses are the console's own SAML addresses for a console at base.
type Addresses struct {
	EntityID string `json:"entity_id"`
	ACSURL   string `json:"acs_url"`
	Metadata string `json:"metadata_url"`
}

// AddressesAt returns the addresses for a console at base
// (scheme://host[:port], no trailing slash). The entity ID is the
// metadata's address.
func AddressesAt(base string) Addresses {
	base = strings.TrimRight(base, "/")
	return Addresses{EntityID: base + "/api/auth/saml/metadata", ACSURL: base + "/api/auth/saml/acs", Metadata: base + "/api/auth/saml/metadata"}
}

// provider is the service provider for a console at base, with the
// identity provider of the settings (or none for the metadata alone).
func (s *Service) provider(ctx context.Context, base string, c Config) (*crewjam.ServiceProvider, error) {
	key, cert, err := s.spKeys(ctx)
	if err != nil {
		return nil, err
	}
	a := AddressesAt(base)
	metaURL, _ := url.Parse(a.Metadata)
	acsURL, _ := url.Parse(a.ACSURL)
	sp := &crewjam.ServiceProvider{
		EntityID:          a.EntityID,
		Key:               key,
		Certificate:       cert,
		MetadataURL:       *metaURL,
		AcsURL:            *acsURL,
		AllowIDPInitiated: false,
		SignatureMethod:   "http://www.w3.org/2001/04/xmldsig-more#rsa-sha256",
		AuthnNameIDFormat: crewjam.UnspecifiedNameIDFormat,
		ReplayCache:       replayCache{kv: s.kv},
		Clock:             nil,
	}
	if c.MetadataXML != "" {
		ed, _, err := ParseMetadata([]byte(c.MetadataXML))
		if err != nil {
			return nil, err
		}
		sp.IDPMetadata = ed
	}
	return sp, nil
}

// Metadata returns the console's metadata for a console at base.
func (s *Service) Metadata(ctx context.Context, base string) ([]byte, error) {
	c, err := s.Load(ctx)
	if err != nil {
		return nil, err
	}
	c.MetadataXML = ""
	sp, err := s.provider(ctx, base, c)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	buf.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	doc := sp.Metadata()
	out, err := xml.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	buf.Write(out)
	return buf.Bytes(), nil
}

// Request is a sign-in the console started: the request's ID, which the
// response must answer, and when it was made.
type Request struct {
	ID string `json:"id"`
	// Purpose is "signin" or "test".
	Purpose string `json:"purpose"`
	// Return is where the browser goes afterwards.
	Return string `json:"return,omitempty"`
	At     int64  `json:"at"`
}

// Begin returns the address that sends the browser to the identity
// provider with a signed request, and the request to keep in the session.
func (s *Service) Begin(ctx context.Context, base, purpose, returnTo string) (*url.URL, Request, error) {
	c, err := s.Load(ctx)
	if err != nil {
		return nil, Request{}, err
	}
	if c.MetadataXML == "" || (!c.Enabled && purpose != "test") {
		return nil, Request{}, ErrNotSetUp
	}
	sp, err := s.provider(ctx, base, c)
	if err != nil {
		return nil, Request{}, err
	}
	req, err := sp.MakeAuthenticationRequest(sp.GetSSOBindingLocation(crewjam.HTTPRedirectBinding), crewjam.HTTPRedirectBinding, crewjam.HTTPPostBinding)
	if err != nil {
		return nil, Request{}, err
	}
	to, err := req.Redirect("", sp)
	if err != nil {
		return nil, Request{}, err
	}
	return to, Request{ID: req.ID, Purpose: purpose, Return: returnTo, At: s.now().UnixMilli()}, nil
}

// Identity is what a checked assertion says about the person.
type Identity struct {
	NameID      string              `json:"name_id"`
	Username    string              `json:"username"`
	Email       string              `json:"email"`
	DisplayName string              `json:"display_name"`
	Groups      []string            `json:"groups"`
	Role        string              `json:"role"`
	RoleFromMap bool                `json:"role_from_map"`
	Attributes  map[string][]string `json:"attributes"`
	Issuer      string              `json:"issuer"`

	// Person is the identity provider's own id of the person, for good: a
	// persistent NameID, which stays when the name and the address change.
	// It is "" for a NameID of another format.
	Person string `json:"-"`
}

// Link is the person at the identity provider. console is the console's
// address as it is set, "" when it isn't: the provider makes a persistent
// NameID for the two of them. The address of a request doesn't count, as a
// console can be open at several.
func (id *Identity) Link(console string) db.SignOnLink {
	return db.SignOnLink{Provider: "saml " + id.Issuer + " " + console, Subject: id.Person}
}

// Finish checks the identity provider's response (the POST to the ACS
// address) against the request the session kept, and returns who signed
// in. The request must be the one the response answers and not older
// than RequestLifetime.
func (s *Service) Finish(ctx context.Context, base string, form url.Values, kept Request) (*Identity, error) {
	c, err := s.Load(ctx)
	if err != nil {
		return nil, err
	}
	if c.MetadataXML == "" || (!c.Enabled && kept.Purpose != "test") {
		return nil, ErrNotSetUp
	}
	if kept.ID == "" || s.now().UnixMilli()-kept.At > RequestLifetime.Milliseconds() {
		return nil, fmt.Errorf("%w: no sign-in was started in this browser, or it took too long", ErrRejected)
	}
	sp, err := s.provider(ctx, base, c)
	if err != nil {
		return nil, err
	}
	raw, err := decodeBase64(form.Get("SAMLResponse"))
	if err != nil || len(raw) == 0 {
		return nil, fmt.Errorf("%w: no SAMLResponse", ErrRejected)
	}
	acs, _ := url.Parse(AddressesAt(base).ACSURL)
	assertion, err := sp.ParseXMLResponse(raw, []string{kept.ID}, *acs)
	if err != nil {
		var ire *crewjam.InvalidResponseError
		if errors.As(err, &ire) && ire.PrivateErr != nil {
			return nil, fmt.Errorf("%w: %v", ErrRejected, ire.PrivateErr)
		}
		return nil, fmt.Errorf("%w: %v", ErrRejected, err)
	}
	if assertion.Signature == nil {
		return nil, ErrUnsignedAssertion
	}
	id, err := identityOf(assertion, c)
	if err != nil {
		return id, err
	}
	if s := assertion.Subject; s != nil && s.NameID != nil && s.NameID.Format == string(crewjam.PersistentNameIDFormat) {
		id.Person = id.NameID
	}
	return id, nil
}

// identityOf maps an assertion with the settings.
func identityOf(a *crewjam.Assertion, c Config) (*Identity, error) {
	id := &Identity{Attributes: map[string][]string{}, Issuer: a.Issuer.Value}
	if a.Subject != nil && a.Subject.NameID != nil {
		id.NameID = strings.TrimSpace(a.Subject.NameID.Value)
	}
	for _, st := range a.AttributeStatements {
		for _, attr := range st.Attributes {
			name := attr.Name
			for _, v := range attr.Values {
				id.Attributes[name] = append(id.Attributes[name], v.Value)
			}
			if attr.FriendlyName != "" && attr.FriendlyName != name {
				for _, v := range attr.Values {
					id.Attributes[attr.FriendlyName] = append(id.Attributes[attr.FriendlyName], v.Value)
				}
			}
		}
	}
	first := func(name string) string {
		for _, v := range id.Attributes[name] {
			if v = strings.TrimSpace(v); v != "" {
				return v
			}
		}
		return ""
	}
	if c.AttrUsername == "" {
		id.Username = id.NameID
	} else {
		id.Username = first(c.AttrUsername)
	}
	id.Username = strings.ToLower(strings.TrimSpace(id.Username))
	id.Email = first(c.AttrEmail)
	id.DisplayName = first(c.AttrName)
	for _, g := range id.Attributes[c.AttrGroups] {
		if g = strings.TrimSpace(g); g != "" {
			id.Groups = append(id.Groups, g)
		}
	}
	id.Role, id.RoleFromMap = auth.ResolveGroupRole(c.GroupRoleMap, c.DefaultRole, id.Groups)
	if id.Username == "" {
		return id, ErrNoUsername
	}
	return id, nil
}

// replayCache keeps the IDs of accepted assertions in the cluster's
// key-value store, so an assertion signs in once on every instance.
type replayCache struct{ kv cluster.KV }

func (r replayCache) Consume(assertionID string, expiresAt time.Time) error {
	ttl := time.Until(expiresAt)
	if ttl < time.Minute {
		ttl = time.Minute
	}
	_, set, err := r.kv.SetNX(context.Background(), "saml-assertion:"+assertionID, "1", ttl)
	if err != nil {
		return err
	}
	if !set {
		return crewjam.ErrAssertionReplayed
	}
	return nil
}

// TestWindow is how long a working test lets its administrator turn
// password sign-in off (A286).
const TestWindow = 30 * time.Minute

// TestResult is what the settings page shows of an administrator's test.
type TestResult struct {
	OK    bool            `json:"ok"`
	Error string          `json:"error,omitempty"`
	At    httpx.MilliTime `json:"at"`
	Who   *Identity       `json:"identity,omitempty"`
}

func testKey(userID int64) string   { return "saml-test:" + strconv.FormatInt(userID, 10) }
func testOKKey(userID int64) string { return "saml-test-ok:" + strconv.FormatInt(userID, 10) }

// KeepTest keeps the result of an administrator's test for an hour, and
// notes a working one for TestWindow.
func (s *Service) KeepTest(ctx context.Context, userID int64, id *Identity, failure error) error {
	if userID == 0 {
		return nil
	}
	res := TestResult{OK: failure == nil, At: httpx.MilliTime(s.now().UnixMilli()), Who: id}
	if failure != nil {
		res.Error = failure.Error()
	}
	raw, err := json.Marshal(res)
	if err != nil {
		return err
	}
	if err := s.kv.Set(ctx, testKey(userID), string(raw), time.Hour); err != nil {
		return err
	}
	if failure == nil {
		return s.kv.Set(ctx, testOKKey(userID), strconv.FormatInt(int64(res.At), 10), TestWindow)
	}
	return nil
}

// LastTest returns the administrator's last test, nil for none.
func (s *Service) LastTest(ctx context.Context, userID int64) (*TestResult, error) {
	raw, ok, err := s.kv.Get(ctx, testKey(userID))
	if err != nil || !ok {
		return nil, err
	}
	var res TestResult
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		return nil, nil
	}
	return &res, nil
}

// TestWorked reports whether the administrator's test worked in the last
// TestWindow.
func (s *Service) TestWorked(ctx context.Context, userID int64) (bool, error) {
	_, ok, err := s.kv.Get(ctx, testOKKey(userID))
	return ok, err
}
