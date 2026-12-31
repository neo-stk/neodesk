package meshcentral

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestAgentWebSocketOriginPolicyAllowsNativeAndConfiguredOrigins(t *testing.T) {
	gw, srv := newTestGateway(t)
	gw.cfg.AllowedWSOrigins = "https://console.example.test"
	wsURL := strings.Replace(srv.URL, "http://", "ws://", 1) + "/agent.ashx"

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// MeshAgent does not send Origin, so its protocol connection must remain
	// accepted when browser origins are configured.
	native, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("native agent upgrade failed: %v", err)
	}
	native.Close(websocket.StatusNormalClosure, "")

	allowed, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"https://console.example.test"}},
	})
	if err != nil {
		t.Fatalf("configured browser origin upgrade failed: %v", err)
	}
	allowed.Close(websocket.StatusNormalClosure, "")

	denied, response, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"https://attacker.example.test"}},
	})
	if denied != nil {
		denied.Close(websocket.StatusNormalClosure, "")
	}
	if err == nil {
		t.Fatal("unconfigured browser origin upgrade unexpectedly succeeded")
	}
	if response == nil || response.StatusCode != http.StatusForbidden {
		t.Fatalf("unconfigured origin status = %v, want %d", response, http.StatusForbidden)
	}
}
