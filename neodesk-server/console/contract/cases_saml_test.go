//go:build contract

package contract_test

import (
	"github.com/neo-stk/neodesk/neodesk-server/console/contract"
)

// samlMetadata is an identity provider's metadata: a signing certificate
// valid until 2125 and an HTTP-Redirect sign-in address.
const samlMetadata = `<EntityDescriptor xmlns="urn:oasis:names:tc:SAML:2.0:metadata" entityID="https://idp.example.com/metadata">` +
	`<IDPSSODescriptor protocolSupportEnumeration="urn:oasis:names:tc:SAML:2.0:protocol">` +
	`<KeyDescriptor use="signing"><KeyInfo xmlns="http://www.w3.org/2000/09/xmldsig#"><X509Data><X509Certificate>MIICrzCCAZegAwIBAgIBATANBgkqhkiG9w0BAQsFADAaMRgwFgYDVQQDEw9pZHAuZXhhbXBsZS5jb20wIBcNMjYwMTAxMDAwMDAwWhgPMjEyNTAxMDEwMDAwMDBaMBoxGDAWBgNVBAMTD2lkcC5leGFtcGxlLmNvbTCCASIwDQYJKoZIhvcNAQEBBQADggEPADCCAQoCggEBAJRigTmmizFcvkEujsiXrEer616ishckYITaTPrqURWF5b8aWqT9VX/Jvg2hHhlE7TLAInIAt9VC26L9aEN81E8kDuHXgHkwwdyoJJqajMSjkNMgyNUQsA+C9n2paF9f5FAEuwZ5ZjCBvbhJ7rvF/6NlQzzyiRcl/oeJYcdHj+rS//YTzLjZFAcjydaB4msKhhuStjmq8Hx936jjX0T2/lIeFMWhz77gDuUnyrMypF75/jiAamd95bO/hN/L5o1oTMO0DdKUlAZ1gDkvji4sqj+YR9eIfoNMaiijAfvGdt9/0D6bzQIWZvsmEn8KNvtc/xt7gwrnYvD+gJBuHXGES4ECAwEAATANBgkqhkiG9w0BAQsFAAOCAQEAMXesW2MVL07/6EuA5nKGNS+8m+JIk71xZiAy181qywHrCZMp5hOSmzi5tYm+TM1jZH7/xFNlg9Y5H4NPdyOk5TrElJjqfnjikLPfZeJZtlI49xKaG5yXrWPRRAFufoSKKuRzuryuKGdNnBmAkm+2+8b7MXP4t/dL+XWjrausctmYcMKCS819iAGHs2KJe6wbEsEdWC0VUrdI6lyT3zdo45BKxthgbchj5b/2Otem7b+8vGwIvT3AN2+gXw3u9EAWLLEhgnXh1zcrBrDcWGQDtMjibuXZXx+OCTTG4gqX+2pxtB2KcweptGDflS/O/Fe+DZwQciW0N9slGoo+7FUQaQ==</X509Certificate></X509Data></KeyInfo></KeyDescriptor>` +
	`<SingleSignOnService Binding="urn:oasis:names:tc:SAML:2.0:bindings:HTTP-Redirect" Location="https://idp.example.com/sso"></SingleSignOnService>` +
	`</IDPSSODescriptor></EntityDescriptor>`

// SAML single sign-on (console/routes/auth/saml.go, Settings › Single
// sign-on in console/routes/settings/saml.go) and the switch that turns
// password sign-in off (A286). These routes came with the Go console;
// their goldens were recorded from Go. A sign-in needs an identity
// provider that signs its answers, which the Go tests have
// (console/saml/samltest); the cases pin what happens without one: SAML
// off, an answer no sign-in was started for, refused settings. The test
// instances have no SAML or OIDC on, so password sign-in cannot be turned
// off there. The settings are put back at the end of each turn.
func init() {
	admins := contract.Roles("server_admin", "admin")
	// Every role that may change the settings puts them back in its turn
	settingsWriters := contract.Roles("server_admin", "super_admin", "admin")
	form := "application/x-www-form-urlencoded"
	contract.Group("saml",
		contract.Case{Name: "status", Path: "/api/auth/saml/status"},
		contract.Case{Name: "status-signed-out", Path: "/api/auth/saml/status", NoSession: true, Roles: admins},
		contract.Case{Name: "login-off", Path: "/api/auth/saml/login", NoSession: true, Roles: admins},
		contract.Case{Name: "test-off", Path: "/api/auth/saml/test"},
		contract.Case{Name: "acs-not-started", Method: "POST", Path: "/api/auth/saml/acs", RawBody: "SAMLResponse=PHg%2B",
			ContentType: form, NoSession: true, Roles: admins},
		contract.Case{Name: "acs-no-response", Method: "POST", Path: "/api/auth/saml/acs", RawBody: "RelayState=x",
			ContentType: form, NoSession: true, Roles: admins},
		contract.Case{Name: "acs-text", Method: "POST", Path: "/api/auth/saml/acs", RawBody: "x", ContentType: "text/plain",
			NoSession: true, Roles: admins},
		contract.Case{Name: "metadata", Path: "/api/auth/saml/metadata", NoSession: true, Roles: admins},

		contract.Case{Name: "settings", Path: "/api/settings/saml"},
		contract.Case{Name: "settings-nothing", Method: "PUT", Path: "/api/settings/saml", Body: map[string]any{}, Roles: admins},
		contract.Case{Name: "settings-on-without-metadata", Method: "PUT", Path: "/api/settings/saml",
			Body: map[string]any{"enabled": true}, Roles: admins},
		contract.Case{Name: "settings-unknown-role", Method: "PUT", Path: "/api/settings/saml",
			Body: map[string]any{"default_role": "wizard"}, Roles: admins},
		contract.Case{Name: "settings-not-a-switch", Method: "PUT", Path: "/api/settings/saml",
			Body: map[string]any{"allow_signup": "yes"}, Roles: admins},
		contract.Case{Name: "settings-bad-metadata", Method: "PUT", Path: "/api/settings/saml",
			Body: map[string]any{"metadata_xml": "<x/>"}, Roles: admins},
		contract.Case{Name: "settings-set", Method: "PUT", Path: "/api/settings/saml", Body: map[string]any{
			"metadata_xml": samlMetadata, "display_name": "Example", "attr_groups": "memberOf",
			"group_role_map": "Helpdesk=operator", "default_role": "viewer", "allow_signup": true}},
		contract.Case{Name: "settings-after-set", Path: "/api/settings/saml", Roles: settingsWriters},
		contract.Case{Name: "settings-back", Method: "PUT", Path: "/api/settings/saml", Body: map[string]any{
			"enabled": false, "metadata_xml": "", "display_name": "", "attr_groups": "groups", "group_role_map": "",
			"default_role": "viewer", "allow_signup": false}, Roles: settingsWriters},
		contract.Case{Name: "test-result", Path: "/api/settings/saml/test"},

		contract.Case{Name: "password-signin", Path: "/api/settings/password-signin"},
		contract.Case{Name: "password-signin-nothing", Method: "PUT", Path: "/api/settings/password-signin",
			Body: map[string]any{}, Roles: admins},
		contract.Case{Name: "password-signin-not-a-switch", Method: "PUT", Path: "/api/settings/password-signin",
			Body: map[string]any{"off": "yes"}, Roles: admins},
		contract.Case{Name: "password-signin-off-refused", Method: "PUT", Path: "/api/settings/password-signin",
			Body: map[string]any{"off": true}},
		contract.Case{Name: "password-signin-on-while-on", Method: "PUT", Path: "/api/settings/password-signin",
			Body: map[string]any{"off": false}},
	)
}
