package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSeedAndPub(t *testing.T, dir, name string, seedByte byte) (keyPath, pubPath string, pub ed25519.PublicKey) {
	t.Helper()
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = seedByte + byte(i)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	pub = priv.Public().(ed25519.PublicKey)

	keyPath = filepath.Join(dir, name+".key")
	pubPath = filepath.Join(dir, name+".pub")
	if err := os.WriteFile(keyPath, []byte("# comment\n"+base64.StdEncoding.EncodeToString(seed)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pubPath, []byte("# pubkey\n"+base64.StdEncoding.EncodeToString(pub)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return keyPath, pubPath, pub
}

func TestRunSignAndVerifyPubkey(t *testing.T) {
	dir := t.TempDir()
	key1, pub1, pubKey1 := writeSeedAndPub(t, dir, "one", 1)
	_, pub2, _ := writeSeedAndPub(t, dir, "two", 99)

	msgPath := filepath.Join(dir, "manifest.json")
	msg := []byte(`{"version":"v0.3.1"}` + "\n")
	if err := os.WriteFile(msgPath, msg, 0o644); err != nil {
		t.Fatal(err)
	}

	outPath := filepath.Join(dir, "manifest.json.ed25519")
	if err := run(key1, pub1, msgPath, outPath); err != nil {
		t.Fatalf("run with matching pubkey: %v", err)
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatalf("decode signature: %v", err)
	}
	if !ed25519.Verify(pubKey1, msg, sig) {
		t.Fatal("written signature did not verify")
	}

	badOut := filepath.Join(dir, "bad.ed25519")
	if err := run(key1, pub2, msgPath, badOut); err == nil {
		t.Fatal("expected error when signing key does not match pubkey")
	}
	if _, err := os.Stat(badOut); !os.IsNotExist(err) {
		t.Fatalf("signature file should not be written on pubkey mismatch")
	}
}
