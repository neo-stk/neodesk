package saml

import (
	"context"
	"crypto/rsa"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/beevik/etree"
	crewjam "github.com/crewjam/saml"
	"github.com/neodeskapp/neodesk/neodesk-server/console/saml/samltest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	dsig "github.com/russellhaering/goxmldsig"
)

const base = "https://console.example.com"

// testIdP signs in "Ada".
type testIdP struct{ *samltest.IdP }

func newIdP(t *testing.T, host string) *testIdP {
	t.Helper()
	p, err := samltest.New(host)
	if err != nil {
		t.Fatal(err)
	}
	p.Session.UserName = "Ada"
	return &testIdP{p}
}

func (ti *testIdP) metadataXML(t *testing.T) string {
	t.Helper()
	text, err := ti.MetadataXML()
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// signIn sends the console's request to the identity provider and
// returns the SAMLResponse it posts back.
func (ti *testIdP) signIn(t *testing.T, to string) string {
	t.Helper()
	response := ti.Answer(to)
	if response == "" {
		t.Fatal("no SAMLResponse from the identity provider")
	}
	return response
}

func setup(t *testing.T, db *store.DB, ti *testIdP) *Service {
	t.Helper()
	ctx := context.Background()
	if _, err := db.Exec(ctx, `CREATE TABLE IF NOT EXISTS server_config (key TEXT PRIMARY KEY, value TEXT)`); err != nil {
		t.Fatal(err)
	}
	s := New(db, nil, nil)
	cfg := Config{Enabled: true, DisplayName: "Test IdP", MetadataXML: ti.metadataXML(t), AttrUsername: "uid",
		AttrEmail: "mail", AttrName: "cn", AttrGroups: "eduPersonAffiliation", DefaultRole: "viewer",
		GroupRoleMap: "neodesk-admins=server_admin|staff=operator"}
	if err := s.Save(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	meta, err := s.Metadata(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	if err = ti.Trust(meta); err != nil {
		t.Fatalf("the console's metadata: %v\n%s", err, meta)
	}
	return s
}

// plain drops the console's encryption key from what the identity
// provider knows of it, so it sends the assertion unencrypted.
func plain(ti *testIdP) {
	for i := range ti.SP.SPSSODescriptors {
		var keep []crewjam.KeyDescriptor
		for _, kd := range ti.SP.SPSSODescriptors[i].KeyDescriptors {
			if kd.Use != "encryption" {
				keep = append(keep, kd)
			}
		}
		ti.SP.SPSSODescriptors[i].KeyDescriptors = keep
	}
}

func form(response string) url.Values { return url.Values{"SAMLResponse": {response}} }

// A sign-in goes to the identity provider with a signed request and comes
// back with a signed assertion, which names the person and maps the
// groups to a role as single sign-on with OIDC does.
func TestSignIn(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		ti := newIdP(t, "idp.example.com")
		s := setup(t, db, ti)
		to, req, err := s.Begin(ctx, base, "signin", "/devices")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(to.String(), "https://idp.example.com/sso?") || to.Query().Get("Signature") == "" {
			t.Fatalf("request address %s", to)
		}
		resp := ti.signIn(t, to.String())
		if raw, _ := base64.StdEncoding.DecodeString(resp); !strings.Contains(string(raw), "EncryptedAssertion") {
			t.Error("the identity provider did not encrypt the assertion to the console's key")
		}
		id, err := s.Finish(ctx, base, form(resp), req)
		if err != nil {
			t.Fatal(err)
		}
		if id.Username != "ada" || id.Email != "ada@example.com" || id.DisplayName != "Ada Lovelace" ||
			id.Role != "server_admin" || !id.RoleFromMap || id.NameID != "ada@example.com" {
			t.Fatalf("identity %+v", id)
		}
	})
}

// What does not pass: an answer used twice, one to another request, a
// request kept too long, another console's audience, an edited assertion,
// a wrapped assertion, another identity provider's signature, and an
// assertion without its own signature.
func TestRejected(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		ti := newIdP(t, "idp.example.com")
		s := setup(t, db, ti)
		// Plain assertions, so the test can edit them: the identity
		// provider is told of no encryption key
		plain(ti)
		fresh := func() (string, Request) {
			t.Helper()
			to, req, err := s.Begin(ctx, base, "signin", "")
			if err != nil {
				t.Fatal(err)
			}
			return ti.signIn(t, to.String()), req
		}
		refused := func(what string, err error) {
			t.Helper()
			if err == nil || !(errors.Is(err, ErrRejected) || errors.Is(err, ErrUnsignedAssertion)) {
				t.Errorf("%s: %v", what, err)
			}
		}

		resp, req := fresh()
		if _, err := s.Finish(ctx, base, form(resp), req); err != nil {
			t.Fatalf("first use: %v", err)
		}
		_, err := s.Finish(ctx, base, form(resp), req)
		refused("replay", err)

		resp, _ = fresh()
		_, other := fresh()
		_, err = s.Finish(ctx, base, form(resp), other)
		refused("another request", err)

		resp, req = fresh()
		req.At = time.Now().Add(-RequestLifetime - time.Minute).UnixMilli()
		_, err = s.Finish(ctx, base, form(resp), req)
		refused("an old request", err)

		_, err = s.Finish(ctx, base, form(resp), Request{})
		refused("no request", err)

		resp, req = fresh()
		_, err = s.Finish(ctx, "https://other.example.com", form(resp), req)
		refused("another console", err)

		edit := func(resp string, change func(string) string) string {
			raw, _ := base64.StdEncoding.DecodeString(resp)
			return base64.StdEncoding.EncodeToString([]byte(change(string(raw))))
		}
		resp, req = fresh()
		_, err = s.Finish(ctx, base, form(edit(resp, func(x string) string { return strings.Replace(x, ">Ada<", ">Eve<", 1) })), req)
		refused("an edited assertion", err)

		// Wrapping: a second, unsigned assertion for another person before
		// the signed one
		resp, req = fresh()
		wrapped := edit(resp, func(x string) string {
			start := strings.Index(x, "<saml:Assertion")
			end := strings.Index(x, "</saml:Assertion>") + len("</saml:Assertion>")
			if start < 0 || end < start {
				t.Fatalf("no assertion in %s", x)
			}
			signed := x[start:end]
			evil := regexp.MustCompile(`<ds:Signature.*?</ds:Signature>`).ReplaceAllString(signed, "")
			evil = strings.Replace(evil, ">Ada<", ">Eve<", 1)
			evil = strings.Replace(evil, `ID="`, `ID="evil`, 1)
			return x[:start] + evil + signed + x[end:]
		})
		id, err := s.Finish(ctx, base, form(wrapped), req)
		if err == nil && id.Username != "ada" {
			t.Errorf("wrapping signed in %q", id.Username)
		}

		// Another identity provider signs with its own key
		other2 := newIdP(t, "idp.example.com")
		other2.SP = ti.SP
		plain(other2)
		to, req2, _ := s.Begin(ctx, base, "signin", "")
		_, err = s.Finish(ctx, base, form(other2.signIn(t, to.String())), req2)
		refused("another key", err)

		// The assertion's own signature taken out
		resp, req = fresh()
		stripped := edit(resp, func(x string) string {
			return regexp.MustCompile(`(?s)<ds:Signature.*?</ds:Signature>`).ReplaceAllString(x, "")
		})
		_, err = s.Finish(ctx, base, form(stripped), req)
		refused("no signature", err)
	})
}

// The metadata of an identity provider must name a sign-in address and a
// signing certificate; the console's own metadata names its addresses.
func TestMetadata(t *testing.T) {
	ti := newIdP(t, "idp.example.com")
	_, info, err := ParseMetadata([]byte(ti.metadataXML(t)))
	if err != nil || info.SSOURL != "https://idp.example.com/sso" || len(info.Certificates) == 0 || info.EntityID != "https://idp.example.com/metadata" {
		t.Fatalf("%+v %v", info, err)
	}
	for _, bad := range []string{"", "<x/>", "not xml", `<EntityDescriptor xmlns="urn:oasis:names:tc:SAML:2.0:metadata" entityID="x"><SPSSODescriptor protocolSupportEnumeration="urn:oasis:names:tc:SAML:2.0:protocol"/></EntityDescriptor>`} {
		if _, _, err := ParseMetadata([]byte(bad)); !errors.Is(err, ErrBadMetadata) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := setup(t, db, ti)
		meta, _ := s.Metadata(context.Background(), base)
		for _, want := range []string{`entityID="https://console.example.com/api/auth/saml/metadata"`, `Location="https://console.example.com/api/auth/saml/acs"`, "X509Certificate"} {
			if !strings.Contains(string(meta), want) {
				t.Errorf("metadata lacks %s", want)
			}
		}
		// The key stays the same across calls
		again, _ := s.Metadata(context.Background(), base)
		cert := regexp.MustCompile(`X509Certificate>([^<]+)<`)
		if a, b := cert.FindStringSubmatch(string(meta)), cert.FindStringSubmatch(string(again)); a == nil || b == nil || a[1] != b[1] {
			t.Error("the console's certificate changed between two calls")
		}
	})
}

// A sign-in needs SAML on, except the administrator's test. One that began
// before SAML went off doesn't end after it.
func TestOffAllowsOnlyTheTest(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		ti := newIdP(t, "idp.example.com")
		s := setup(t, db, ti)
		begun, early, err := s.Begin(ctx, base, "signin", "")
		if err != nil {
			t.Fatal(err)
		}
		c, _ := s.Load(ctx)
		c.Enabled = false
		if err := s.Save(ctx, c); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.Begin(ctx, base, "signin", ""); !errors.Is(err, ErrNotSetUp) {
			t.Fatalf("sign-in while off: %v", err)
		}
		if _, err := s.Finish(ctx, base, form(ti.signIn(t, begun.String())), early); !errors.Is(err, ErrNotSetUp) {
			t.Errorf("a sign-in from before SAML went off: %v", err)
		}
		to, req, err := s.Begin(ctx, base, "test", "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Finish(ctx, base, form(ti.signIn(t, to.String())), req); err != nil {
			t.Fatalf("test while off: %v", err)
		}
	})
}

// A response the identity provider signed around an assertion that has no
// signature of its own is refused: assertions must be signed.
func TestSignedResponseUnsignedAssertion(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		ti := newIdP(t, "idp.example.com")
		s := setup(t, db, ti)
		plain(ti)
		to, req, err := s.Begin(ctx, base, "signin", "")
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := base64.StdEncoding.DecodeString(ti.signIn(t, to.String()))
		doc := etree.NewDocument()
		if err := doc.ReadFromBytes(raw); err != nil {
			t.Fatal(err)
		}
		root := doc.Root()
		for _, el := range root.FindElements("./Signature") {
			root.RemoveChild(el)
		}
		assertion := root.FindElement("./Assertion")
		for _, el := range assertion.FindElements("./Signature") {
			assertion.RemoveChild(el)
		}
		key := ti.IDP.Key.(*rsa.PrivateKey)
		sc := dsig.NewDefaultSigningContext(dsig.TLSCertKeyStore(tls.Certificate{Certificate: [][]byte{ti.IDP.Certificate.Raw}, PrivateKey: key}))
		sc.Canonicalizer = dsig.MakeC14N10ExclusiveCanonicalizerWithPrefixList("")
		if err := sc.SetSignatureMethod(dsig.RSASHA256SignatureMethod); err != nil {
			t.Fatal(err)
		}
		signed, err := sc.SignEnveloped(root)
		if err != nil {
			t.Fatal(err)
		}
		out := etree.NewDocument()
		out.SetRoot(signed)
		b, _ := out.WriteToBytes()
		if _, err := s.Finish(ctx, base, form(base64.StdEncoding.EncodeToString(b)), req); !errors.Is(err, ErrUnsignedAssertion) {
			t.Fatalf("a signed response around an unsigned assertion: %v", err)
		}
	})
}
