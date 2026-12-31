package wazuh

import (
	"net/http"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/pack"
)

// The paths and the request NeoDesk may send a Wazuh 5 manager before it
// refuses: the sign-in and the API's root.
var wazuh5Reads = map[string]bool{"POST /security/user/authenticate": true, "GET /": true}

// callsSince are the requests the fake got from the from-th on.
func (f *fake) callsSince(from int) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls[from:]...)
}

func (f *fake) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// onlyWazuh5Reads fails the test for every request since from other than
// the sign-in and the API's root.
func onlyWazuh5Reads(t *testing.T, f *fake, from int, what string) {
	t.Helper()
	for _, key := range f.callsSince(from) {
		if !wazuh5Reads[key] {
			t.Errorf("%s sent %s to a Wazuh 5 manager", what, key)
		}
	}
}

// answerWazuh5 has the fake's API root answer 5.0.0, before its other
// handler.
func answerWazuh5(t *testing.T, f *fake) {
	next := f.handle
	body := rootAnswering(t, "5.0.0")
	f.handle = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
		if r.Method == http.MethodGet && r.URL.Path == "/" {
			f.reply(w, recorded{Status: 200, Body: body})
			return true
		}
		return next != nil && next(w, r, raw)
	}
}

const wazuh5Refusal = "Wazuh 5.0.0 is not supported yet: NeoDesk works with Wazuh 4.x from 4.8.0 on."

// A setup reads the version first and makes nothing on Wazuh 5: with the
// admin's API login, and with an indexer login only.
func TestSetupNeverRunsOnWazuh5(t *testing.T) {
	for name, login := range map[string]AdminLogin{
		"api and indexer": admin,
		"indexer only":    {IndexerUser: admin.IndexerUser, IndexerPassword: admin.IndexerPassword},
	} {
		f, _, s := setupWorld(t)
		answerWazuh5(t, f)
		c := connectFor(t, s, f)
		from := f.callCount()
		res, err := s.SetUp(t.Context(), c.ID, login)
		if err != nil {
			t.Fatal(err)
		}
		if res.OK || res.Error != wazuh5Refusal || len(res.Steps) != 1 || res.Steps[0].What != "version" {
			t.Errorf("%s: %+v", name, res)
		}
		onlyWazuh5Reads(t, f, from, name+" setup")
		if after := connOf(t, s, c.ID); !after.Owned.IsEmpty() {
			t.Errorf("%s: the setup recorded objects %v", name, after.Owned.Names())
		}
	}
}

// Installing and removing the content pack end at the version on Wazuh 5,
// before any other request.
func TestPackRunsNeverWriteToWazuh5(t *testing.T) {
	f, _, s, c := packWorld(t, "5.0.0")
	for _, op := range []string{OpInstall, OpUninstall} {
		from := f.callCount()
		run := runPack(t, s, c.ID, op)
		if run.Result != PackFailed || len(run.Stages) == 0 || run.Stages[len(run.Stages)-1].Message != wazuh5Refusal {
			t.Errorf("%s:%s", op, dump(run))
		}
		onlyWazuh5Reads(t, f, from, op)
	}
}

// A run that stopped half way on a 4.x manager that is Wazuh 5 now: the
// recovery job puts nothing back there and keeps the files of before.
func TestPackRecoveryNeverWritesToWazuh5(t *testing.T) {
	f, m, s, c := packWorld(t, "4.14.11")
	m.set("rules", pack.RulesFile, older(t))
	s.setPackSource(brokenPack(t, brokenLevel))
	s.crashAt = crashRestore
	if _, err := s.StartPackInstall(t.Context(), c.ID, olga); err != nil {
		t.Fatal(err)
	}
	s.runs.Wait()
	s.crashAt = ""
	if viewOf(t, s, c.ID).State != RunRunning || connOf(t, s, c.ID).PackSnapshot == "" {
		t.Fatal("the run left nothing to put back")
	}
	m.mu.Lock()
	m.version = "5.0.0"
	m.mu.Unlock()
	expireLease(t, s)
	from := f.callCount()
	s.RecoverPackRuns(t.Context())
	onlyWazuh5Reads(t, f, from, "the recovery")
	if connOf(t, s, c.ID).PackSnapshot == "" {
		t.Error("the recovery dropped the files of before")
	}
}

// The event writer sends no event to Wazuh 5: with no version stored it
// reads the root and stops, and with 5.0.0 stored it asks nothing.
func TestEventWriterNeverPostsToWazuh5(t *testing.T) {
	s := testService(t, nil)
	f := newFake(t)
	answerWazuh5(t, f)
	c := connect(t, s, f)
	st := EventSettings{RequestBudget: DefaultEventBudget}
	lines := [][]byte{[]byte(`{"neodesk":{"event":"test"}}`)}
	from := f.callCount()
	if attempts := s.writeEventAPI(t.Context(), c, st, lines); len(attempts) != 0 {
		t.Errorf("attempts %+v", attempts)
	}
	onlyWazuh5Reads(t, f, from, "the event writer")
	if after := connOf(t, s, c.ID); after.Version != "5.0.0" {
		t.Fatalf("stored version %q", after.Version)
	}
	from = f.callCount()
	c.Version = "5.0.0"
	if attempts := s.writeEventAPI(t.Context(), c, st, lines); len(attempts) != 0 {
		t.Errorf("attempts with the stored version %+v", attempts)
	}
	if sent := f.callsSince(from); len(sent) != 0 {
		t.Errorf("sent %v with 5.0.0 stored", sent)
	}
}
