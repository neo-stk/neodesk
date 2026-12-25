package api

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

func TestGuacInstructionParserHandlesFragmentedInput(t *testing.T) {
	wire := encodeGuacInstruction(guacInstruction{
		opcode: "connect",
		args:   []string{"hostname", "password", "ą"},
	})
	parser := &guacInstructionParser{}
	var got []guacInstruction
	for _, part := range []string{string(wire[:3]), string(wire[3:])} {
		instructions, err := parser.Feed([]byte(part))
		if err != nil {
			t.Fatalf("Feed: %v", err)
		}
		got = append(got, instructions...)
	}
	if len(got) != 1 || got[0].opcode != "connect" {
		t.Fatalf("parsed instructions = %#v", got)
	}
	if strings.Join(got[0].args, "|") != "hostname|password|ą" {
		t.Fatalf("parsed args = %#v", got[0].args)
	}
}

// TestGuacFieldsCountCharacters: guacd counts a field in Unicode characters,
// so both directions do.
func TestGuacFieldsCountCharacters(t *testing.T) {
	target := &db.RemoteTarget{Host: "10.9.9.9", Port: 3389, CredentialMode: "saved"}
	names := []string{"timezone", "hostname", "password", "read-only"}
	zone := "ä€🔒,Zürich"
	args := rewriteRemoteTargetConnect([]string{zone, "x", "", "false"}, names, target, "pässword", remoteTargetSecurity{}, remoteTargetLimits{readOnly: true})
	wire := encodeGuacInstruction(guacInstruction{opcode: "connect", args: args})
	if want := "7.connect,10." + zone + ",8.10.9.9.9,8.pässword,4.true;"; string(wire) != want {
		t.Fatalf("on the wire %q, want %q", wire, want)
	}
	// One byte at a time, so every character arrives in parts
	parser := &guacInstructionParser{}
	var got []guacInstruction
	for i := range wire {
		instructions, err := parser.Feed(wire[i : i+1])
		if err != nil {
			t.Fatalf("Feed: %v", err)
		}
		got = append(got, instructions...)
	}
	if len(got) != 1 || strings.Join(got[0].args, "|") != strings.Join(args, "|") {
		t.Fatalf("parsed %#v, want %q", got, args)
	}
}

// TestGuacFieldsAreText: a field guacd would read as another value than this
// server is refused, and a stored value like that is written as text.
func TestGuacFieldsAreText(t *testing.T) {
	for _, wire := range []string{"7.connect\x00,1.x;", "4.name,2.\xe4b,1.c;", "4.name,1.\xff;"} {
		if got, err := (&guacInstructionParser{}).Feed([]byte(wire)); err == nil {
			t.Errorf("%q was read as %q", wire, got)
		}
	}
	if got := string(encodeGuacInstruction(guacInstruction{opcode: "name", args: []string{"b\xe4", "c"}})); got != "4.name,2.b\uFFFD,1.c;" {
		t.Errorf("bytes that are no text: %q", got)
	}
}

// TestWholeCharactersHoldsTheCutOne: a character cut between two reads goes to
// the browser in one message.
func TestWholeCharactersHoldsTheCutOne(t *testing.T) {
	all := "4.name,3.a\U0001F512ü;"
	for cut := range len(all) {
		text, held := wholeCharacters([]byte(all[:cut]))
		rest, left := wholeCharacters(append(held, all[cut:]...))
		if !utf8.Valid(text) || string(text)+string(rest) != all || len(left) != 0 {
			t.Errorf("cut at %d: %q, %q, held back %q", cut, text, rest, left)
		}
	}
}

func TestRewriteRemoteTargetConnectPinsServerValues(t *testing.T) {
	target := &db.RemoteTarget{
		Host:           "192.168.10.5",
		Port:           3389,
		Username:       "operator",
		CredentialMode: "saved",
	}
	values := rewriteRemoteTargetConnect(
		[]string{"browser-host", "1", "browser-user", "browser-password", "true"},
		[]string{"hostname", "port", "username", "password", "ignore-cert"},
		target,
		"secret",
		remoteTargetSecurity{}, remoteTargetLimits{},
	)
	want := []string{"192.168.10.5", "3389", "operator", "secret", "false"}
	for index := range want {
		if values[index] != want[index] {
			t.Fatalf("value %d = %q, want %q", index, values[index], want[index])
		}
	}
}

func TestResolveRemoteTargetHostBlocksMetadataAndLoopback(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "::1", "169.254.169.254", "localhost", "64:ff9b::7f00:1", "64:ff9b:1::a9fe:a9fe"} {
		if _, err := resolveRemoteTargetHost(host); err == nil {
			t.Fatalf("host %q was not blocked", host)
		}
	}
}
