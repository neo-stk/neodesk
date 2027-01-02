package automation

import (
	"net/http"

	"github.com/neo-stk/neodesk/neodesk-server/console/kit"
)

// The three SMTP routes hand the request to the mail service, which
// decides the answer, and write what it asks for: the answer, the audit
// log entry of a save, and the log line of a failure.

// smtp answers GET smtp: the SMTP settings in use, the password masked,
// or {"configured":false}.
func (h *handlers) smtp(w http.ResponseWriter, r *http.Request) {
	h.d.SMTPAnswer(w, r, h.d.Mail.GetSMTPSettings(r.Context()))
}

// saveSMTP answers PUT smtp with the body {host, port, secure, user, pass,
// from, alert_email, tls_verify}. Only the host is required. An empty or
// masked password keeps the stored one.
func (h *handlers) saveSMTP(w http.ResponseWriter, r *http.Request) {
	h.d.SMTPAnswer(w, r, h.d.Mail.PutSMTPSettings(r.Context(), kit.Body(r)))
}

// testSMTP answers POST smtp/test: it connects to the mail server and
// signs in, without sending a mail.
func (h *handlers) testSMTP(w http.ResponseWriter, r *http.Request) {
	h.d.SMTPAnswer(w, r, h.d.Mail.TestSMTPSettings(r.Context()))
}
