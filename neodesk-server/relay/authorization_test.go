package relay

import (
	"context"
	"testing"
	"time"
)

func TestAuthorizationRegistryRevokeWakesWaiter(t *testing.T) {
	registry := NewAuthorizationRegistry()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	const relayUUID = "revoke-wait-uuid"
	result := make(chan bool, 1)
	go func() {
		result <- registry.WaitForAuthorization(ctx, relayUUID)
	}()

	deadline := time.Now().Add(15 * time.Second)
	for {
		registry.mu.Lock()
		_, registered := registry.waiters[relayUUID]
		registry.mu.Unlock()
		if registered {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("waiter did not register")
		}
		time.Sleep(time.Millisecond)
	}

	registry.mu.Lock()
	registry.tickets[relayUUID] = &relayAuthorization{
		initiatorID: "BANNED-WAITER",
		targetID:    "TARGET-WAITER",
		expiresAt:   time.Now().Add(time.Minute),
	}
	registry.mu.Unlock()
	registry.RevokeForPeer("BANNED-WAITER")

	select {
	case authorized := <-result:
		if authorized {
			t.Fatal("revoked waiter must not become authorized")
		}
	case <-ctx.Done():
		t.Fatal("revoke did not wake waiter")
	}
}

func TestRelayAuthWaitLimiterEnforcesGlobalAndPerIPLimits(t *testing.T) {
	limiter := newRelayAuthWaitLimiter(2, 1)
	if !limiter.acquire("198.51.100.10") {
		t.Fatal("first slot should be available")
	}
	if limiter.acquire("198.51.100.10") {
		t.Fatal("per-IP limit should reject the second slot")
	}
	if !limiter.acquire("198.51.100.11") {
		t.Fatal("second IP should use the remaining global slot")
	}
	if limiter.acquire("198.51.100.12") {
		t.Fatal("global limit should reject the third slot")
	}

	limiter.release("198.51.100.10")
	if !limiter.acquire("198.51.100.12") {
		t.Fatal("released slot should be reusable")
	}
	total, ips := limiter.snapshot()
	if total != 2 || ips != 2 {
		t.Fatalf("limiter snapshot = total %d, IPs %d; want 2, 2", total, ips)
	}
}
