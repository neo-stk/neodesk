package config

import "testing"

// ALLOW_SELF_SIGNED_CERTS is about the console's own calls, not mail: the
// mail server's certificate is still checked.
func TestMailSwitches(t *testing.T) {
	for _, allow := range []string{"true", "false"} {
		cfg, err := load(env(map[string]string{"ALLOW_SELF_SIGNED_CERTS": allow}), machine())
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.SMTPTLSVerify {
			t.Errorf("ALLOW_SELF_SIGNED_CERTS=%s turned the mail server check off", allow)
		}
	}
}
