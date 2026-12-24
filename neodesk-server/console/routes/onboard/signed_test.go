package onboard_test

import (
	"encoding/base64"
	"net/http"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto/signedanswer"
)

// Every answer about a caller is signed for the device that asked, with its
// question (docs/signed-answers.md): the one that vouches and the refusal.
func TestAnswersAboutACallerAreSigned(t *testing.T) {
	w := newWorld(t, storetest.Migrated(t))
	var signed []signedanswer.Answer
	w.deps.SignAnswer = func(a signedanswer.Answer) ([]byte, uint64) {
		signed = append(signed, a)
		return []byte("signature"), 1
	}
	rc := w.newReceiver(t, "623456799")
	const supported = "523456799"
	app, support := supportOnDevice(t, w, supported, true)
	vouched := "vouched-" + t.Name()
	liveRelay(t, vouched, "panel-web-remote", rc.device, 5, "console-1")
	token := []string{"Authorization", "Bearer " + rc.token, "X-Device-Id", rc.device, "X-Forwarded-Proto", "https"}
	nonce := strings.Repeat("n", 32)
	for _, c := range []struct {
		path, kind, device, session string
		header                      []string
		status                      int
	}{
		{"/api/nd/unattended/caller", "unattended-caller", rc.device, vouched, token, http.StatusOK},
		{"/api/nd/session/caller", "session-caller", rc.device, "nobody's", token, http.StatusConflict},
		{"/api/nd/shell/caller", "shell-caller", rc.device, "nobody's", token, http.StatusBadRequest},
		{"/api/support/session/caller", "support-caller", supported, "nobody's", support, http.StatusConflict},
	} {
		signed = nil
		question := callerBody(c.session)
		res := app.do(http.MethodPost, c.path+"?nonce="+base64.RawURLEncoding.EncodeToString([]byte(nonce)), question, c.header...)
		if res.status != c.status || len(signed) != 1 {
			t.Errorf("%s: %d %s, signed %d times", c.path, res.status, res.body, len(signed))
			continue
		}
		a := signed[0]
		if a.Kind != c.kind || a.DeviceID != c.device || string(a.Nonce) != nonce || string(a.Request) != question ||
			a.Status != c.status || string(a.Body) != string(res.body) {
			t.Errorf("%s: signed %s for %s: %s -> %d %s", c.path, a.Kind, a.DeviceID, a.Request, a.Status, a.Body)
		}
	}
}
