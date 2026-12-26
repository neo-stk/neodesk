package contract

import (
	"strings"
	"testing"
	"time"
)

// A comparing step waits for the messages its golden has, not for the ones
// another role gets, and still listens for one too many.
func TestSocketStepWaitsForTheGoldensMessages(t *testing.T) {
	cases := []struct {
		name     string
		step     Socket
		messages int
		expect   int
		quiet    time.Duration
	}{
		{"a role that gets none", Socket{Expect: 2}, 0, 0, time.Second},
		{"a role that gets fewer", Socket{Expect: 2}, 1, 1, time.Second},
		{"a longer quiet of the case stays", Socket{Expect: 1, Quiet: 2 * time.Second}, 0, 0, 2 * time.Second},
		{"a role that gets all", Socket{Expect: 2}, 2, 2, 0},
		{"recording", Socket{Expect: 2}, -1, 2, 0},
		{"waiting for the close", Socket{Expect: 1, WaitClose: true}, 0, 1, 0},
	}
	for _, c := range cases {
		got := c.step.forGolden(c.messages)
		if got.Expect != c.expect || got.Quiet != c.quiet {
			t.Errorf("%s: expects %d, quiet %s; want %d, %s", c.name, got.Expect, got.Quiet, c.expect, c.quiet)
		}
	}
}

// A message with a secret nobody captured fails the step instead of
// staying unsent.
func TestSocketStepFailsForAMessageItCannotFill(t *testing.T) {
	for _, message := range []any{"{secret:nobody}", map[string]any{"token": "{secret:nobody}"}} {
		step := &Socket{Name: "events", Send: []any{"hello", message}}
		_, err := (&Suite{}).socketAnswer(&turnSocket{}, step, newTurn(nil), "")
		if err == nil || !strings.Contains(err.Error(), "socket events, message 2: secret nobody") {
			t.Errorf("%v: error %v", message, err)
		}
	}
}
