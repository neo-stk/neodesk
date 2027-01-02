//go:build wazuhtesthooks

package wazuh_test

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	core "github.com/neodeskapp/neodesk/neodesk-server/console/wazuh"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/pack"
)

const clusterList = "neodesk-critical-devices"

var clusterProbeFiles = []struct {
	kind            core.FileKind
	file, dir, text string
}{
	{core.FileLists, clusterList, "etc/lists", "listed:\n"},
	{core.FileDecoders, pack.DecodersFile, "etc/decoders", `<decoder name="ndcluster">
  <program_name>^ndcluster$</program_name>
  <plugin_decoder>JSON_Decoder</plugin_decoder>
</decoder>
`},
	{core.FileRules, pack.RulesFile, "etc/rules", `<group name="neodesk_cluster_probe,">
  <rule id="117063" level="7">
    <field name="probe_key">^plain$</field>
    <description>NeoDesk cluster probe</description>
  </rule>
  <rule id="117064" level="7">
    <field name="probe_key">^listed$</field>
    <list field="probe_key" lookup="match_key">etc/lists/neodesk-critical-devices</list>
    <description>NeoDesk cluster list probe</description>
  </rule>
</group>
`},
}

type clusterItem struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Synced  bool   `json:"synced"`
	Ruleset struct {
		List []string `json:"list"`
	} `json:"ruleset"`
}

type clusterAnswer struct {
	Error int `json:"error"`
	Data  struct {
		Items  []clusterItem `json:"affected_items"`
		Failed int           `json:"total_failed_items"`
	} `json:"data"`
}

func clusterRead(t *testing.T, a *admin, method, path string) []clusterItem {
	t.Helper()
	var answer clusterAnswer
	if err := json.Unmarshal(a.api(method, path, nil), &answer); err != nil {
		t.Fatalf("%s %s: invalid envelope", method, path)
	}
	if answer.Error != 0 || answer.Data.Failed != 0 {
		t.Fatalf("%s %s: error %d, %d failed", method, path, answer.Error, answer.Data.Failed)
	}
	return answer.Data.Items
}

// TestLivePackCluster installs and removes the pack on a cluster, and
// checks why a run ends there with the change waiting for every node: a
// fixture with both APIs up can report matching files and successful
// validation while the worker is running a different set of rules. The
// connection goes to the master's API on 4.13 and later, to the worker's
// before.
func TestLivePackCluster(t *testing.T) {
	env := liveWazuh(t)
	if env["WAZUH_WORKER_CONTAINER"] == "" {
		if os.Getenv("NEODESK_WAZUH_REQUIRED") == "1" {
			t.Fatal("the cluster test needs a two-node fixture")
		}
		t.Skip("start a cluster with up.sh start <version> <dir> --cluster")
	}
	v, ok := core.ParseVersion(env["WAZUH_VERSION"])
	if !ok {
		t.Fatal("invalid fixture version")
	}
	hot := v.AtLeast(core.V(4, 13, 0))
	masterNode, workerNode := env["WAZUH_MASTER_NODE"], env["WAZUH_WORKER_NODE"]
	if masterNode == "" || workerNode == "" {
		t.Fatal("the fixture must name both cluster nodes")
	}
	nodes := "?nodes_list=" + masterNode + "," + workerNode
	master := newAdmin(t, env)
	workerEnv := maps.Clone(env)
	workerEnv["WAZUH_MANAGER_CONTAINER"] = env["WAZUH_WORKER_CONTAINER"]
	workerEnv["WAZUH_API_URL"] = env["WAZUH_WORKER_API_URL"]
	worker := newAdmin(t, workerEnv)

	w := routetest.New(t, routetest.Options{DB: storetest.Migrated(t)})
	deps := w.Server.Deps()
	svc := deps.Wazuh
	a := w.As("admin")
	apiURL := env["WAZUH_WORKER_API_URL"]
	if hot {
		apiURL = env["WAZUH_API_URL"]
	}
	body, _ := json.Marshal(map[string]any{"name": "Wazuh cluster", "api_url": apiURL, "ca_certs": env["CA"]})
	var made struct {
		ID string `json:"id"`
	}
	data(t, a.Do("POST", base, string(body)), &made)
	path := base + "/" + made.ID
	login, _ := json.Marshal(map[string]string{"api_user": env["WAZUH_API_ADMIN_USER"], "api_password": env["WAZUH_API_ADMIN_PASSWORD"]})
	var setup core.SetupResult
	data(t, a.Do("POST", path+"/setup", string(login)), &setup)
	if !setup.OK {
		t.Fatalf("setup: %s", setup.Error)
	}
	// The API can briefly retain the old grants after setup.
	time.Sleep(5 * time.Second)
	conn, err := svc.Connection(t.Context(), made.ID)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := deps.Integrations.Box().Open("wazuh", conn.ID, "api_password", conn.APIPasswordSealed)
	if err != nil {
		t.Fatal("cannot read the fixture user's password")
	}
	narrowEnv := maps.Clone(env)
	narrowEnv["WAZUH_API_ADMIN_USER"], narrowEnv["WAZUH_API_ADMIN_PASSWORD"] = conn.APIUser, secret
	narrow := newAdmin(t, narrowEnv)
	narrow.api("GET", "/cluster/status", nil) // signs in

	// Cluster reload is absent before 4.13 and requires a permission the
	// production role does not have on later versions.
	req, err := http.NewRequestWithContext(t.Context(), "PUT", env["WAZUH_API_URL"]+"/cluster/analysisd/reload"+nodes, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+narrow.token)
	res, err := narrow.http.Do(req)
	if err != nil {
		t.Fatal("no answer from the cluster reload endpoint")
	}
	_ = res.Body.Close()
	wantStatus := http.StatusNotFound
	if hot {
		wantStatus = http.StatusForbidden
	}
	if res.StatusCode != wantStatus {
		t.Fatalf("cluster reload as NeoDesk: HTTP %d, want %d", res.StatusCode, wantStatus)
	}
	client, err := svc.Client(conn)
	if err != nil {
		t.Fatal(err)
	}
	declare(t, env, []string{clusterList}, false)
	started := time.Now()
	for _, f := range clusterProbeFiles {
		if err := client.PutFile(t.Context(), f.kind, f.file, []byte(f.text), false); err != nil {
			t.Fatalf("NeoDesk's user could not create %s: %v", f.file, err)
		}
	}
	waitClusterDisk(t, workerEnv, true)
	t.Logf("worker's rule, decoder and list matched the API uploads after %s", time.Since(started).Round(time.Second))
	for _, n := range []string{masterNode, workerNode} {
		got := clusterRead(t, narrow, "GET", "/cluster/"+n+"/configuration?section=ruleset&field=list")
		if len(got) != 1 || slices.Contains(got[0].Ruleset.List, "etc/lists/"+clusterList) != (n == masterNode) {
			t.Fatal("only the master should declare the probe list")
		}
	}
	valid := clusterRead(t, narrow, "GET", "/cluster/configuration/validation"+nodes)
	if len(valid) != 2 || !slices.ContainsFunc(valid, func(n clusterItem) bool { return n.Name == masterNode && n.Status == "OK" }) ||
		!slices.ContainsFunc(valid, func(n clusterItem) bool { return n.Name == workerNode && n.Status == "OK" }) {
		t.Fatal("validation should report OK on both nodes, even with the missing list declaration")
	}
	if log := manager(t, workerEnv, "grep -F '(7616)' /var/ossec/logs/ossec.log || true"); !strings.Contains(log, clusterList) {
		t.Fatal("worker validation did not report the missing list in ossec.log")
	}
	checkSynced := func() {
		t.Helper()
		got := clusterRead(t, narrow, "GET", "/cluster/ruleset/synchronization"+nodes)
		if len(got) != 2 || slices.ContainsFunc(got, func(n clusterItem) bool { return !n.Synced }) {
			t.Fatal("the cluster should report both sets of files as synchronized")
		}
	}
	checkSynced()
	if id, _ := worker.logtest(`{"probe_key":"listed"}`, "json"); id != 117064 {
		t.Fatalf("logtest through the worker's API: rule %d, want the master's list rule", id)
	}

	// Disk and logtest success occur before the worker starts to alert.
	addr := env["WAZUH_WORKER_SYSLOG"]
	early := clusterEvent(t, nil, addr, "plain")
	if id := clusterAlert(t, workerEnv, early, 5*time.Second); id != 0 {
		t.Fatalf("worker activated from synchronization alone: rule %d", id)
	}
	load := func() {
		t.Helper()
		if hot {
			reloaded := clusterRead(t, master, "PUT", "/cluster/analysisd/reload"+nodes)
			if len(reloaded) != 2 {
				t.Fatalf("reload acknowledged %d nodes, want 2", len(reloaded))
			}
		} else {
			restartByAdmin(t, env, master)
			restartByAdmin(t, workerEnv, worker)
			narrow.token = ""
		}
	}
	load()
	waitClusterAlert(t, env, narrow, "", "listed", 117064)
	waitClusterAlert(t, workerEnv, nil, addr, "plain", 117063)
	missing := clusterEvent(t, nil, addr, "listed")
	if id := clusterAlert(t, workerEnv, missing, 5*time.Second); id != 0 {
		t.Fatalf("worker matched a rule on an undeclared list: %d", id)
	}

	declare(t, workerEnv, []string{clusterList}, false)
	load()
	waitClusterAlert(t, workerEnv, nil, addr, "listed", 117064)

	// A synchronized deletion leaves the loaded rule active until a
	// separate reload or restart. Probe list deletion is admin-only.
	started = time.Now()
	for _, f := range clusterProbeFiles {
		if f.kind == core.FileLists {
			if code := master.rawFile("DELETE", "/lists/files/"+f.file, nil); code != 0 {
				t.Fatalf("admin list removal: error %d", code)
			}
		} else if removed, err := client.DeleteFile(t.Context(), f.kind, f.file); !removed || err != nil {
			t.Fatalf("NeoDesk's user could not remove %s: %v", f.file, err)
		}
	}
	waitClusterDisk(t, workerEnv, false)
	t.Logf("worker's rule, decoder and list disappeared after %s", time.Since(started).Round(time.Second))
	checkSynced()
	if id, _ := worker.logtest(`{"probe_key":"plain"}`, "json"); id == 117063 {
		t.Fatal("logtest matched the removed rule")
	}
	waitClusterAlert(t, workerEnv, nil, addr, "plain", 117063)

	t.Run("the pack", func(t *testing.T) {
		// The master declares every list of the pack, the worker one
		var rest []string
		for _, l := range catalogue.Lists() {
			if l.Name != clusterList {
				rest = append(rest, l.Name)
			}
		}
		declare(t, env, rest, false)
		restartByAdmin(t, env, master)
		restartByAdmin(t, workerEnv, worker)
		narrow.token = ""
		run := func(op string) (st liveStatus) {
			t.Helper()
			res := a.Do("POST", path+"/pack/"+op, "{}")
			var started struct {
				Data liveRun `json:"data"`
			}
			if res.Status != http.StatusAccepted || json.Unmarshal([]byte(res.Body), &started) != nil {
				t.Fatalf("%s: could not start a run: %d %s", op, res.Status, res.Body)
			}
			for deadline := time.Now().Add(4 * time.Minute); ; time.Sleep(500 * time.Millisecond) {
				st = liveStatus{}
				data(t, a.Do("GET", path+"/pack", ""), &st)
				if st.Run != nil && st.Run.ID == started.Data.ID && !st.Running && st.Run.AuditWritten {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("%s: the run didn't end", op)
				}
			}
			t.Logf("%s: %s, %d requests, %.1f s", op, st.Run.Result, st.Run.Requests, st.Run.Seconds)
			if st.Run.Result != core.PackRestartNeeded || st.Restart == nil || st.Restart.Loaded != "waiting" || len(st.Restart.Nodes) != 2 ||
				st.Restart.Nodes[0].Node != masterNode || !st.Restart.Nodes[0].Master || st.Restart.Nodes[1].Node != workerNode {
				t.Fatalf("%s: %+v\n%s\nwaits: %+v", op, st.Run.Error, st.Run.lines(), st.Restart)
			}
			return st
		}
		st := run("install")
		if st.Installed == nil || len(st.Installed.Partial) != 0 || len(st.Installed.Workers) != 1 || st.Installed.Workers[0].Node != workerNode ||
			slices.Contains(st.Installed.Workers[0].Lists, clusterList) || len(st.Installed.Workers[0].Lists) == 0 {
			t.Fatalf("installed: %+v", st.Installed)
		}
		if id := packAlert(t, workerEnv, addr); id == 117063 {
			t.Fatal("the worker ran the pack's rules before anyone loaded them")
		}
		// NeoDesk sees each node's restart. For a second or so after one the
		// master doesn't know the worker (error 1730): "unknown" may come
		// first, nothing else
		nodesLoaded := func(what, onMaster, onWorker string) {
			t.Helper()
			for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(time.Second) {
				st = liveStatus{}
				data(t, a.Do("GET", path+"/pack", ""), &st)
				if st.Restart == nil || len(st.Restart.Nodes) != 2 {
					t.Fatalf("%s: %+v", what, st.Restart)
				}
				m, w := st.Restart.Nodes[0].Loaded, st.Restart.Nodes[1].Loaded
				if m == onMaster && w == onWorker {
					return
				}
				// A reload takes the nodes some seconds, one after the other
				wait := func(is, want string) bool {
					return is == want || is == "unknown" || is == "waiting" && onMaster == onWorker
				}
				if !wait(m, onMaster) || !wait(w, onWorker) || time.Now().After(deadline) {
					t.Fatalf("%s: %+v", what, st.Restart)
				}
			}
		}
		restartByAdmin(t, workerEnv, worker)
		nodesLoaded("after the worker's restart", "waiting", "loaded")
		if id := packAlert(t, workerEnv, addr); id != 117063 {
			t.Fatalf("the worker raised rule %d for a session's start after its restart, want 117063", id)
		}
		restartByAdmin(t, env, master)
		nodesLoaded("after both restarts", "loaded", "loaded")
		st = liveStatus{}
		data(t, a.Do("GET", path+"/pack", ""), &st)
		if st.Restart != nil {
			t.Fatalf("the change still waits: %+v", st.Restart)
		}
		narrow.token = ""
		run("uninstall")
		if hot {
			// Each node's log says when it reloaded
			clusterRead(t, master, "PUT", "/cluster/analysisd/reload"+nodes)
			nodesLoaded("after the reload", "loaded", "loaded")
		} else {
			restartByAdmin(t, env, master)
			restartByAdmin(t, workerEnv, worker)
			nodesLoaded("after the restarts", "loaded", "loaded")
		}
		// Wazuh takes a reload at once, and the worker reloads at the end of
		// its next round of synchronization. A restart counts at once.
		id := packAlert(t, workerEnv, addr)
		for deadline := time.Now().Add(time.Minute); hot && id == 117063 && time.Now().Before(deadline); time.Sleep(time.Second) {
			id = packAlert(t, workerEnv, addr)
		}
		if id == 117063 {
			t.Fatal("the worker still runs the pack's rules after the removal was loaded")
		}
		// The status that found every node loaded was the last to show the change
		st = liveStatus{}
		data(t, a.Do("GET", path+"/pack", ""), &st)
		if st.Restart != nil {
			t.Fatalf("the removal still waits: %+v", st.Restart)
		}
	})
}

// packAlert sends the start of a session to the worker's syslog input and
// answers the rule of the worker's alert, 0 for none within 20 seconds.
func packAlert(t *testing.T, env map[string]string, addr string) int {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; {
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			t.Fatal(err)
		}
		mark := hex.EncodeToString(b[:])
		c, err := net.DialTimeout("tcp", addr, 5*time.Second)
		if err != nil {
			t.Fatal("could not connect to the worker's syslog input")
		}
		_, err = fmt.Fprintf(c, `<134>%s neodesk-host neodesk: {"integration":"neodesk","neodesk":{"schema":1,"event":{"id":"%s","type":"session.started","category":"session","action":"session_started"}}}`+"\n",
			time.Now().Format(time.Stamp), mark)
		c.Close()
		if err != nil {
			t.Fatal("could not send the event to the worker")
		}
		if id := clusterAlert(t, env, mark, 3*time.Second); id != 0 || time.Now().After(deadline) {
			return id
		}
	}
}

func waitClusterDisk(t *testing.T, env map[string]string, present bool) {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for {
		match := true
		for _, f := range clusterProbeFiles {
			path := "/var/ossec/" + f.dir + "/" + f.file
			// The cluster can remove the file between a test for it and
			// the read: a file that is gone reads as empty
			got := manager(t, env, "cat "+path+" 2>/dev/null || true")
			want := ""
			if present {
				want = f.text
			}
			match = match && got == want
		}
		if match {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the worker's probe files did not synchronize (expected present %t)", present)
		}
		time.Sleep(time.Second)
	}
}

// clusterEvent sends a nonce to the master API or the worker syslog input.
// The test checks the alert file of the node that processed the event.
func clusterEvent(t *testing.T, a *admin, addr, key string) string {
	t.Helper()
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	mark := hex.EncodeToString(b[:])
	event, _ := json.Marshal(map[string]string{"probe_key": key, "probe_nonce": mark})
	if a != nil {
		var took struct {
			Error int `json:"error"`
			Data  struct {
				Affected int `json:"total_affected_items"`
			} `json:"data"`
		}
		if err := json.Unmarshal(a.api("POST", "/events", map[string]any{"events": []string{string(event)}}), &took); err != nil ||
			took.Error != 0 || took.Data.Affected != 1 {
			t.Fatal("the master did not take the probe event")
		}
		return mark
	}
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal("could not connect to the worker's syslog input")
	}
	defer c.Close()
	_ = c.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if _, err := fmt.Fprintf(c, "<134>%s ndeventbox ndcluster: %s\n", time.Now().Format(time.Stamp), event); err != nil {
		t.Fatal("could not send the probe to the worker")
	}
	return mark
}

func clusterAlert(t *testing.T, env map[string]string, mark string, wait time.Duration) int {
	t.Helper()
	deadline := time.Now().Add(wait)
	for {
		lines, err := alertLines(t.Context(), env["WAZUH_MANAGER_CONTAINER"], mark)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range lines {
			var alert struct {
				Rule struct {
					ID int `json:"id,string"`
				} `json:"rule"`
			}
			if json.Unmarshal([]byte(line), &alert) == nil {
				return alert.Rule.ID
			}
		}
		if time.Now().After(deadline) {
			return 0
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// A worker can take a full integrity cycle before it reloads. Send a new
// event on each try so an earlier event cannot certify a later reload.
func waitClusterAlert(t *testing.T, env map[string]string, a *admin, addr, key string, want int) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		mark := clusterEvent(t, a, addr, key)
		if id := clusterAlert(t, env, mark, 3*time.Second); id == want {
			return
		} else if id != 0 {
			t.Fatalf("%s probe raised rule %d, want %d", key, id, want)
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s probe did not raise rule %d", key, want)
		}
	}
}
