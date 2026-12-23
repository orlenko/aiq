package claude

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// fakeKeychain answers every security(1) read with the secret in the file it
// returns.
func fakeKeychain(t *testing.T, secret string) string {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("the keychain credential exists on macOS only")
	}
	bin := t.TempDir()
	item := filepath.Join(bin, "item")
	if err := os.WriteFile(item, []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "security"), []byte("#!/bin/sh\ncat '"+item+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return item
}

func readString(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A CLI that a launcher cuts off from the keychain refreshes its login in the
// file. The next launch keeps that login: the keychain copy is older and its
// refresh token may be spent. A login made since then is newer than both.
func TestExportCredentialKeepsARefreshedLogin(t *testing.T) {
	const old, refreshed, relogin = `{"login":"old"}`, `{"login":"refreshed"}`, `{"login":"again"}`
	item := fakeKeychain(t, old)
	dir := t.TempDir()
	export := func(want string) {
		t.Helper()
		if ok, err := ExportCredential(dir); err != nil || !ok {
			t.Fatalf("export: %v, %v", ok, err)
		}
		if got := readString(t, credentialFile(dir)); got != want {
			t.Fatalf("the file holds %s, want %s", got, want)
		}
	}
	export(old)
	if err := os.WriteFile(credentialFile(dir), []byte(refreshed), 0o600); err != nil {
		t.Fatal(err)
	}
	export(refreshed)
	export(refreshed) // and the launch after that one
	if !CredentialDrifted(dir) {
		t.Error("doctor no longer sees that the keychain copy is behind")
	}
	if err := os.WriteFile(item, []byte(relogin), 0o600); err != nil {
		t.Fatal(err)
	}
	export(relogin)
	if CredentialDrifted(dir) {
		t.Error("drift reported right after an export")
	}
}
