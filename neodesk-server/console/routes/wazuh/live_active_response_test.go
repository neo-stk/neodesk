package wazuh_test

import (
	"cmp"
	"context"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	core "github.com/neodeskapp/neodesk/neodesk-server/console/wazuh"
)

// liveActiveResponse runs Wazuh's active response on the live agent
// through the device's routes (part of TestLiveAgents, whose agent is
// linked to the device by then): the manager offers its stock commands,
// an account without device.isolate is refused, and firewall-drop of
// an address of 192.0.2.0/24 (documentation addresses: harmless) reaches
// the agent, whose active-responses.log gains the command with the address.
func liveActiveResponse(t *testing.T, w *routetest.World, device string, version core.Version) {
	t.Helper()
	a := w.As("admin")
	path := "/api/devices/" + device + "/wazuh/active-response"
	var offer core.ActiveResponse
	data(t, a.Do("GET", path, ""), &offer)
	names := map[string]bool{}
	for _, c := range offer.Commands {
		names[c.Name] = true
	}
	if offer.State != "available" || !names["firewall-drop"] || !names["disable-account"] || !names["restart-wazuh"] {
		t.Fatalf("Wazuh %s: the offer %+v", version, offer)
	}
	// A documentation address of its own per run, and the log's lines
	// with it counted before, so a line of an earlier run never counts
	addr := "192.0.2." + strconv.Itoa(2+int(time.Now().UnixNano()%250))
	prefix := cmp.Or(os.Getenv("WZ_PREFIX"), "wz-conn")
	ranFor := func() (int, string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		out, err := liveDocker(ctx, nil, "exec", prefix+"-agent", "cat", "/var/ossec/logs/active-responses.log")
		n := 0
		for _, line := range strings.Split(string(out), "\n") {
			if strings.Contains(line, "firewall-drop") && strings.Contains(line, `"srcip":"`+addr+`"`) {
				n++
			}
		}
		return n, string(out), err
	}
	before, _, _ := ranFor()
	run := `{"command":"firewall-drop","fields":{"srcip":"` + addr + `"},"confirm":true}`
	if got := w.As("operator").Do("POST", path, run); got.Status != http.StatusForbidden {
		t.Errorf("an operator runs it: %d %s", got.Status, got.Body)
	}
	if got := a.Do("POST", path, strings.Replace(run, `"confirm":true`, `"confirm":false`, 1)); got.Status != http.StatusBadRequest {
		t.Errorf("without confirm: %d %s", got.Status, got.Body)
	}
	for bad, code := range map[string]string{"127.0.0.1": "invalid_address", "198.51.100.0/24": "invalid_address", "255.255.255.255": "invalid_address"} {
		got := a.Do("POST", path, strings.Replace(run, addr, bad, 1))
		if got.Status != http.StatusBadRequest || !strings.Contains(got.Body, `"code":"`+code+`"`) {
			t.Errorf("Wazuh %s: address %s: %d %s", version, bad, got.Status, got.Body)
		}
	}
	for _, c := range offer.Commands {
		if c.Name == "firewall-drop" && (c.Executable != "firewall-drop" || !c.Lasting) {
			t.Errorf("Wazuh %s: firewall-drop offered as %+v", version, c)
		}
		if c.Name == "restart-wazuh" && c.Lasting {
			t.Errorf("Wazuh %s: restart-wazuh offered as lasting", version)
		}
	}
	// Right after the agent is linked the manager can refuse the command
	// (an internal error while the agent connects): ask again for a minute
	sendBy := time.Now().Add(60 * time.Second)
	for {
		got := a.Do("POST", path, run)
		if got.Status == http.StatusAccepted {
			break
		}
		if got.Status != http.StatusBadGateway || !strings.Contains(got.Body, `"code":"wazuh_refused"`) || time.Now().After(sendBy) {
			t.Fatalf("Wazuh %s: run: %d %s", version, got.Status, got.Body)
		}
		time.Sleep(5 * time.Second)
	}
	deadline := time.Now().Add(90 * time.Second)
	for {
		n, out, err := ranFor()
		if err == nil && n > before {
			t.Logf("Wazuh %s: the agent ran firewall-drop for %s", version, addr)
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("Wazuh %s: the agent's active-responses.log has no new firewall-drop for %s (%v):\n%s", version, addr, err, out)
		}
		time.Sleep(3 * time.Second)
	}
}
