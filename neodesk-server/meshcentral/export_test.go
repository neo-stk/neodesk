package meshcentral

import (
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// GatewayWithAgent is a gateway for tests that need the API server as well,
// with its configuration, its database, the address of its server and an agent
// connected as peerID. Its desktops ask for their guest link every linkCheck.
func GatewayWithAgent(t *testing.T, peerID string, linkCheck time.Duration) (*Gateway, *config.Config, db.Database, string) {
	t.Helper()
	gw, srv := newTestGateway(t)
	gw.linkCheck = linkCheck
	fakeAgent(t, gw, peerID, "nodeA")
	return gw, gw.cfg, gw.db, srv.URL
}
