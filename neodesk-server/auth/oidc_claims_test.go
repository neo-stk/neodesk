package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
)

// oidcIssuer is the issuer the test provider's ID tokens name.
const oidcIssuer = "https://idp.example.com"

// exchangeClaims runs a panel sign-in against a token endpoint whose ID
// token carries claims. The members nonce, iss and aud are filled with the
// right values unless claims names them itself (nil leaves one out).
func exchangeClaims(t *testing.T, claims map[string]any) (*OIDCResult, error) {
	t.Helper()
	return exchangeClaimsWithUserInfo(t, claims, "")
}

// exchangeClaimsWithUserInfo is exchangeClaims for a provider whose
// userinfo endpoint answers userinfo; "" is a provider without one.
func exchangeClaimsWithUserInfo(t *testing.T, claims map[string]any, userinfo string) (*OIDCResult, error) {
	t.Helper()
	var idToken string
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/userinfo" {
			_, _ = w.Write([]byte(userinfo))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "access-token", "id_token": idToken})
	}))
	t.Cleanup(tokenSrv.Close)
	cfg := &OIDCConfig{
		Enabled:          true,
		ClientID:         "console",
		IssuerURL:        oidcIssuer,
		RedirectURL:      "http://localhost/callback",
		AuthorizationURL: "https://idp.example.com/authorize",
		TokenURL:         tokenSrv.URL + "/token",
	}
	if userinfo != "" {
		cfg.UserinfoURL = tokenSrv.URL + "/userinfo"
	}
	p := newTestOIDCProvider(t, cfg)
	authURL, state, err := p.BuildAuthURL("/")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	full := map[string]any{"nonce": parsed.Query().Get("nonce"), "iss": oidcIssuer, "aud": "console"}
	for k, v := range claims {
		if v == nil {
			delete(full, k)
			continue
		}
		full[k] = v
	}
	payload, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	idToken = "eyJhbGciOiJSUzI1NiJ9." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
	return p.ExchangeCode(context.Background(), "code", state)
}

// testIDToken is an unsigned ID token with the claims and the nonce of the
// sign-in that authURL starts.
func testIDToken(t *testing.T, authURL string, claims map[string]interface{}) string {
	t.Helper()
	parsed, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	claims["nonce"] = parsed.Query().Get("nonce")
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	return "eyJhbGciOiJSUzI1NiJ9." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
}

// The part of an e-mail address before the @ is a user name only when the
// provider says the address is verified (RV116).
func TestExchangeCodeEmailPrefixNeedsAVerifiedAddress(t *testing.T) {
	for _, tc := range []struct {
		name   string
		claims map[string]any
		want   string
	}{
		{"unverified", map[string]any{"email": "admin@attacker.example", "sub": "idp-42"}, "idp-42"},
		{"verified false", map[string]any{"email": "admin@attacker.example", "email_verified": false, "sub": "idp-42"}, "idp-42"},
		{"verified as text false", map[string]any{"email": "admin@attacker.example", "email_verified": "false", "sub": "idp-42"}, "idp-42"},
		{"verified", map[string]any{"email": "alice@corp.example", "email_verified": true, "sub": "idp-42"}, "alice"},
		{"verified as text", map[string]any{"email": "alice@corp.example", "email_verified": "true", "sub": "idp-42"}, "alice"},
		{"verified, with spaces", map[string]any{"email": " alice@corp.example ", "email_verified": true, "sub": "idp-42"}, "alice"},
		{"verified, nothing before the @", map[string]any{"email": " @corp.example", "email_verified": true, "sub": "idp-42"}, "idp-42"},
		{"name claim first", map[string]any{"preferred_username": "bob", "email": "alice@corp.example", "email_verified": true}, "bob"},
	} {
		result, err := exchangeClaims(t, tc.claims)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if result.Username != tc.want {
			t.Errorf("%s: user name %q, want %q", tc.name, result.Username, tc.want)
		}
	}
	if result, err := exchangeClaims(t, map[string]any{"email": "admin@attacker.example"}); err == nil {
		t.Errorf("an unverified address and no sub gave the user name %q", result.Username)
	}
}

// A name claim without a name in it counts as missing, and a number keeps
// its digits.
func TestExchangeCodeReadsOnlyNamesFromClaims(t *testing.T) {
	for _, tc := range []struct {
		name  string
		claim any
		want  string
	}{
		{"null", json.RawMessage("null"), "idp-42"},
		{"blank", " ", "idp-42"},
		{"true", true, "idp-42"},
		{"list", []string{"a", "b"}, "idp-42"},
		{"object", map[string]string{"a": "b"}, "idp-42"},
		{"number", 12345678, "12345678"},
		{"number past a double", json.RawMessage("12345678901234567891"), "12345678901234567891"},
		{"number with an exponent", json.RawMessage("1.2345678e7"), "12345678"},
	} {
		result, err := exchangeClaims(t, map[string]any{"preferred_username": tc.claim, "sub": "idp-42"})
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
		} else if result.Username != tc.want {
			t.Errorf("%s: user name %q, want %q", tc.name, result.Username, tc.want)
		}
	}
	if result, err := exchangeClaims(t, map[string]any{"sub": json.RawMessage("null")}); err == nil {
		t.Errorf("claims without a name gave the user name %q", result.Username)
	}
	// A null claim of the userinfo answer leaves the ID token's
	result, err := exchangeClaimsWithUserInfo(t,
		map[string]any{"preferred_username": "alice", "groups": []string{"support"}, "sub": "idp-42"},
		`{"preferred_username":null,"groups":null,"email":"alice@corp.example"}`)
	if err != nil || result.Username != "alice" || result.Email != "alice@corp.example" || !slices.Equal(result.Groups, []string{"support"}) {
		t.Errorf("null claims in the userinfo answer: %+v, %v", result, err)
	}
}

// The ID token's nonce must be the one sent with the sign-in, its audience
// must name the client and its issuer must be the provider's (RV120).
func TestExchangeCodeChecksNonceIssuerAndAudience(t *testing.T) {
	base := map[string]any{"preferred_username": "alice"}
	with := func(k string, v any) map[string]any {
		claims := map[string]any{k: v}
		for key, value := range base {
			claims[key] = value
		}
		return claims
	}
	for _, tc := range []struct {
		name   string
		claims map[string]any
		ok     bool
	}{
		{"all right", base, true},
		{"wrong nonce", with("nonce", "not-the-nonce"), false},
		{"no nonce", with("nonce", nil), false},
		{"foreign issuer", with("iss", "https://attacker.example"), false},
		{"no issuer", with("iss", nil), false},
		{"issuer with a slash", with("iss", oidcIssuer+"/"), true},
		{"foreign audience", with("aud", "someone-else"), false},
		{"no audience", with("aud", nil), false},
		{"audience list", with("aud", []any{"other", "console"}), true},
		{"audience list without the client", with("aud", []any{"other"}), false},
	} {
		result, err := exchangeClaims(t, tc.claims)
		if tc.ok && (err != nil || result.Username != "alice") {
			t.Errorf("%s: %+v, %v", tc.name, result, err)
		}
		if !tc.ok && err == nil {
			t.Errorf("%s: accepted as %q", tc.name, result.Username)
		}
	}
}

// An ID token that cannot be read stops the sign-in.
func TestExchangeCodeRefusesAnUnreadableIDToken(t *testing.T) {
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "a", "id_token": "not-a-jwt"})
	}))
	t.Cleanup(tokenSrv.Close)
	p := newTestOIDCProvider(t, &OIDCConfig{
		Enabled: true, ClientID: "console", RedirectURL: "http://localhost/callback",
		AuthorizationURL: "https://idp.example.com/authorize", TokenURL: tokenSrv.URL + "/token",
	})
	_, state, err := p.BuildAuthURL("/")
	if err != nil {
		t.Fatal(err)
	}
	if result, err := p.ExchangeCode(context.Background(), "code", state); err == nil {
		t.Errorf("accepted: %+v", result)
	}
}

// The issuer of the discovery document counts over the configured URL,
// and "{tenantid}" in it stands for the token's tid.
func TestCheckIDTokenIssuerFromDiscovery(t *testing.T) {
	p := newTestOIDCProvider(t, &OIDCConfig{ClientID: "console", IssuerURL: "https://login.microsoftonline.com/common/v2.0"})
	p.mu.Lock()
	p.discovery = &OIDCDiscoveryResult{Issuer: "https://login.microsoftonline.com/{tenantid}/v2.0"}
	p.mu.Unlock()
	claims := map[string]any{"nonce": "n", "aud": "console", "iss": "https://login.microsoftonline.com/t-1/v2.0", "tid": "t-1"}
	if err := p.checkIDTokenClaims(claims, "n", p.GetConfig()); err != nil {
		t.Errorf("tenant issuer: %v", err)
	}
	claims["tid"] = "t-2"
	if err := p.checkIDTokenClaims(claims, "n", p.GetConfig()); err == nil {
		t.Error("an issuer of another tenant was accepted")
	}
	p.mu.Lock()
	p.discovery = &OIDCDiscoveryResult{Issuer: "https://idp.example.com"}
	p.mu.Unlock()
	claims = map[string]any{"nonce": "n", "aud": "console", "iss": "https://login.microsoftonline.com/common/v2.0"}
	if err := p.checkIDTokenClaims(claims, "n", p.GetConfig()); err == nil {
		t.Error("the configured issuer counted over the discovered one")
	}
}

// A one-time code remembers the state of its sign-in for the exchange.
func TestAuthCodeKeepsTheState(t *testing.T) {
	p := newTestOIDCProvider(t, &OIDCConfig{})
	code, err := p.StoreAuthCodeForState("jwt", "alice", "viewer", "/", "", "state-1")
	if err != nil {
		t.Fatal(err)
	}
	if entry := p.ConsumeAuthCode(code); entry == nil || entry.State != "state-1" || entry.Username != "alice" {
		t.Errorf("entry: %+v", entry)
	}
	plain, err := p.StoreAuthCodeForState("jwt", "bob", "viewer", "/", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if entry := p.ConsumeAuthCode(plain); entry == nil || entry.State != "" {
		t.Errorf("entry without a state: %+v", entry)
	}
}

// A name taken from the address says so, and the address counts as
// verified only when the provider says so of this very address.
func TestExchangeCodeSaysWhatTheAddressIsWorth(t *testing.T) {
	for _, tc := range []struct {
		name               string
		claims             map[string]any
		userinfo           string
		verified, fromAddr bool
	}{
		{"verified, no name", map[string]any{"email": "anna@one.example", "email_verified": true, "sub": "7"}, "", true, true},
		{"verified and a name", map[string]any{"preferred_username": "anna", "email": "anna@one.example", "email_verified": true}, "", true, false},
		{"not verified", map[string]any{"email": "anna@one.example", "sub": "7"}, "", false, false},
		{"another address in the userinfo answer", map[string]any{"email": "anna@one.example", "email_verified": true, "sub": "7"},
			`{"sub":"7","email":"anna@two.example"}`, false, false},
		{"the same one in another case", map[string]any{"email": "anna@one.example", "email_verified": true, "sub": "7"},
			`{"sub":"7","email":"Anna@One.example"}`, true, true},
	} {
		result, err := exchangeClaimsWithUserInfo(t, tc.claims, tc.userinfo)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
		} else if result.EmailVerified != tc.verified || result.NameFromAddress != tc.fromAddr {
			t.Errorf("%s: verified %v, name from the address %v", tc.name, result.EmailVerified, result.NameFromAddress)
		}
	}
	claims := map[string]interface{}{"email": "anna@one.example", "email_verified": true, "contact": "anna@two.example"}
	if addressVerified(claims, "anna@two.example") {
		t.Error("the address of another claim counts as verified")
	}
}

// The userinfo answer is used only for the subject of the ID token.
func TestExchangeCodeComparesTheUserInfoSubject(t *testing.T) {
	claims := map[string]any{"preferred_username": "anna", "email": "anna@one.example", "email_verified": true, "sub": "7"}
	other, err := exchangeClaimsWithUserInfo(t, claims, `{"sub":"8","preferred_username":"bert","email":"bert@one.example","email_verified":true}`)
	if err != nil || other.Username != "anna" || other.Email != "anna@one.example" {
		t.Errorf("answer about another subject: %+v, %v", other, err)
	}
	same, err := exchangeClaimsWithUserInfo(t, claims, `{"sub":"7","email":"anna.berg@one.example","email_verified":true}`)
	if err != nil || same.Email != "anna.berg@one.example" || !same.EmailVerified {
		t.Errorf("answer about the same subject: %+v, %v", same, err)
	}
}

func TestSameAddress(t *testing.T) {
	if !SameAddress(" Änne@One.example ", "änne@one.EXAMPLE") {
		t.Error("case and spaces make another address")
	}
	for _, other := range []string{"\u212Aim@one.example", "kim@two.example", ""} {
		if SameAddress(other, "kim@one.example") {
			t.Errorf("%q counts as the same address", other)
		}
	}
}

// The person of a sign-on is the ID token's subject at this provider, for
// this client. An issuer the provider's name does not say counts with the
// subject.
func TestExchangeCodeNamesThePerson(t *testing.T) {
	const provider = "oidc " + oidcIssuer + " console"
	for name, tc := range map[string]struct {
		claims            map[string]any
		userinfo          string
		provider, subject string
	}{
		"the ID token's":   {map[string]any{"sub": "s1", "preferred_username": "anna"}, `{"sub":"s1","name":"Anna"}`, provider, "s1"},
		"not userinfo's":   {map[string]any{"preferred_username": "anna"}, `{"sub":"s2"}`, "", ""},
		"a trailing slash": {map[string]any{"sub": "s1", "iss": oidcIssuer + "/", "preferred_username": "anna"}, "", provider, "s1"},
	} {
		result, err := exchangeClaimsWithUserInfo(t, tc.claims, tc.userinfo)
		if err != nil {
			t.Errorf("%s: %v", name, err)
		} else if result.Provider != tc.provider || result.Subject != tc.subject {
			t.Errorf("%s: %q %q, want %q %q", name, result.Provider, result.Subject, tc.provider, tc.subject)
		}
	}
	p := &OIDCProvider{discovery: &OIDCDiscoveryResult{Issuer: "https://login.example/{tenantid}/v2.0"}}
	for tenant, want := range map[string]string{"t1": "https://login.example/t1/v2.0 s1", "t2": "https://login.example/t2/v2.0 s1"} {
		provider, subject := p.personOf(map[string]any{"iss": "https://login.example/" + tenant + "/v2.0", "sub": "s1"}, OIDCConfig{ClientID: "console"})
		if provider != "oidc https://login.example/{tenantid}/v2.0 console" || subject != want {
			t.Errorf("tenant %s: %q %q", tenant, provider, subject)
		}
	}
}
