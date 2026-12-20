package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/updater"
)

func TestKeygenBundleAndVerify(t *testing.T) {
	dir := t.TempDir()
	keyDir := filepath.Join(dir, "keys")
	var out bytes.Buffer
	if err := run([]string{"keygen", "-out", keyDir}, func(string) string { return "" }, &out); err != nil {
		t.Fatalf("keygen: %v", err)
	}
	privBytes, err := os.ReadFile(filepath.Join(keyDir, "release-signing-key.pem"))
	if err != nil {
		t.Fatal(err)
	}
	pubPath := filepath.Join(keyDir, "release-key.pub")
	if _, err := os.Stat(pubPath); err != nil {
		t.Fatal(err)
	}

	stage := filepath.Join(dir, "stage")
	if err := os.MkdirAll(filepath.Join(stage, "dist"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(stage, "appliance"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, "dist", "neodesk-server-4.2.0-linux-amd64"), []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, "appliance", "apply.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	bundlePath := filepath.Join(dir, "neodesk-appliance-4.2.0-linux-amd64.tar")
	env := func(k string) string {
		if k == "NEODESK_RELEASE_SIGNING_KEY" {
			return string(privBytes)
		}
		return ""
	}
	out.Reset()
	if err := run([]string{"bundle", "-dir", stage, "-version", "4.2.0", "-commit", strings.Repeat("a", 40), "-arch", "amd64", "-out", bundlePath}, env, &out); err != nil {
		t.Fatalf("bundle: %v", err)
	}

	out.Reset()
	if err := run([]string{"bundle-verify", "-file", bundlePath, "-arch", "amd64", "-key", pubPath}, func(string) string { return "" }, &out); err != nil {
		t.Fatalf("bundle-verify: %v", err)
	}
	if !strings.Contains(out.String(), "verified neodesk-appliance 4.2.0") {
		t.Fatalf("unexpected verify output: %s", out.String())
	}

	// Wrong public key must fail verification.
	otherPub, _, _ := ed25519.GenerateKey(nil)
	if err := run([]string{"bundle-verify", "-file", bundlePath, "-key", updater.PublicKeyBase64(otherPub)}, func(string) string { return "" }, &out); err == nil {
		t.Fatal("expected bundle-verify with wrong key to fail")
	}
}

func TestReleaseFilesIncludesVMAssetsOnlyInSumsNotManifest(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{
		"neodesk-server-linux-amd64",
		"neodesk-4.2.0-amd64.qcow2",
		"neodesk-4.2.0-amd64.ova",
		"neodesk-4.2.0-amd64.vhdx.zip",
		"neodesk-4.2.0-amd64.raw.xz",
		"neodesk-4.2.0-amd64.packages.txt",
		"neodesk-appliance-4.2.0-linux-amd64.tar",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("data-"+name), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	files, err := releaseFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(files, "\n")
	for _, want := range []string{
		"neodesk-4.2.0-amd64.qcow2",
		"neodesk-4.2.0-amd64.ova",
		"neodesk-4.2.0-amd64.vhdx.zip",
		"neodesk-4.2.0-amd64.raw.xz",
		"neodesk-4.2.0-amd64.packages.txt",
		"neodesk-appliance-4.2.0-linux-amd64.tar",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("releaseFiles missing %s (got %v)", want, files)
		}
	}

	// Verify that reBinary does NOT match VM assets, so manifest.json stays binaries-only.
	for _, nonBin := range files {
		if reBinary.MatchString(nonBin) {
			t.Errorf("reBinary unexpectedly matched VM asset %s", nonBin)
		}
	}
	// Verify SHA256SUMS includes VM assets when writeFileList runs.
	if err := writeFileList(dir, []string{"neodesk-server-linux-amd64"}, nil); err != nil {
		t.Fatal(err)
	}
	sums, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range files {
		if updater.SumOf(sums, want) == "" {
			t.Errorf("SHA256SUMS missing %s", want)
		}
	}
	// Sanity-check manifest JSON parsing rejects VM asset names as binaries (confirming separation is required).
	m := updater.Manifest{
		SchemaVersion: 1, Product: updater.Product, Version: "4.2.0", Channel: "stable",
		Owner: "neodeskapp", Repo: "neodesk", Branch: "main", SHA: strings.Repeat("b", 40),
		Files: []updater.ManifestFile{{Path: "neodesk-4.2.0-amd64.qcow2", SHA256: strings.Repeat("a", 64), Size: 4}},
	}
	raw, _ := json.Marshal(m)
	if _, err := updater.ParseManifest(raw, updater.ManifestRules{Owner: "neodeskapp", Repo: "neodesk", Branch: "main"}); err == nil {
		t.Fatal("expected ParseManifest to reject non-binary VM asset in manifest.json Files")
	}
}
