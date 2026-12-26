package wazuh

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/pack"
)

var olga = RunActor{UserID: 7, ActorID: 7, IP: "198.51.100.7", Name: "olga"}

// runPack starts a run and waits for it; it answers the run as the
// database keeps it.
func runPack(t *testing.T, s *Service, id, op string) *PackRun {
	t.Helper()
	start := s.StartPackInstall
	if op == OpUninstall {
		start = s.StartPackUninstall
	}
	if _, err := start(t.Context(), id, olga); err != nil {
		t.Fatal(err)
	}
	s.runs.Wait()
	return viewOf(t, s, id)
}

// viewOf is the connection's last run as the status shows it.
func viewOf(t *testing.T, s *Service, id string) *PackRun {
	t.Helper()
	c := connOf(t, s, id)
	if c.PackRun == nil {
		t.Fatal("no run")
	}
	v := c.PackRun.view(c.PackAudit == c.PackRun.ID)
	return &v
}

func install(t *testing.T, s *Service, id string) *PackRun   { return runPack(t, s, id, OpInstall) }
func uninstall(t *testing.T, s *Service, id string) *PackRun { return runPack(t, s, id, OpUninstall) }

// record is the connection's last run as the status shows it.
func record(t *testing.T, s *Service, id string) *PackRun { return viewOf(t, s, id) }

func connOf(t *testing.T, s *Service, id string) *Connection {
	t.Helper()
	c, err := s.Connection(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// expireLease is the lease of a run that stopped running out.
func expireLease(t *testing.T, s *Service) {
	t.Helper()
	if _, err := s.o.DB.Exec(t.Context(), `UPDATE wazuh_pack_lease SET until_ms = 0`); err != nil {
		t.Fatal(err)
	}
}

// stage finds a run's stage by id and subject ("" for none).
func stage(run *PackRun, id, subject string) *PackStage {
	for i := range run.Stages {
		if run.Stages[i].ID == id && run.Stages[i].Subject == subject {
			return &run.Stages[i]
		}
	}
	return nil
}

func stageIDs(run *PackRun) []string {
	var out []string
	for _, st := range run.Stages {
		if len(out) == 0 || out[len(out)-1] != st.ID {
			out = append(out, st.ID)
		}
	}
	return out
}

func dump(run *PackRun) string {
	var b strings.Builder
	fmt.Fprintf(&b, " [%s %s restored=%v error=%q]", run.State, run.Result, run.Restored, run.Error)
	for _, st := range run.Stages {
		fmt.Fprintf(&b, "\n  %s %s %s: %s", st.ID, st.Subject, st.State, st.Message)
	}
	return b.String()
}

func (m *manager) file(kind, name string) []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.files[kind+"/"+name]
}

func (m *manager) set(kind, name string, data []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if data == nil {
		delete(m.files, kind+"/"+name)
		return
	}
	m.files[kind+"/"+name] = data
}

func (m *manager) counts() (reloads, writes int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reloads, len(m.writes)
}

func (m *manager) wrote() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.writes...)
}

func (a *auditLog) all() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return strings.Join(a.entries, "\n")
}

func shippedFile(t *testing.T, name string) []byte {
	f, ok := shipped(t).File(name)
	if !ok {
		t.Fatalf("no %s in the pack", name)
	}
	return f.Data
}

// packXML is how many rule and decoder files the shipped pack has.
func packXML(t *testing.T) int {
	n := 0
	for _, f := range shipped(t).Files {
		if f.Dir == "etc/rules" || f.Dir == "etc/decoders" {
			n++
		}
	}
	return n
}

func levelEdit(b []byte) []byte {
	return bytes.Replace(b, []byte(`<rule id="117063" level="3"`), []byte(`<rule id="117063" level="9"`), 1)
}

// brokenLevel gives rule 117063 a level the checks don't expect, other
// than the one of older.
func brokenLevel(b []byte) []byte {
	return bytes.Replace(b, []byte(`<rule id="117063" level="3"`), []byte(`<rule id="117063" level="10"`), 1)
}

// older is the shipped rules file as an older pack had it: the pack's
// header, another rule level.
func older(t *testing.T) []byte { return levelEdit(shippedFile(t, pack.RulesFile)) }

// An install on Wazuh 4.13 or later answers at once, then in the server
// keeps the files of before, uploads, reads back, validates, checks and
// only then reloads; analysisd runs the new files. The terminal write
// drops the snapshot, and the run writes its audit entry as the person
// who started it. A second install changes nothing.
func TestTheInstallPutsThePackOn(t *testing.T) {
	_, m, s, c := packWorld(t, "4.14.11")
	run := install(t, s, c.ID)
	if run.Result != PackInstalled || run.State != RunDone || run.Error != "" || !run.AuditWritten {
		t.Fatalf("run:%s", dump(run))
	}
	want := []string{PackStageVersion, PackStageRead, PackStageDeclare, PackStageBaseline, PackStageSnapshot, PackStageUpload, PackStageReadBack,
		PackStageValidate, PackStageWarnings, PackStageLogtest, PackStageLoad}
	if got := stageIDs(run); !slices.Equal(got, want) {
		t.Errorf("stages %v, want %v", got, want)
	}
	if !m.running("rules", pack.RulesFile, shippedFile(t, pack.RulesFile)) {
		t.Error("analysisd doesn't run the new rules")
	}
	if reloads, _ := m.counts(); reloads != 1 {
		t.Errorf("reloads %d", reloads)
	}
	after := connOf(t, s, c.ID)
	in := after.Pack.Installed
	if in == nil || in.Version != shipped(t).Version || len(in.Files) != packXML(t) || after.PackSnapshot != "" || after.Pack.Restart != nil {
		t.Fatalf("state: %+v snapshot %q", after.Pack, after.PackSnapshot)
	}
	if log := m.audit.all(); !strings.Contains(log, "7/7 198.51.100.7 wazuh_pack_installed|") {
		t.Errorf("audit: %s", log)
	}
	_, writes := m.counts()
	again := install(t, s, c.ID)
	if again.Result != PackUnchanged || stage(again, PackStageLogtest, "") == nil {
		t.Fatalf("second install:%s", dump(again))
	}
	if reloads, w := m.counts(); reloads != 1 || w != writes {
		t.Errorf("the second install changed something: reloads %d writes %d", reloads, w-writes)
	}
}

// The POST answers before the run is done: the run is saved as running
// under its id, and the status follows it to its end.
func TestARunIsItsOwnRecord(t *testing.T) {
	_, m, s, c := packWorld(t, "4.14.11")
	m.block = make(chan struct{})
	started, err := s.StartPackInstall(t.Context(), c.ID, olga)
	if err != nil {
		t.Fatal(err)
	}
	if started.ID == "" || started.State != RunRunning {
		t.Fatalf("start: %+v", started)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		st, err := s.PackStatus(t.Context(), c.ID, false)
		if err != nil {
			t.Fatal(err)
		}
		if st.Running && st.Run.ID == started.ID && st.Run.Stage == PackStageUpload {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the status doesn't follow the run: %+v", st.Run)
		}
		time.Sleep(5 * time.Millisecond)
	}
	before := connOf(t, s, c.ID).Revision
	close(m.block)
	s.runs.Wait()
	st, _ := s.PackStatus(t.Context(), c.ID, false)
	if st.Running || st.Run.Result != PackInstalled || st.Run.ID != started.ID || st.Installed == nil {
		t.Fatalf("after: %+v", st.Run)
	}
	if connOf(t, s, c.ID).Revision != before {
		t.Error("the run moved the settings revision")
	}
}

// A rule file under the pack's name without the generator's header is
// someone else's: the install refuses, names it and writes nothing. A
// file with the header is NeoDesk's, and an edited one is replaced.
func TestOwnershipIsByNameAndHeader(t *testing.T) {
	_, m, s, c := packWorld(t, "4.14.11")
	foreign := []byte("<group name=\"local,\"><rule id=\"100001\" level=\"3\"><description>mine</description></rule></group>\n")
	m.set("rules", pack.RulesFile, foreign)
	run := install(t, s, c.ID)
	if run.Result != PackRefused || !strings.Contains(run.Error, pack.RulesFile) {
		t.Fatalf("run:%s", dump(run))
	}
	if _, writes := m.counts(); writes != 0 || !bytes.Equal(m.file("rules", pack.RulesFile), foreign) {
		t.Errorf("the refused install wrote: %v", m.wrote())
	}
	m.set("rules", pack.RulesFile, older(t))
	run = install(t, s, c.ID)
	if run.Result != PackInstalled || !bytes.Equal(m.file("rules", pack.RulesFile), shippedFile(t, pack.RulesFile)) {
		t.Fatalf("run:%s", dump(run))
	}
	if st := stage(run, PackStageRead, pack.RulesFile); st == nil || !strings.Contains(st.Message, "edits in it are lost") {
		t.Errorf("read stage: %+v", st)
	}
}

// Wazuh's API reads files in text mode: a pack file the manager keeps
// with CRLF line ends comes back with LF and is the pack's file as it is.
// NeoDesk compares text that way too: a file given back with CRLF still
// carries the pack's header and equals the pack's text.
func TestFilesCompareAsTheAPIGivesThemBack(t *testing.T) {
	_, m, s, c := packWorld(t, "4.14.11")
	install(t, s, c.ID)
	crlf := bytes.ReplaceAll(shippedFile(t, pack.RulesFile), []byte("\n"), []byte("\r\n"))
	m.set("rules", pack.RulesFile, crlf)
	_, writes := m.counts()
	if run := install(t, s, c.ID); run.Result != PackUnchanged {
		t.Fatalf("run:%s", dump(run))
	}
	if _, w := m.counts(); w != writes {
		t.Errorf("wrote %v", m.wrote()[writes:])
	}
	if owner, base := ownerOf(pack.RulesFile, crlf, true); owner != OwnerNeoDesk || base != 117000 {
		t.Errorf("owner %s base %d", owner, base)
	}
	if text(crlf) != text(shippedFile(t, pack.RulesFile)) {
		t.Error("the texts differ")
	}
}

// Lists are the admin's: NeoDesk creates one only where none is, with an
// upload that never overwrites; a list of the same name stays as it is,
// also when a run fails and puts the files of before back, and on
// removal. The removal names the lists and their <list> lines.
func TestListsAreTheAdmins(t *testing.T) {
	f, m, s, c := packWorld(t, "4.14.11")
	grantListPack(t, f)
	s.setPackSource(listPack(t, nil))
	m.mu.Lock()
	m.declared[""] = append(m.declared[""], "neodesk-test-list")
	m.mu.Unlock()
	mine := []byte("relay.example.com:relay\n")
	m.set("lists", "neodesk-test-list", mine)
	run := install(t, s, c.ID)
	if run.Result != PackInstalled || !bytes.Equal(m.file("lists", "neodesk-test-list"), mine) {
		t.Fatalf("run:%s", dump(run))
	}
	created := 0
	for _, w := range m.wrote() {
		if strings.HasPrefix(w, "overwrite lists/") {
			t.Errorf("a list was overwritten: %s", w)
		}
		if strings.HasPrefix(w, "put lists/") {
			created++
		}
	}
	if created == 0 {
		t.Error("no list was created")
	}
	run = uninstall(t, s, c.ID)
	st := stage(run, PackStageDeclare, "")
	if run.Result != PackRemoved || st == nil || !strings.Contains(st.Message, "<list>etc/lists/neodesk-test-list</list>") {
		t.Fatalf("removal:%s", dump(run))
	}
	if m.file("lists", "neodesk-test-list") == nil || m.file("rules", "0013-neodesk_test.xml") != nil {
		t.Error("after the removal")
	}
	for _, w := range m.wrote() {
		if strings.HasPrefix(w, "delete lists/") {
			t.Errorf("a list was deleted: %s", w)
		}
	}

	// A failed run that created a list leaves it
	m.set("lists", "neodesk-test-list", nil)
	s.setPackSource(func(base int) (*pack.Pack, error) {
		p, err := listPack(t, levelEdit)(base)
		return p, err
	})
	if run := install(t, s, c.ID); run.Result != PackFailed || !run.Restored || m.file("lists", "neodesk-test-list") == nil {
		t.Fatalf("failed run:%s", dump(run))
	}
}

// A rule file whose list the manager doesn't declare is left out, and
// one the manager has already stays as it is: the run ends partial and
// names the <list> lines. Declarations are compared without ".cdb".
func TestPartialWhileListsAreNotDeclared(t *testing.T) {
	f, m, s, c := packWorld(t, "4.14.11")
	grantListPack(t, f)
	s.setPackSource(listPack(t, nil))
	run := install(t, s, c.ID)
	st := stage(run, PackStageDeclare, "")
	if run.Result != PackPartial || st == nil || st.State != StateWaiting || !strings.Contains(st.Message, "<list>etc/lists/neodesk-test-list</list>") {
		t.Fatalf("run:%s", dump(run))
	}
	if m.file("rules", "0013-neodesk_test.xml") != nil || m.file("rules", pack.RulesFile) == nil {
		t.Error("files after the partial install")
	}
	if in := connOf(t, s, c.ID).Pack.Installed; len(in.Partial) != 1 || !slices.Equal(in.Missing, []string{"neodesk-test-list"}) {
		t.Errorf("installed: %+v", in)
	}
	// An older correlation file is on the manager: it stays as it is
	oldFile := []byte(pack.Marker + "\n<!--\n  Rule ids 117000 to 118999.\n-->\n<group name=\"neodesk,\"></group>\n")
	m.set("rules", "0013-neodesk_test.xml", oldFile)
	if run := install(t, s, c.ID); run.Result != PackPartial || !bytes.Equal(m.file("rules", "0013-neodesk_test.xml"), oldFile) {
		t.Fatalf("existing file:%s", dump(run))
	}
	m.mu.Lock()
	m.declared[""] = append(m.declared[""], "neodesk-test-list.cdb")
	m.mu.Unlock()
	if run := install(t, s, c.ID); run.Result != PackInstalled || bytes.Equal(m.file("rules", "0013-neodesk_test.xml"), oldFile) {
		t.Fatalf("declared as .cdb:%s", dump(run))
	}
}

// On a cluster the files go to the master, the run waits until the
// worker has them and reloads nothing. The change then waits for every
// node: a restarted node counts as loaded, and an admin can confirm the
// rest. A worker that doesn't declare a list is named with it. A removal
// goes the same way.
func TestThePackOnACluster(t *testing.T) {
	for _, version := range []string{"4.14.11", "4.10.5"} {
		t.Run(version, func(t *testing.T) {
			_, m, s, c := packWorld(t, version)
			m.cluster, m.syncAfter, s.syncWait = true, 2, 10*time.Millisecond
			m.declared["worker"] = []string{"audit-keys"}
			run := install(t, s, c.ID)
			if run.Result != PackRestartNeeded || run.RestartCommand != RestartCommand || m.file("rules", pack.RulesFile) == nil {
				t.Fatalf("install:%s", dump(run))
			}
			if reloads, _ := m.counts(); reloads != 0 {
				t.Errorf("%d reloads on a cluster", reloads)
			}
			// Wazuh reloads its rules from 4.13 only
			if last := run.Stages[len(run.Stages)-1].Message; strings.Contains(last, "reload") != (version == "4.14.11") {
				t.Errorf("on %s: %s", version, last)
			}
			// The worker didn't have the files in time: a start proves nothing
			m.workerStarted, m.started = time.Now().Add(time.Hour), time.Now().Add(time.Hour)
			st, err := s.PackStatus(t.Context(), c.ID, false)
			if err != nil || st.Restart == nil || st.Restart.Loaded != "unknown" || len(st.Restart.Nodes) != 2 || !st.Restart.Nodes[0].Master {
				t.Fatalf("not synchronized: %+v %v", st.Restart, err)
			}
			if in := st.Installed; in == nil || len(in.Missing) != 0 || len(in.WorkersMissing) != 1 || in.WorkersMissing[0].Node != "worker" ||
				!slices.Contains(in.WorkersMissing[0].Lists, catalogue.ListCriticalDevices) {
				t.Fatalf("the worker's missing lists: %+v", st.Installed)
			}
			if _, err := s.ConfirmPackLoaded(t.Context(), c.ID); err != nil {
				t.Fatal(err)
			}
			if st, _ := s.PackStatus(t.Context(), c.ID, false); st.Restart != nil {
				t.Errorf("still waits after the confirmation: %+v", st.Restart)
			}
			if _, err := s.ConfirmPackLoaded(t.Context(), c.ID); !errors.Is(err, ErrNothingToLoad) {
				t.Errorf("confirmed twice: %v", err)
			}

			// The removal, with the worker synchronized: the nodes load it one
			// after the other
			m.syncAfter, s.syncWait = 1, time.Minute
			m.started, m.workerStarted = time.Now().Add(-time.Hour), time.Now().Add(-time.Hour)
			run = runPack(t, s, c.ID, OpUninstall)
			if run.Result != PackRestartNeeded || m.file("rules", pack.RulesFile) != nil {
				t.Fatalf("removal:%s", dump(run))
			}
			want := func(what, all, master, worker string) {
				t.Helper()
				st, err := s.PackStatus(t.Context(), c.ID, false)
				if err != nil || st.Restart == nil || st.Restart.Loaded != all || st.Restart.Nodes[0] != (NodeLoaded{"master", true, master}) ||
					st.Restart.Nodes[1] != (NodeLoaded{"worker", false, worker}) {
					t.Errorf("%s: %+v %v", what, st.Restart, err)
				}
			}
			want("after the removal", "waiting", "waiting", "waiting")
			m.started = time.Now().Add(time.Hour)
			want("the master restarted", "waiting", "loaded", "waiting")
			m.workerStarted = time.Now().Add(time.Hour)
			want("both restarted", "loaded", "loaded", "loaded")
			if st, _ := s.PackStatus(t.Context(), c.ID, false); st.Restart != nil || st.Installed != nil {
				t.Errorf("still waits after the restarts: %+v %+v", st.Restart, st.Installed)
			}

			// The nodes' clocks aren't NeoDesk's. The worker's is an hour
			// ahead and it restarted before it had the files, the master's
			// is a day behind
			m.syncAfter = 1
			m.workerStarted, m.started = time.Now().Add(time.Hour), time.Now().Add(-25*time.Hour)
			if run = install(t, s, c.ID); run.Result != PackRestartNeeded {
				t.Fatalf("install again:%s", dump(run))
			}
			want("no node restarted since", "waiting", "waiting", "waiting")
			m.started = m.started.Add(time.Hour)
			want("the master restarted, by its own clock", "waiting", "loaded", "waiting")
			m.workerStarted = m.workerStarted.Add(time.Minute)
			want("the worker restarted with the files", "loaded", "loaded", "loaded")
		})
	}
}

// On a cluster a node counts as loaded too when its log says a reload that
// began after it had the files worked (#1242). Its log keeps its own clock.
// An earlier reload, one without the line that it worked and a log that
// can't be read change nothing, and a node once seen stays loaded when its
// log has moved on.
func TestAClusterNodesReloadShowsInItsLog(t *testing.T) {
	_, m, s, c := packWorld(t, "4.14.11")
	at := time.Date(2031, 5, 4, 3, 2, 1, 0, time.UTC)
	log := func(node string, after time.Duration, tag string, lines ...string) {
		for _, l := range lines {
			m.logs[node] = append([]map[string]any{{"timestamp": at.Add(after).Format(time.RFC3339), "tag": tag, "level": "info", "description": " " + l}}, m.logs[node]...)
		}
	}
	m.cluster, m.syncAfter, s.syncWait, m.logs = true, 1, time.Minute, map[string][]map[string]any{}
	for _, n := range []string{"master", "worker"} {
		log(n, 0, "wazuh-analysisd", reloadBegins, reloadWorked)
	}
	if run := install(t, s, c.ID); run.Result != PackRestartNeeded {
		t.Fatalf("install:%s", dump(run))
	}
	want := func(what, all, master, worker string) {
		t.Helper()
		st, err := s.PackStatus(t.Context(), c.ID, false)
		if err != nil || st.Restart == nil || st.Restart.Loaded != all || st.Restart.Nodes[0].Loaded != master || st.Restart.Nodes[1].Loaded != worker {
			t.Fatalf("%s: %+v %v", what, st.Restart, err)
		}
	}
	want("a reload from before the files", "waiting", "waiting", "waiting")
	log("worker", time.Second, "wazuh-analysisd", reloadWorked)
	want("the end of a reload that began before", "waiting", "waiting", "waiting")
	log("worker", 2*time.Second, "wazuh-analysisd", reloadBegins)
	log("master", 2*time.Second, "sca", reloadBegins, reloadWorked)
	want("a reload that hasn't ended, and another program's lines", "waiting", "waiting", "waiting")
	log("master", 3*time.Second, "wazuh-analysisd", reloadWorked, reloadBegins)
	want("the master reloaded, both lines in one second", "waiting", "loaded", "waiting")
	m.logs["master"] = nil
	want("the master's log has moved on", "waiting", "loaded", "waiting")
	m.noLogs = true
	want("the log can't be read", "waiting", "loaded", "waiting")
	m.noLogs = false
	log("worker", 4*time.Second, "wazuh-analysisd", reloadWorked)
	want("both reloaded", "loaded", "loaded", "loaded")
	if st, _ := s.PackStatus(t.Context(), c.ID, false); st.Restart != nil {
		t.Errorf("still waits after the reloads: %+v", st.Restart)
	}
}

// A failure before the reload puts the files of before back, and
// analysisd never ran the new ones: a validation that fails, a rule that
// doesn't answer as the pack expects, a file the manager stores changed,
// a file Wazuh refuses.
func TestAFailureBeforeTheReloadPutsTheFilesBack(t *testing.T) {
	for _, tc := range []struct {
		name  string
		edit  func([]byte) []byte
		setup func(m *manager)
		stage string
	}{
		{"validation", func(b []byte) []byte { return append(b, []byte("<!-- BROKEN-VALIDATION -->\n")...) }, nil, PackStageValidate},
		{"check", brokenLevel, nil, PackStageLogtest},
		{"read back", nil, func(m *manager) { m.corrupt = pack.DecodersFile }, PackStageReadBack},
		{"upload", func(b []byte) []byte { return append(b, []byte("<!-- BROKEN-UPLOAD -->\n")...) }, nil, PackStageUpload},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, m, s, c := packWorld(t, "4.14.11")
			m.set("rules", pack.RulesFile, older(t))
			if tc.edit != nil {
				s.setPackSource(brokenPack(t, tc.edit))
			}
			if tc.setup != nil {
				tc.setup(m)
			}
			run := install(t, s, c.ID)
			if run.Result != PackFailed || !run.Restored || stage(run, PackStageRestore, pack.RulesFile) == nil {
				t.Fatalf("run:%s", dump(run))
			}
			failed := false
			for _, st := range run.Stages {
				failed = failed || st.ID == tc.stage && st.State == StateFailed
			}
			if !failed {
				t.Errorf("no failed %s stage:%s", tc.stage, dump(run))
			}
			if !bytes.Equal(m.file("rules", pack.RulesFile), older(t)) || m.file("decoders", pack.DecodersFile) != nil {
				t.Error("the files of before are not back")
			}
			if reloads, _ := m.counts(); reloads != 0 {
				t.Errorf("reloads %d", reloads)
			}
			if after := connOf(t, s, c.ID); after.PackSnapshot != "" || after.Pack.Installed != nil {
				t.Errorf("state %+v", after.Pack)
			}
			if strings.Contains(dump(run), "bogus") || strings.Contains(dump(run), "upstream words") {
				t.Errorf("Wazuh's text is in the run:%s", dump(run))
			}
			if !strings.Contains(m.audit.all(), "wazuh_pack_install_failed|") {
				t.Errorf("audit: %s", m.audit.all())
			}
		})
	}
}

// A reload that fails puts the files back and reloads once more; when
// that reload fails too, the run says what to do and the snapshot stays
// for the job.
func TestAFailedReloadPutsTheFilesBack(t *testing.T) {
	_, m, s, c := packWorld(t, "4.14.11")
	m.set("rules", pack.RulesFile, older(t))
	m.failReload = 1
	run := install(t, s, c.ID)
	if run.Result != PackFailed || !run.Restored || stage(run, PackStageLoad, "") == nil || stage(run, PackStageLoad, "").Code != 1914 {
		t.Fatalf("run:%s", dump(run))
	}
	if reloads, _ := m.counts(); reloads != 2 || !m.running("rules", pack.RulesFile, older(t)) {
		t.Errorf("reloads %d, analysisd runs the files of before: %v", reloads, m.running("rules", pack.RulesFile, older(t)))
	}

	m.failReload = 2
	run = install(t, s, c.ID)
	if run.State != RunRunning || run.Result != "" || run.Restored || len(run.ToRestore) == 0 || !strings.Contains(run.Error, "by hand") || run.RestoreSince == 0 {
		t.Fatalf("run:%s", dump(run))
	}
	if n := m.audit.count(runMark(run.ID)); n != 1 {
		t.Errorf("%d audit entries of the run that kept its snapshot", n)
	}
	st, _ := s.PackStatus(t.Context(), c.ID, false)
	if !st.Interrupted || connOf(t, s, c.ID).PackSnapshot == "" {
		t.Errorf("status %+v", st)
	}
	// The job reloads the files of before
	s.RecoverPackRuns(t.Context())
	if after := record(t, s, c.ID); !after.Restored || !after.Recovered || connOf(t, s, c.ID).PackSnapshot != "" || !m.running("rules", pack.RulesFile, older(t)) {
		t.Errorf("after the job:%s", dump(viewOf(t, s, c.ID)))
	}
	// Audited when it kept its snapshot, not again when the job ended it
	if n := m.audit.count(runMark(run.ID)); n != 1 {
		t.Errorf("%d audit entries of the run", n)
	}
}

// Before 4.13 the install uploads, validates and checks, then ends
// restart_needed with the command for the admin: NeoDesk never restarts
// a manager. The status shows the change loaded once analysisd started
// after the last write.
func TestBefore413TheAdminRestarts(t *testing.T) {
	_, m, s, c := packWorld(t, "4.10.5")
	run := install(t, s, c.ID)
	if run.Result != PackRestartNeeded || !run.RestartNeeded || run.RestartCommand != RestartCommand {
		t.Fatalf("run:%s", dump(run))
	}
	if reloads, _ := m.counts(); reloads != 0 || m.running("rules", pack.RulesFile, shippedFile(t, pack.RulesFile)) {
		t.Error("the manager loaded the change")
	}
	st, _ := s.PackStatus(t.Context(), c.ID, false)
	if st.Restart == nil || st.Restart.Loaded != "waiting" || st.Restart.RunID != run.ID {
		t.Fatalf("status %+v", st.Restart)
	}
	if !strings.Contains(m.audit.all(), "wazuh_pack_staged|") {
		t.Errorf("audit: %s", m.audit.all())
	}
	again := install(t, s, c.ID)
	if again.Result != PackRestartNeeded {
		t.Errorf("before the restart:%s", dump(again))
	}
	m.restartByAdmin()
	// A new run can already hold the lease before its progress is saved.
	if ok, err := acquirePackLease(t.Context(), s.o.DB, "starting", c.ID, time.Minute, 0); err != nil || !ok {
		t.Fatalf("claim for the next run: %v (%v)", ok, err)
	}
	if st, err := s.PackStatus(t.Context(), c.ID, false); err != nil || st.Restart == nil || st.Restart.Loaded != "loaded" {
		t.Fatalf("read during the new claim: %+v (%v)", st, err)
	}
	if got := connOf(t, s, c.ID).Pack.Restart; got == nil {
		t.Fatal("status changed the restart record while another run held the lease")
	}
	releasePackLease(t.Context(), s.o.DB, "starting")
	if st, _ := s.PackStatus(t.Context(), c.ID, false); st.Restart == nil || st.Restart.Loaded != "loaded" {
		t.Fatalf("after the restart: %+v", st.Restart)
	}
	if got := connOf(t, s, c.ID).Pack.Restart; got != nil {
		t.Fatalf("the observed restart still waits in storage: %+v", got)
	}
	st, err := s.PackStatus(t.Context(), c.ID, false)
	if err != nil || st.Restart != nil || st.Run == nil || st.Run.ID != again.ID || st.Run.Result != PackRestartNeeded {
		t.Fatalf("subsequent status lost the run or still asks about the restart: %+v (%v)", st, err)
	}
	if run := install(t, s, c.ID); run.Result != PackUnchanged || connOf(t, s, c.ID).Pack.Restart != nil {
		t.Errorf("after the restart:%s", dump(run))
	}
}

// A run that stops anywhere (NeoDesk ends, no cleanup runs) leaves its
// record running, its snapshot and its lease. Once the lease ran out the
// job puts the files of before back, reloads on 4.13 and later, ends the
// run and writes its audit entry as the person who started it.
func TestAnInterruptedRunIsRestoredByTheJob(t *testing.T) {
	for _, point := range []string{crashSnapshot, crashBetween, crashWritten, crashReloaded} {
		t.Run(point, func(t *testing.T) {
			_, m, s, c := packWorld(t, "4.14.11")
			m.set("rules", pack.RulesFile, older(t))
			s.crashAt = point
			if _, err := s.StartPackInstall(t.Context(), c.ID, olga); err != nil {
				t.Fatal(err)
			}
			s.runs.Wait()
			s.crashAt = ""
			if rec := record(t, s, c.ID); rec.State != RunRunning || connOf(t, s, c.ID).PackSnapshot == "" {
				t.Fatalf("after the stop:%s", dump(viewOf(t, s, c.ID)))
			}
			// The lease still holds: neither the job nor another run starts
			s.RecoverPackRuns(t.Context())
			if record(t, s, c.ID).State != RunRunning {
				t.Fatal("the job ran while the lease held")
			}
			if _, err := s.StartPackInstall(t.Context(), c.ID, olga); !errors.Is(err, ErrPackBusy) {
				t.Fatalf("a second run: %v", err)
			}
			if _, _, err := s.Delete(t.Context(), c.ID, AdminLogin{}); !errors.Is(err, ErrPackInWork) {
				t.Errorf("delete: %v", err)
			}
			expireLease(t, s)
			reloads, _ := m.counts()
			s.RecoverPackRuns(t.Context())
			rec := record(t, s, c.ID)
			if rec.State != RunDone || rec.Result != PackFailed || !rec.Recovered || !rec.Restored || !rec.AuditWritten {
				t.Fatalf("after the job:%s", dump(viewOf(t, s, c.ID)))
			}
			if !bytes.Equal(m.file("rules", pack.RulesFile), older(t)) || m.file("decoders", pack.DecodersFile) != nil {
				t.Error("the files of before are not back")
			}
			if r, _ := m.counts(); r != reloads+1 || !m.running("rules", pack.RulesFile, older(t)) {
				t.Errorf("reloads %d after %d", r, reloads)
			}
			after := connOf(t, s, c.ID)
			if after.PackSnapshot != "" || after.Pack.Installed != nil {
				t.Errorf("state %+v", after.Pack)
			}
			if !strings.Contains(m.audit.all(), "7/7 198.51.100.7 wazuh_pack_install_failed|") {
				t.Errorf("audit: %s", m.audit.all())
			}
			if run := install(t, s, c.ID); run.Result != PackInstalled {
				t.Errorf("the next run:%s", dump(run))
			}
		})
	}
}

// A stop in the middle of putting files back, in the run and then in the
// job: the next job finishes it.
func TestAnInterruptedRestoreIsFinished(t *testing.T) {
	_, m, s, c := packWorld(t, "4.14.11")
	m.set("rules", pack.RulesFile, older(t))
	s.setPackSource(brokenPack(t, brokenLevel))
	s.crashAt = crashRestore
	if _, err := s.StartPackInstall(t.Context(), c.ID, olga); err != nil {
		t.Fatal(err)
	}
	s.runs.Wait()
	if record(t, s, c.ID).State != RunRunning {
		t.Fatal("the run ended")
	}
	expireLease(t, s)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.RecoverPackRuns(t.Context())
	}()
	<-done
	s.crashAt = ""
	if connOf(t, s, c.ID).PackSnapshot == "" {
		t.Fatal("the stopped job dropped the snapshot")
	}
	expireLease(t, s)
	s.RecoverPackRuns(t.Context())
	if rec := record(t, s, c.ID); !rec.Restored || !bytes.Equal(m.file("rules", pack.RulesFile), older(t)) || m.file("decoders", pack.DecodersFile) != nil {
		t.Fatalf("after the job:%s", dump(viewOf(t, s, c.ID)))
	}
}

// The terminal write fails: the files of before go back and the run ends
// failed. When that write fails too, the snapshot stays and the job ends
// the run.
func TestAFailedTerminalWrite(t *testing.T) {
	_, m, s, c := packWorld(t, "4.14.11")
	s.failTerminal = 1
	run := install(t, s, c.ID)
	if run.Result != PackFailed || !run.Restored || m.file("rules", pack.RulesFile) != nil || connOf(t, s, c.ID).Pack.Installed != nil {
		t.Fatalf("run:%s", dump(run))
	}
	s.failTerminal = 2
	runPack(t, s, c.ID, OpInstall)
	if connOf(t, s, c.ID).PackSnapshot == "" {
		t.Fatal("no snapshot after two failed writes")
	}
	s.RecoverPackRuns(t.Context())
	if rec := record(t, s, c.ID); rec.State != RunDone || !rec.Restored || connOf(t, s, c.ID).PackSnapshot != "" || m.file("rules", pack.RulesFile) != nil {
		t.Fatalf("after the job:%s", dump(viewOf(t, s, c.ID)))
	}
}

// One run at a time per installation, whatever connection: of two runs
// started at the same moment, one works and the other is refused. A
// connection with a run in work can't be deleted or pointed elsewhere.
func TestOneRunAtATime(t *testing.T) {
	_, m, s, c := packWorld(t, "4.14.11")
	f2 := newFake(t)
	f2.handle = func(w http.ResponseWriter, r *http.Request, body []byte) bool { return m.handle(w, r, body) }
	c2 := connectFor(t, s, f2)
	m.block = make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]error, 2)
	gate := make(chan struct{})
	for i, id := range []string{c.ID, c2.ID} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-gate
			_, errs[i] = s.StartPackInstall(t.Context(), id, olga)
		}()
	}
	close(gate)
	wg.Wait()
	busy := 0
	for _, err := range errs {
		if errors.Is(err, ErrPackBusy) {
			busy++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if busy != 1 {
		t.Fatalf("errors %v", errs)
	}
	working := c.ID
	if errs[0] != nil {
		working = c2.ID
	}
	if _, _, err := s.Delete(t.Context(), working, AdminLogin{}); !errors.Is(err, ErrPackInWork) {
		t.Errorf("delete: %v", err)
	}
	if _, _, err := s.Update(t.Context(), working, Input{APIURL: ptr("https://other.example:55000")}); !errors.Is(err, ErrPackInWork) {
		t.Errorf("re-point: %v", err)
	}
	close(m.block)
	s.runs.Wait()
}

// The lease is taken by one conditional write: of many takers at once,
// one wins.
func TestTheLeaseHasOneHolder(t *testing.T) {
	s := testService(t, nil)
	var wg sync.WaitGroup
	won := make(chan string, 20)
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			token := fmt.Sprintf("t%d", i)
			if ok, err := acquirePackLease(t.Context(), s.o.DB, token, "wzc_x", time.Minute, 0); err == nil && ok {
				won <- token
			}
		}()
	}
	wg.Wait()
	close(won)
	if n := len(won); n != 1 {
		t.Fatalf("%d holders", n)
	}
}

// The removal takes the pack's rule and decoder files, also those of a
// pack installed by hand (by their names and header). A file under one
// of the names without the header refuses the removal as a whole, before
// anything is deleted.
func TestTheRemovalTakesThePacksFiles(t *testing.T) {
	_, m, s, c := packWorld(t, "4.14.11")
	m.set("decoders", pack.DecodersFile, shippedFile(t, pack.DecodersFile))
	m.set("rules", pack.RulesFile, older(t))
	foreign := []byte("<group name=\"local,\"></group>\n")
	m.set("rules", pack.CorrelationFile, foreign)
	run := uninstall(t, s, c.ID)
	if run.Result != PackRefused || !strings.Contains(run.Error, pack.CorrelationFile) || m.file("rules", pack.RulesFile) == nil ||
		m.file("decoders", pack.DecodersFile) == nil || !bytes.Equal(m.file("rules", pack.CorrelationFile), foreign) {
		t.Fatalf("with a foreign file:%s", dump(run))
	}
	if _, writes := m.counts(); writes != 0 {
		t.Errorf("the refused removal wrote: %v", m.wrote())
	}
	m.set("rules", pack.CorrelationFile, nil)
	run = uninstall(t, s, c.ID)
	if run.Result != PackRemoved || m.file("rules", pack.RulesFile) != nil || m.file("decoders", pack.DecodersFile) != nil {
		t.Fatalf("run:%s", dump(run))
	}
	if reloads, _ := m.counts(); reloads != 1 || !strings.Contains(m.audit.all(), "wazuh_pack_uninstalled|") {
		t.Errorf("reloads %d audit %s", reloads, m.audit.all())
	}
}

// A rule of the site that hangs on one of the pack's: the removal is
// refused and the files go back before analysisd ever ran without them.
func TestASiteRuleRefusesTheRemoval(t *testing.T) {
	_, m, s, c := packWorld(t, "4.14.11")
	install(t, s, c.ID)
	m.mu.Lock()
	m.siteRules[100100] = 117575
	m.mu.Unlock()
	reloads, _ := m.counts()
	run := uninstall(t, s, c.ID)
	if run.Result != PackRefused || !run.Restored || !strings.Contains(run.Error, "Rules of the site") {
		t.Fatalf("run:%s", dump(run))
	}
	if st := stage(run, PackStageWarnings, ""); st == nil || len(st.Warnings) != 2 || st.Warnings[0].Code != 7617 {
		t.Errorf("warnings: %+v", st)
	}
	if !bytes.Equal(m.file("rules", pack.RulesFile), shippedFile(t, pack.RulesFile)) || connOf(t, s, c.ID).Pack.Installed == nil {
		t.Error("the pack is not back")
	}
	if r, _ := m.counts(); r != reloads {
		t.Errorf("reloaded %d times", r-reloads)
	}
}

// A site rule may answer a check instead of ours only when it hangs on
// the expected rule. Diagnostics name only the pack's own rules: another
// is "another rule" with its number.
func TestASiteRuleMustHangOnOurs(t *testing.T) {
	_, m, s, c := packWorld(t, "4.14.11")
	id := 117000 + 63
	m.siteRules[100200] = id
	if run := install(t, s, c.ID); run.Result != PackInstalled || stage(run, PackStageLogtest, "").State != StateWarning {
		t.Fatalf("hanging site rule:%s", dump(run))
	}
	m.mu.Lock()
	delete(m.siteRules, 100200)
	m.siteRules[100300] = 5715
	m.stealer = map[int]int{id: 100300}
	m.mu.Unlock()
	m.set("rules", pack.RulesFile, older(t))
	run := install(t, s, c.ID)
	if run.Result != PackFailed || !strings.Contains(dump(run), "another rule (100300)") || strings.Contains(dump(run), "local") {
		t.Fatalf("stealing site rule:%s", dump(run))
	}
}

// What logtest answered is told in numbers and the pack's names only.
func TestDiagnosticsNameOnlyThePack(t *testing.T) {
	checks, err := spotChecks(shipped(t))
	if err != nil {
		t.Fatal(err)
	}
	var ch packCheck
	for _, c := range checks {
		if c.v.Offset >= 0 && c.mode == pack.ModeJSON && !c.v.AnyDecoder {
			ch = c
			break
		}
	}
	p, _ := judge(ch, &LogtestResult{Decoder: "sshd", Rule: &LogtestRule{ID: 5715, Level: 3, Groups: []string{"syslog", "sshd"}}}, 117000)
	if !strings.Contains(p, "another decoder") || strings.Contains(p, "sshd") || strings.Contains(p, "syslog") {
		t.Errorf("decoder: %s", p)
	}
	p, _ = judge(ch, &LogtestResult{Decoder: "json", Rule: &LogtestRule{ID: 5715, Level: 3, Groups: []string{"syslog", "sshd"}}}, 117000)
	if !strings.Contains(p, "another rule (5715, level 3)") || strings.Contains(p, "sshd") {
		t.Errorf("rule: %s", p)
	}
	// The expected rule with a group the pack doesn't have: the groups
	// are named from the shipped vector, the answer's only counted
	secret := "AKIAIOSFODNN7EXAMPLE"
	groups := append(append([]string(nil), ch.v.Groups...), secret)
	p, _ = judge(ch, &LogtestResult{Decoder: "json", Rule: &LogtestRule{ID: 117000 + ch.v.Offset, Level: ch.v.Level, Groups: groups}}, 117000)
	if p == "" || strings.Contains(p, secret) || !strings.Contains(p, fmt.Sprintf("other groups (%d)", len(groups))) ||
		!strings.Contains(p, strings.Join(ch.v.Groups, ",")) {
		t.Errorf("unexpected group: %s", p)
	}
}

// Warnings without ids (two 1103s) are told apart by how many there are.
func TestWarningsCompareByCount(t *testing.T) {
	missing := Warning{Code: 1103, IDs: []int{}}
	before := warnCounts([]Warning{missing})
	if got := newWarnings(before, []Warning{missing, missing}, 117000); len(got) != 1 {
		t.Errorf("new: %+v", got)
	}
	if got := newWarnings(before, []Warning{missing}, 117000); len(got) != 0 {
		t.Errorf("same: %+v", got)
	}
}

// A pack rule whose stock parent is gone is left out; a site rule whose
// parent is a pack rule, or a pack rule whose parent is one of the pack's,
// still stops the change, and so does anything in a removal (base 0).
func TestOnlyAPackRuleWithoutItsStockParentIsLeftOut(t *testing.T) {
	gone := []Warning{{Code: 7617, IDs: []int{2946, 117911}}, {Code: 7619, IDs: []int{117911}}}
	if got := newWarnings(nil, gone, 117000); len(got) != 0 {
		t.Errorf("stock parent: %+v", got)
	}
	if got := newWarnings(nil, gone, 0); len(got) != 2 {
		t.Errorf("in a removal: %+v", got)
	}
	site := []Warning{{Code: 7617, IDs: []int{117575, 100100}}, {Code: 7619, IDs: []int{100100}}}
	if got := newWarnings(nil, site, 117000); len(got) != 2 {
		t.Errorf("site rule: %+v", got)
	}
	ours := []Warning{{Code: 7617, IDs: []int{117094, 117908}}, {Code: 7619, IDs: []int{117908}}}
	if got := newWarnings(nil, ours, 117000); len(got) != 2 {
		t.Errorf("pack parent: %+v", got)
	}
}

// The run's audit entry that can't be written is reported in the run.
func TestAnAuditEntryThatFailsIsReported(t *testing.T) {
	_, m, s, c := packWorld(t, "4.14.11")
	m.audit.fail = true
	run := install(t, s, c.ID)
	if run.Result != PackInstalled || run.AuditWritten || run.AuditError == "" {
		t.Fatalf("run:%s", dump(run))
	}
}

// The rule id base is a setting of the connection; an installed pack of
// another base, or a file of the pack with another base, is refused.
func TestTheBaseIsASetting(t *testing.T) {
	_, m, s, c := packWorld(t, "4.14.11")
	if _, _, err := s.Update(t.Context(), c.ID, Input{PackBase: ptr(119500)}); err == nil {
		t.Error("a base whose ids leave Wazuh's range was taken")
	}
	if _, _, err := s.Update(t.Context(), c.ID, Input{PackBase: ptr(101000)}); err != nil {
		t.Fatal(err)
	}
	m.base = 101000
	if run := install(t, s, c.ID); run.Result != PackInstalled || !bytes.Contains(m.file("rules", pack.RulesFile), []byte(`<rule id="101063"`)) {
		t.Fatalf("run:%s", dump(run))
	}
	if _, _, err := s.Update(t.Context(), c.ID, Input{PackBase: ptr(117000)}); err != nil {
		t.Fatal(err)
	}
	if run := install(t, s, c.ID); run.Result != PackRefused || !strings.Contains(dump(run), "start at 101000") {
		t.Errorf("run:%s", dump(run))
	}
	_, m, s, c = packWorld(t, "4.14.11")
	p, _ := pack.Generate(pack.Options{Base: 101000})
	f, _ := p.File(pack.RulesFile)
	m.set("rules", pack.RulesFile, f.Data)
	if run := install(t, s, c.ID); run.Result != PackRefused || !strings.Contains(dump(run), "rule ids from 101000") {
		t.Errorf("run:%s", dump(run))
	}
}

// The role deletes only the pack's own rule and decoder files, reads
// every rule file (for the parents of a site rule) and the pack's lists,
// and never deletes a list or writes the manager's configuration. A role
// that still deletes every file is named.
func TestTheRoleIsNarrowedToThePacksFiles(t *testing.T) {
	roles := V4Roles()
	var files []string
	for _, p := range roles.API.Permissions {
		if strings.Contains(p.Resource, ":file:") {
			files = append(files, p.String())
		}
		if p.Action == "manager:update_config" || p.Action == "lists:delete" {
			t.Errorf("the role has %s", p.Action)
		}
	}
	want := []string{"rules:read on rule:file:*"}
	var lists []string
	for _, f := range shipped(t).Files {
		switch f.Dir {
		case "etc/rules":
			want = append(want, "rules:delete on rule:file:"+f.Name)
		case "etc/lists":
			lists = append(lists, f.Name)
		}
	}
	for _, f := range shipped(t).Files {
		if f.Dir == "etc/decoders" {
			want = append(want, "decoders:read on decoder:file:"+f.Name, "decoders:delete on decoder:file:"+f.Name)
		}
	}
	for _, l := range lists {
		want = append(want, "lists:read on list:file:"+l)
	}
	if !slices.Equal(files, want) {
		t.Errorf("file permissions %v", files)
	}
	f := newFake(t)
	var answer map[string]any
	_ = json.Unmarshal(load(t, "me_policies").Body, &answer)
	data := answer["data"].(map[string]any)
	data["rules:delete"] = map[string]any{"rule:file:*": "allow"}
	wideAnswer, _ := json.Marshal(answer)
	f.handle = func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
		if r.URL.Path == "/security/users/me/policies" {
			f.reply(w, recorded{Status: 200, Body: wideAnswer})
			return true
		}
		return false
	}
	s := testService(t, nil)
	c := connect(t, s, f)
	res, err := s.Test(t.Context(), c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if st := stagesOf(res)["api.role_scope"]; st.State != StateWarning || !strings.Contains(st.Message, "rules:delete on rule:file:*") {
		t.Errorf("role scope: %+v", st)
	}
}

// A column another instance added a moment ago is no error: the add that
// loses the race still counts.
func TestColumnsAreAddedOnce(t *testing.T) {
	s := testService(t, nil)
	if err := addColumn(t.Context(), s.o.DB, "wazuh_connections", "pack_state", "TEXT NOT NULL DEFAULT ''"); err != nil {
		t.Errorf("adding a column that is there: %v", err)
	}
	if err := addColumn(t.Context(), s.o.DB, "wazuh_connections", "pack_bogus", "TEXT NOT NULL DEFAULT ''"); err != nil {
		t.Errorf("adding a new column: %v", err)
	}
}

// Wazuh's warnings are read by their numbers only.
func TestWarningsAreReadByNumber(t *testing.T) {
	got := parseWarnings("(7617): Signature ID '117575' was not found and will be ignored in the 'if_sid' option of rule '100100'., (7619): Empty 'if_sid' value. Rule '100100' will be ignored.")
	if len(got) != 2 || got[0].Key() != "7617:117575:100100" || got[1].Key() != "7619:100100" ||
		got[0].Message != "Rule 100100 hangs on rule 117575, which is not there: Wazuh drops it." {
		t.Errorf("%+v", got)
	}
	if got := parseWarnings("INFO: (7202): Session initialized with token 'deadbeef'"); len(got) != 0 {
		t.Errorf("session note read as a warning: %+v", got)
	}
}

// The spot check covers every category, the cases of the generator and
// the syslog decoder.
func TestTheSpotCheckCoversThePack(t *testing.T) {
	checks, err := spotChecks(shipped(t))
	if err != nil {
		t.Fatal(err)
	}
	cases, syslog := map[string]bool{}, 0
	for _, ch := range checks {
		cases[ch.v.Case] = true
		if ch.mode == pack.ModeSyslog {
			syslog++
		}
	}
	for _, c := range []string{pack.CaseRow, pack.CaseNearMiss, pack.CaseRegex, pack.CaseNoAction, pack.CaseNoType, pack.CaseForeign, pack.CaseTag, pack.CaseNUL} {
		if !cases[c] {
			t.Errorf("no check of case %s", c)
		}
	}
	if syslog < 3 || len(checks) < 25 || len(checks) > 50 {
		t.Errorf("%d checks, %d as syslog", len(checks), syslog)
	}
}

// A setup on a connection whose role a NeoDesk of before made, with
// lists:delete on the pack's lists, takes that action away.
func TestASetupTakesListDeletesAway(t *testing.T) {
	_, sec, s := setupWorld(t)
	f := newFake(t)
	f.handle = sec.handle(f)
	c := connectFor(t, s, f)
	mustSetUp(t, s, c.ID)
	actionsOf := func(p *secPolicy) []string {
		var out []string
		raw, _ := json.Marshal(p.body["actions"])
		_ = json.Unmarshal(raw, &out)
		return out
	}
	sec.mu.Lock()
	widened := 0
	for _, p := range sec.policies {
		if slices.Contains(actionsOf(p), "lists:read") {
			p.body["actions"] = append(actionsOf(p), "lists:delete")
			widened++
		}
	}
	sec.mu.Unlock()
	if widened == 0 {
		t.Fatal("no policy reads the lists")
	}
	mustSetUp(t, s, c.ID)
	sec.mu.Lock()
	defer sec.mu.Unlock()
	role := sec.roles[connOf(t, s, c.ID).APIUser]
	for _, p := range sec.policies {
		if slices.Contains(role.policies, p.id) && slices.Contains(actionsOf(p), "lists:delete") {
			t.Errorf("the role still deletes lists: %v", p.body)
		}
	}
}

// The role fits the version: manager:restart only from 4.13, where the
// reload needs it; never cluster:restart.
func TestTheRoleFitsTheVersion(t *testing.T) {
	has := func(v Version, action string) bool {
		for _, p := range v4Roles("x", v).API.Permissions {
			if p.Action == action {
				return true
			}
		}
		return false
	}
	if has(V(4, 10, 5), "manager:restart") || !has(V(4, 13, 0), "manager:restart") || !has(V(4, 14, 11), "manager:restart") || has(Version{}, "manager:restart") {
		t.Error("manager:restart is not exactly from 4.13 on")
	}
	if has(V(4, 14, 11), "cluster:restart") {
		t.Error("the role restarts cluster nodes")
	}
}

// A setup on a manager before 4.13 takes manager:restart off an existing
// role; one on 4.13 or later adds it back.
func TestASetupFitsTheRoleToTheVersion(t *testing.T) {
	_, sec, s := setupWorld(t)
	f := newFake(t)
	f.handle = sec.handle(f)
	c := connectFor(t, s, f)
	restarts := func() bool {
		sec.mu.Lock()
		defer sec.mu.Unlock()
		role := sec.roles[connOf(t, s, c.ID).APIUser]
		if role == nil {
			t.Fatal("no role")
		}
		for _, p := range sec.policies {
			raw, _ := json.Marshal(p.body["actions"])
			if slices.Contains(role.policies, p.id) && strings.Contains(string(raw), `"manager:restart"`) {
				return true
			}
		}
		return false
	}
	setVersion := func(v string) {
		if _, err := s.o.DB.Exec(t.Context(), `UPDATE wazuh_connections SET version = ? WHERE id = ?`, v, c.ID); err != nil {
			t.Fatal(err)
		}
	}
	// Before any test the setup reads the version itself (the recorded
	// manager is 4.14.11)
	setVersion("")
	mustSetUp(t, s, c.ID)
	if !restarts() {
		t.Fatal("a setup before any test gave no manager:restart on 4.14")
	}
	setVersion("4.14.11")
	mustSetUp(t, s, c.ID)
	if !restarts() {
		t.Fatal("a 4.14 setup gave no manager:restart")
	}
	setVersion("4.10.5")
	mustSetUp(t, s, c.ID)
	if restarts() {
		t.Error("a 4.10 setup left manager:restart in the role")
	}
	setVersion("4.13.0")
	mustSetUp(t, s, c.ID)
	if !restarts() {
		t.Error("a setup after the upgrade to 4.13 didn't add manager:restart")
	}
}

// From 4.13 an install whose user can't reload analysisd says which
// permission is missing and that a setup adds it, and writes nothing.
func TestAnInstallNamesAMissingReloadPermission(t *testing.T) {
	f, m, s, c := packWorld(t, "4.14.11")
	var answer map[string]any
	_ = json.Unmarshal(load(t, "me_policies").Body, &answer)
	delete(answer["data"].(map[string]any), "manager:restart")
	narrow, _ := json.Marshal(answer)
	inner := f.handle
	f.handle = func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		if r.URL.Path == "/security/users/me/policies" {
			f.reply(w, recorded{Status: 200, Body: narrow})
			return true
		}
		return inner(w, r, body)
	}
	run := install(t, s, c.ID)
	if run.Result != PackRefused || !strings.Contains(run.Error, "manager:restart") || !strings.Contains(run.Error, "setup") {
		t.Fatalf("run:%s", dump(run))
	}
	if _, writes := m.counts(); writes != 0 {
		t.Errorf("wrote %v", m.wrote())
	}
}

// grantListPack has the connection's user hold the permissions of the
// files listPack adds, as a setup for that pack would grant them.
func grantListPack(t *testing.T, f *fake) {
	t.Helper()
	var answer map[string]any
	_ = json.Unmarshal(load(t, "me_policies").Body, &answer)
	data := answer["data"].(map[string]any)
	data["rules:delete"].(map[string]any)["rule:file:0013-neodesk_test.xml"] = "allow"
	data["lists:read"].(map[string]any)["list:file:neodesk-test-list"] = "allow"
	wide, _ := json.Marshal(answer)
	inner := f.handle
	f.handle = func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		if r.URL.Path == "/security/users/me/policies" {
			f.reply(w, recorded{Status: 200, Body: wide})
			return true
		}
		return inner(w, r, body)
	}
}

// An install whose user lacks the permissions of files a newer pack has
// (a connection set up before them) is refused before it reads anything,
// names the permissions and says to run the setup again (NeedsSetup).
func TestAnInstallAsksForTheSetupWhenTheRoleLacksAFile(t *testing.T) {
	f, m, s, c := packWorld(t, "4.14.11")
	var answer map[string]any
	_ = json.Unmarshal(load(t, "me_policies").Body, &answer)
	data := answer["data"].(map[string]any)
	for _, action := range []string{"decoders:read", "decoders:delete"} {
		delete(data[action].(map[string]any), "decoder:file:"+pack.DeviceDecodersFile)
	}
	delete(data["rules:delete"].(map[string]any), "rule:file:"+pack.EndpointFile)
	narrow, _ := json.Marshal(answer)
	inner := f.handle
	f.handle = func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		if r.URL.Path == "/security/users/me/policies" {
			f.reply(w, recorded{Status: 200, Body: narrow})
			return true
		}
		return inner(w, r, body)
	}
	run := install(t, s, c.ID)
	if run.Result != PackRefused || !run.NeedsSetup || !strings.Contains(run.Error, "setup again") ||
		!strings.Contains(run.Error, "decoders:read on decoder:file:"+pack.DeviceDecodersFile) ||
		!strings.Contains(run.Error, "rules:delete on rule:file:"+pack.EndpointFile) {
		t.Fatalf("run:%s", dump(run))
	}
	if _, writes := m.counts(); writes != 0 {
		t.Errorf("wrote %v", m.wrote())
	}
}

// A rule Wazuh leaves out because a rule of its own it hangs on is
// missing (an endpoint rule on 4.10.5, which has no 2946: warnings 7617
// and 7619, as 4.10.5 prints them) doesn't stop the install; the run
// lists it with the rule it needs. So does a rule that lost only one of
// its stock parents (7617 alone): it still answers the others.
func TestAnInstallNamesTheRulesWazuhLeftOut(t *testing.T) {
	_, m, s, c := packWorld(t, "4.14.11")
	m.missingStock = []string{"(7617): Signature ID '2946' was not found and will be ignored in the 'if_sid' option of rule '117911'.",
		"(7619): Empty 'if_sid' value. Rule '117911' will be ignored.",
		"(7617): Signature ID '63103' was not found and will be ignored in the 'if_sid' option of rule '117912'."}
	run := install(t, s, c.ID)
	want := []PackLeftOut{{RuleID: 117911, NeedsID: 2946}, {RuleID: 117912, NeedsID: 63103}}
	if run.Result != PackInstalled || !slices.Equal(run.LeftOut, want) {
		t.Fatalf("run:%s", dump(run))
	}
	if st := stage(run, PackStageWarnings, "117911"); st == nil || st.State != StateWarning || !strings.Contains(st.Message, "leaves out rule 117911") || !strings.Contains(st.Message, "2946") {
		t.Errorf("stage %+v", st)
	}
	if st := stage(run, PackStageWarnings, "117912"); st == nil || st.State != StateWarning || !strings.Contains(st.Message, "answers without") || !strings.Contains(st.Message, "63103") {
		t.Errorf("stage %+v", st)
	}
}

// Putting files back leaves a file that now stands under a snapshotted
// name without the pack's header: the snapshot stays, and the run names
// the file and what to do.
func TestRestoreLeavesAFileWithoutTheHeader(t *testing.T) {
	_, m, s, c := packWorld(t, "4.14.11")
	m.set("rules", pack.RulesFile, older(t))
	s.crashAt = crashBetween
	if _, err := s.StartPackInstall(t.Context(), c.ID, olga); err != nil {
		t.Fatal(err)
	}
	s.runs.Wait()
	s.crashAt = ""
	// The decoder file was absent before the run: putting back would
	// delete what stands there now
	foreign := []byte("<decoder name=\"site\"><prematch>x</prematch></decoder>\n")
	m.set("decoders", pack.DecodersFile, foreign)
	expireLease(t, s)
	s.RecoverPackRuns(t.Context())
	run := record(t, s, c.ID)
	if !bytes.Equal(m.file("decoders", pack.DecodersFile), foreign) {
		t.Fatal("the job touched a file without the pack's header")
	}
	if connOf(t, s, c.ID).PackSnapshot == "" || run.State != RunRunning || !strings.Contains(strings.Join(run.ToRestore, " "), pack.DecodersFile) {
		t.Fatalf("run:%s %v", dump(run), run.ToRestore)
	}
	if st, _ := s.PackStatus(t.Context(), c.ID, false); !st.Interrupted || st.Run.RestoreSince == 0 {
		t.Errorf("status: %+v", st)
	}
}

// The three numbers of the lease in one place: a request sent right after
// a confirmation ends before the lease can run out, also when the next
// renewal fails.
func TestTheLeaseFencesByTime(t *testing.T) {
	d := defaultPackTiming
	if !d.fenced() || d.request > requestTimeout || d.margin <= 0 {
		t.Errorf("lease %v, renewal every %v (%v each), request %v, margin %v", d.lease, d.renew, d.renewTimeout, d.request, d.margin)
	}
	d.request = d.lease
	if d.fenced() {
		t.Error("a request as long as the lease counts as fenced")
	}
}

// A run that can't confirm its lease (renewals fail, the process pauses)
// sends nothing more once its last confirmation is too old: another
// instance's recovery job puts the files back, and the stale run doesn't
// change them afterwards. The pause is a step of both clocks, the
// database's (the lease's end) and the run's own, so no machine is too slow
// for it.
func TestAStaleRunSendsNothingAfterRecovery(t *testing.T) {
	_, m, a, c := packWorld(t, "4.14.11")
	b := New(a.o)
	m.set("rules", pack.RulesFile, older(t))
	var calls, paused atomic.Int64
	var stale atomic.Bool
	stopped, release := make(chan struct{}), make(chan struct{})
	a.renewFails = stale.Load
	a.pausedFor = func() time.Duration { return time.Duration(paused.Load()) }
	a.beforeMutation = func() {
		// The first change of a rule file: from here the renewals fail and
		// the process pauses past its lease
		if calls.Add(1) == 7 {
			stale.Store(true)
			close(stopped)
			<-release
		}
	}
	if _, err := a.StartPackInstall(t.Context(), c.ID, olga); err != nil {
		t.Fatal(err)
	}
	<-stopped
	pause := func(d time.Duration) {
		t.Helper()
		paused.Add(int64(d))
		if _, err := a.o.DB.Exec(t.Context(), `UPDATE wazuh_pack_lease SET until_ms = until_ms - ?`, d.Milliseconds()); err != nil {
			t.Fatal(err)
		}
	}
	// The lease ran out, its margin didn't: the job leaves the run alone
	pause(a.timing.lease + time.Second)
	b.RecoverPackRuns(t.Context())
	if record(t, b, c.ID).Recovered {
		t.Fatal("the job took the lease within its margin")
	}
	pause(a.timing.margin)
	b.RecoverPackRuns(t.Context())
	if !record(t, b, c.ID).Recovered || !bytes.Equal(m.file("rules", pack.RulesFile), older(t)) {
		t.Fatalf("the job didn't put the files back:%s", dump(record(t, b, c.ID)))
	}
	_, writes := m.counts()
	close(release)
	a.runs.Wait()
	if _, w := m.counts(); w != writes {
		t.Errorf("the stale run wrote after the recovery: %v", m.wrote()[writes:])
	}
	if !bytes.Equal(m.file("rules", pack.RulesFile), older(t)) || m.file("decoders", pack.DecodersFile) != nil {
		t.Error("the files of before are not what the manager has")
	}
}

// A run that left its snapshot and gave up its lease (its restore was
// blocked until its request timed out) blocks a new run on every
// connection, also another connection to the same manager on another
// instance.
func TestALeftSnapshotBlocksEveryConnection(t *testing.T) {
	f, m, a, c := packWorld(t, "4.14.11")
	b := New(a.o)
	// A request that hangs ends after two seconds; the lease is the long
	// one, so a slow machine doesn't end the run before its restore
	a.timing.request, a.timing.tail = 2*time.Second, 10*time.Second
	m.set("rules", pack.RulesFile, older(t))
	m.failReload = 1
	var calls atomic.Int32
	a.beforeMutation = func() {
		// After the reload failed: every change of the restore hangs
		if calls.Add(1) == 10 {
			m.mu.Lock()
			m.block = make(chan struct{})
			m.mu.Unlock()
		}
	}
	run := install(t, a, c.ID)
	if run.State != RunRunning || connOf(t, a, c.ID).PackSnapshot == "" {
		t.Fatalf("run:%s", dump(run))
	}
	c2 := connectFor(t, b, f)
	if _, err := b.StartPackInstall(t.Context(), c2.ID, olga); !errors.Is(err, ErrPackBusy) {
		t.Fatalf("a run on the other connection: %v", err)
	}
	if _, err := a.StartPackUninstall(t.Context(), c.ID, olga); !errors.Is(err, ErrPackBusy) {
		t.Fatalf("a run on the same connection: %v", err)
	}
}

// A start another setup holds up is busy; one the database refuses says
// what went wrong.
func TestAPackStartTellsBusyFromADatabaseError(t *testing.T) {
	_, _, s, c := packWorld(t, "4.14.11")
	if err := claimSetup(t.Context(), s.o.DB, c.ID, "setup", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartPackInstall(t.Context(), c.ID, olga); !errors.Is(err, ErrBusy) {
		t.Errorf("while a setup runs: %v", err)
	}
	releaseSetup(t.Context(), s.o.DB, c.ID, "setup")
	if _, err := s.o.DB.Exec(t.Context(), `CREATE TRIGGER no_claim BEFORE UPDATE OF setup_claim_token ON wazuh_connections
		BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartPackInstall(t.Context(), c.ID, olga); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Errorf("a refused write: %v", err)
	}
}

// An address change that read the row before a run left its snapshot is
// refused by its own write; a setup and a deletion are refused by their
// claim.
func TestASnapshotHoldsTheConnection(t *testing.T) {
	_, _, s, c := packWorld(t, "4.14.11")
	s.beforeSettingsWrite = func() {
		if _, err := s.o.DB.Exec(t.Context(), `UPDATE wazuh_connections SET pack_snapshot = 'sealed' WHERE id = ?`, c.ID); err != nil {
			t.Error(err)
		}
	}
	if _, _, err := s.Update(t.Context(), c.ID, Input{APIURL: ptr("https://other.example:55000"), APIUser: ptr("x"), APIPassword: ptr("Other-Passw0rd.")}); !errors.Is(err, ErrPackInWork) {
		t.Errorf("address change: %v", err)
	}
	s.beforeSettingsWrite = nil
	if after := connOf(t, s, c.ID); after.APIURL == "https://other.example:55000" {
		t.Error("the address changed")
	}
	if _, err := s.SetUp(t.Context(), c.ID, admin); !errors.Is(err, ErrPackInWork) {
		t.Errorf("setup: %v", err)
	}
	if _, _, err := s.Delete(t.Context(), c.ID, AdminLogin{}); !errors.Is(err, ErrPackInWork) {
		t.Errorf("delete: %v", err)
	}
}

// A connection whose organization is gone keeps its row while a run left
// files to put back, and the recovery job puts them back with the stored
// connection.
func TestAnOrphanedConnectionIsRecovered(t *testing.T) {
	_, m, s, c := packWorld(t, "4.14.11")
	m.set("rules", pack.RulesFile, older(t))
	s.crashAt = crashBetween
	if _, err := s.StartPackInstall(t.Context(), c.ID, olga); err != nil {
		t.Fatal(err)
	}
	s.runs.Wait()
	s.crashAt = ""
	// A day later: the organization is gone, and the stopped run's claim
	// ran out long ago
	if _, err := s.o.DB.Exec(t.Context(), `CREATE TABLE IF NOT EXISTS organizations (id TEXT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	long := s.o.Now().Add(-48 * time.Hour).UnixMilli()
	if _, err := s.o.DB.Exec(t.Context(), `UPDATE wazuh_connections SET scope = ?, org_id = 'gone', org_missing_since_ms = ?, setup_claim_until_ms = 0 WHERE id = ?`,
		ScopeOrganization, long, c.ID); err != nil {
		t.Fatal(err)
	}
	expireLease(t, s)
	s.PruneOrganizations(t.Context())
	if _, err := s.Connection(t.Context(), c.ID); err != nil {
		t.Fatalf("the prune deleted the connection: %v", err)
	}
	s.RecoverPackRuns(t.Context())
	if run := record(t, s, c.ID); !run.Restored || connOf(t, s, c.ID).PackSnapshot != "" || !bytes.Equal(m.file("rules", pack.RulesFile), older(t)) {
		t.Fatalf("after the job:%s", dump(run))
	}
	s.PruneOrganizations(t.Context())
	if _, err := s.Connection(t.Context(), c.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("the prune kept the connection after the recovery: %v", err)
	}
}

// The snapshot goes only after the configuration validated: a validation
// that doesn't answer, or answers that it doesn't load, keeps it for the
// next round. A manager that stays down keeps it too, and the status says
// since when.
func TestTheSnapshotGoesOnlyAfterAValidation(t *testing.T) {
	_, m, s, c := packWorld(t, "4.14.11")
	m.set("rules", pack.RulesFile, older(t))
	s.crashAt = crashBetween
	if _, err := s.StartPackInstall(t.Context(), c.ID, olga); err != nil {
		t.Fatal(err)
	}
	s.runs.Wait()
	s.crashAt = ""
	answers := []struct {
		name string
		fail func(r *http.Request) (int, string, bool)
	}{
		{"the manager is down", func(*http.Request) (int, string, bool) { return 503, `{"title":"down"}`, true }},
		{"validation doesn't answer", func(r *http.Request) (int, string, bool) {
			return 500, `{"title":"x"}`, r.URL.Path == "/manager/configuration/validation"
		}},
		{"validation fails", func(r *http.Request) (int, string, bool) {
			raw, _ := json.Marshal(items(nil, []any{failedItem(1908, "upstream words", "manager")}))
			return 200, string(raw), r.URL.Path == "/manager/configuration/validation"
		}},
	}
	var since httpx.MilliTime
	for _, a := range answers {
		m.mu.Lock()
		m.fail = a.fail
		m.mu.Unlock()
		expireLease(t, s)
		s.RecoverPackRuns(t.Context())
		run := record(t, s, c.ID)
		if connOf(t, s, c.ID).PackSnapshot == "" || run.State != RunRunning || run.RestoreSince == 0 || len(run.ToRestore) == 0 {
			t.Fatalf("%s:%s", a.name, dump(run))
		}
		if since != 0 && run.RestoreSince != since {
			t.Errorf("%s: since %v, was %v", a.name, run.RestoreSince, since)
		}
		since = run.RestoreSince
	}
	m.mu.Lock()
	m.fail = nil
	m.mu.Unlock()
	expireLease(t, s)
	s.RecoverPackRuns(t.Context())
	if run := record(t, s, c.ID); !run.Restored || connOf(t, s, c.ID).PackSnapshot != "" {
		t.Fatalf("after the manager answered:%s", dump(run))
	}
	// However often the job tried, it was one run
	for name, n := range gather(t, s.Collector()) {
		if strings.HasPrefix(name, "neodesk_wazuh_pack_runs_total") && (n != 1 || !strings.Contains(name, `result="restored"`)) {
			t.Errorf("%s = %v", name, n)
		}
	}
}

// While a failed terminal write is followed by putting files back, no
// write says that the run ended.
func TestNoProgressSaysTheRunEnded(t *testing.T) {
	_, m, s, c := packWorld(t, "4.14.11")
	m.set("rules", pack.RulesFile, older(t))
	s.failTerminal = 1
	var seen []string
	var calls atomic.Int32
	s.beforeMutation = func() {
		// The restore's changes (after the nine of the install)
		if calls.Add(1) > 9 {
			if run := connOf(t, s, c.ID).PackRun; run != nil && run.End != nil {
				seen = append(seen, run.End.Result)
			}
		}
	}
	run := install(t, s, c.ID)
	if run.Result != PackFailed || !run.Restored || calls.Load() <= 9 {
		t.Fatalf("run (%d changes):%s", calls.Load(), dump(run))
	}
	if len(seen) > 0 {
		t.Errorf("the record said the run ended (%v) while it put the files back", seen)
	}
}

// A terminal write that went through but whose answer got lost is read
// back: the run is installed and nothing is undone.
func TestATerminalWriteIsReadBack(t *testing.T) {
	_, m, s, c := packWorld(t, "4.14.11")
	s.loseTerminalAnswer = 1
	run := install(t, s, c.ID)
	if run.Result != PackInstalled || run.Restored || !bytes.Equal(m.file("rules", pack.RulesFile), shippedFile(t, pack.RulesFile)) {
		t.Fatalf("run:%s", dump(run))
	}
	if n := m.audit.count(runMark(run.ID)); n != 1 {
		t.Errorf("%d audit entries", n)
	}
}

// NeoDesk stopping between the terminal write and the audit entry: the
// job writes the entry, once; an entry found in the audit log isn't
// written again.
func TestAnOwedAuditEntryIsWrittenOnce(t *testing.T) {
	_, m, s, c := packWorld(t, "4.14.11")
	s.crashAt = crashTerminal
	if _, err := s.StartPackInstall(t.Context(), c.ID, olga); err != nil {
		t.Fatal(err)
	}
	s.runs.Wait()
	s.crashAt = ""
	run := record(t, s, c.ID)
	if run.Result != PackInstalled || run.AuditWritten || m.audit.count(runMark(run.ID)) != 0 {
		t.Fatalf("after the stop:%s", dump(run))
	}
	if _, err := s.StartPackInstall(t.Context(), c.ID, olga); !errors.Is(err, ErrPackBusy) {
		t.Errorf("a new run while an entry is owed: %v", err)
	}
	expireLease(t, s)
	s.RecoverPackRuns(t.Context())
	s.RecoverPackRuns(t.Context())
	if n := m.audit.count(runMark(run.ID)); n != 1 || !record(t, s, c.ID).AuditWritten {
		t.Fatalf("%d entries after the job", n)
	}
	if !strings.Contains(m.audit.all(), "7/7 198.51.100.7 wazuh_pack_installed|") {
		t.Errorf("audit: %s", m.audit.all())
	}
	// The entry is in the log but the record of it was lost: not again
	if _, err := s.o.DB.Exec(t.Context(), `UPDATE wazuh_connections SET pack_audit = '' WHERE id = ?`, c.ID); err != nil {
		t.Fatal(err)
	}
	expireLease(t, s)
	s.RecoverPackRuns(t.Context())
	if n := m.audit.count(runMark(run.ID)); n != 1 || !record(t, s, c.ID).AuditWritten {
		t.Errorf("%d entries after the second job", n)
	}
}

// Putting files back starts its window after a rate limit Wazuh set has
// ended: a 429 longer than the window doesn't eat it.
func TestRestoreWaitsOutARateLimit(t *testing.T) {
	_, m, s, c := packWorld(t, "4.14.11")
	s.timing.tail, s.timing.request = time.Second, 500*time.Millisecond
	m.set("rules", pack.RulesFile, older(t))
	m.mu.Lock()
	m.limit["PUT /rules/files/"+pack.RulesFile] = 2
	m.mu.Unlock()
	run := install(t, s, c.ID)
	if run.Result != PackFailed || !run.Restored || !bytes.Equal(m.file("rules", pack.RulesFile), older(t)) || m.file("decoders", pack.DecodersFile) != nil {
		t.Fatalf("run:%s", dump(run))
	}
}

// A reload answer that doesn't carry the manager's own item is no proof
// that analysisd reloaded: the run puts the files back.
func TestAReloadWithoutAnAnswerFails(t *testing.T) {
	_, m, s, c := packWorld(t, "4.14.11")
	m.set("rules", pack.RulesFile, older(t))
	once := true
	m.fail = func(r *http.Request) (int, string, bool) {
		if r.URL.Path == "/manager/analysisd/reload" && once {
			once = false
			raw, _ := json.Marshal(items(nil, nil))
			return 200, string(raw), true
		}
		return 0, "", false
	}
	run := install(t, s, c.ID)
	if run.Result != PackFailed || !run.Restored || !bytes.Equal(m.file("rules", pack.RulesFile), older(t)) {
		t.Fatalf("run:%s", dump(run))
	}
}

// An entry of the manager's neodesk-servers that can never match a
// session's server (upper case, an IPv6 address not in its short form) is
// named with the form that matches; the install goes on and the list
// stays as the admin wrote it.
func TestAnInstallWarnsOnServerEntriesThatNeverMatch(t *testing.T) {
	_, m, s, c := packWorld(t, "4.14.11")
	mine := []byte("neodesk:maintained\ndesk.example.com:server\nMixed.Example.org:server\n\"2001:db8::7\":relay\n" +
		"\"2001:0db8:0:0:0:0:0:7\":relay\n10.0.0.1:relay\n")
	m.mu.Lock()
	m.declared[""] = append(m.declared[""], catalogue.ListServers)
	m.mu.Unlock()
	m.set("lists", catalogue.ListServers, mine)
	run := install(t, s, c.ID)
	want := []PackListEntry{{List: catalogue.ListServers, Entry: "Mixed.Example.org", Write: "mixed.example.org"},
		{List: catalogue.ListServers, Entry: "2001:0db8:0:0:0:0:0:7", Write: "2001:db8::7"}}
	if run.Result != PackInstalled || !slices.Equal(run.ListWarnings, want) {
		t.Fatalf("warnings %v run:%s", run.ListWarnings, dump(run))
	}
	if st := stage(run, PackStageUpload, catalogue.ListServers+" Mixed.Example.org"); st == nil || st.State != StateWarning || !strings.Contains(st.Message, "mixed.example.org") {
		t.Errorf("stage %+v", st)
	}
	if !bytes.Equal(m.file("lists", catalogue.ListServers), mine) {
		t.Error("the run changed the admin's list")
	}
}
