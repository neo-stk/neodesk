package signal

import (
	"context"
	"net"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/cluster"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
)

type quietMesh string

func (m quietMesh) Self() string { return string(m) }
func (quietMesh) Call(context.Context, string, string, []byte) ([]byte, error) {
	return nil, cluster.ErrNoPod
}
func (quietMesh) Handle(string, cluster.CallHandler) {}

// The device's answer can reach another server of the cluster than the punch
// request did: that one knows the session record too, so it can write the
// relay on it.
func TestAnotherServerKnowsTheSessionOfAPunchRequest(t *testing.T) {
	kv := cluster.NewMemKV()
	asked, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	answered, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	asked.SetCluster(quietMesh("a"), kv)
	answered.SetCluster(quietMesh("b"), kv)

	initiator := &net.UDPAddr{IP: net.IPv4(198, 51, 100, 7), Port: 40000}
	asked.storePendingRelayFor("TGT1", initiator, initiator, "", "INI1", 0, "", nil)
	asked.notePendingAttempt("TGT1", initiator, 42)

	for name, p := range map[string]*pendingUUID{
		"by address":            answered.getPendingRelay("TGT1", initiator),
		"by advertised address": answered.getPendingRelayByAdvertised("TGT1", initiator),
	} {
		if p == nil || p.initiatorID != "INI1" || p.attempt.Load() != 42 {
			t.Errorf("%s: %+v, want the session 42 of INI1", name, p)
		}
	}
}
