// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package vm

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestServiceTokenVerifiers(t *testing.T) {
	hash := func(s string) string { return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(s))) }
	previous := " old-token\tread,write \r\nold-token\tread,write\n" + hash("older") + "\n\n"
	got, err := serviceTokenVerifiers(previous, "new-token")
	want := hash("old-token") + "\tread,write\n" + hash("older") + "\n" + hash("new-token") + "\n"
	if err != nil || got != want {
		t.Fatalf("verifiers = %q, %v; want %q", got, err, want)
	}
	got, err = serviceTokenVerifiers(got, "new-token")
	if err != nil || got != want {
		t.Fatal("rotation retry was not idempotent", err)
	}
	for _, previous := range []string{"sha256:invalid\n", "sha256:" + strings.Repeat("A", 64), "secret\x00suffix", strings.Repeat("x", 1048577)} {
		if _, err := serviceTokenVerifiers(previous, "new-token"); err == nil {
			t.Fatal("accepted invalid previous file")
		}
	}
	for _, token := range []string{"", "a\nb", "a\rb", "a\x00b"} {
		if _, err := serviceTokenVerifiers("", token); err == nil {
			t.Fatal("accepted invalid token")
		}
	}
}

func TestCredentialContractValidation(t *testing.T) {
	for _, raw := range []string{`{"version":1,"token_format":"sha256-v1","runtime_tls":true}`, "{\n\"runtime_tls\": true, \"token_format\": \"sha256-v1\", \"version\": 1\n}"} {
		if !validCredentialContract([]byte(raw)) {
			t.Fatal("valid JSON contract rejected")
		}
	}
	for _, raw := range []string{`{}`, `{"version":true,"token_format":"sha256-v1","runtime_tls":true}`, `{"version":1,"token_format":"sha256-v1","runtime_tls":false}`, `{"version":2,"token_format":"sha256-v1","runtime_tls":true}`, `{"version":1,"token_format":"literal","runtime_tls":true}`, `{"version":1,"token_format":"sha256-v1","runtime_tls":true} trailing`} {
		if validCredentialContract([]byte(raw)) {
			t.Fatal("invalid JSON contract accepted", raw)
		}
	}
}

func TestSecureRuntimeTokenTransport(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Bash transport")
	}
	token := "synthetic ' \" $() `false` \\ tab\tend"
	i := (RemoteServiceInstaller{local: true}).withRuntimeToken(token)
	got, err := i.RunCommand(context.Background(), nil, `printf '%s' "$NOCA_SERVICE_RUNTIME_TOKEN"`)
	if err != nil || got != token {
		t.Fatalf("token was not preserved: %q, %v", got, err)
	}
	if _, err := i.RunCommand(context.Background(), nil, `echo "$NOCA_SERVICE_RUNTIME_TOKEN" >&2; exit 7`); err == nil || strings.Contains(err.Error(), token) {
		t.Fatal("failure did not suppress credential diagnostics", err)
	}
	for _, token := range []string{"", "injected\r\nheader", "nul\x00suffix"} {
		i := (RemoteServiceInstaller{local: true}).withRuntimeToken(token)
		if _, err := i.RunCommand(context.Background(), nil, `echo "$NOCA_SERVICE_RUNTIME_TOKEN"`); err == nil {
			t.Fatal("invalid token reached shell")
		}
	}
}

func TestSecureLinuxVerifierFiles(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux GNU coreutils file handling")
	}
	i := RemoteServiceInstaller{local: true}
	stage := t.TempDir()
	filename := filepath.Join(stage, "service-auth-token")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := os.WriteFile(filename, []byte("old\tread\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := i.writeSecureVerifier(ctx, nil, stage, "new"); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(filename)
	if err != nil || string(data) != fmt.Sprintf("sha256:%x\tread\nsha256:%x\n", sha256.Sum256([]byte("old")), sha256.Sum256([]byte("new"))) {
		t.Fatalf("bad verifier contents %q: %v", data, err)
	}
	info, err := os.Stat(filename)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("verifier is not private", err)
	}
	files, err := os.ReadDir(stage)
	if err != nil || len(files) != 1 {
		t.Fatal("temporary files left behind", err)
	}
	assertUnsafeVerifierFilesRejected(t, ctx, i, stage, filename)
}

func assertUnsafeVerifierFilesRejected(t *testing.T, ctx context.Context, i RemoteServiceInstaller, stage, filename string) {
	t.Helper()
	if err := os.Rename(filename, filename+".original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filename+".original", filename); err != nil {
		t.Fatal(err)
	}
	if err := i.writeSecureVerifier(ctx, nil, stage, "unsafe"); err == nil {
		t.Fatal("followed a credential symlink")
	}
	if err := os.Remove(filename); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("mkfifo", filename).Run(); err != nil {
		t.Fatal(err)
	}
	if err := i.writeSecureVerifier(ctx, nil, stage, "unsafe"); err == nil {
		t.Fatal("accepted a FIFO as a credential file")
	}
	if err := os.Remove(filename); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, []byte(strings.Repeat("a", 1048577)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := i.writeSecureVerifier(ctx, nil, stage, "unsafe"); err == nil {
		t.Fatal("accepted oversized credentials")
	}
	if err := os.Remove(filename); err != nil {
		t.Fatal(err)
	}
	if err := i.writeSecureVerifier(ctx, nil, stage, "fresh"); err != nil {
		t.Fatal("could not create missing verifier", err)
	}
	linked := filepath.Join(t.TempDir(), "linked-stage")
	if err := os.Symlink(stage, linked); err != nil {
		t.Fatal(err)
	}
	if err := i.writeSecureVerifier(ctx, nil, linked, "unsafe"); err == nil {
		t.Fatal("followed a linked parent directory")
	}
}

func TestSecureLinuxInstallEnablesBootStartup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	for _, failure := range []string{"", "install", "daemon-reload", "enable"} {
		t.Run("failure="+failure, func(t *testing.T) { testSecureLinuxBootInstall(t, failure) })
	}
}

func testSecureLinuxBootInstall(t *testing.T, failure string) {
	t.Helper()
	stage := linuxServiceInstallRoot + "/0.0.1"
	unit := secureLinuxUnit(stage)
	// Record shell operations without changing the host; inject failures at each step.
	fixture := `
sudo() { shift; "$@"; }
install() { echo install; [ "$FAIL_AT" != install ]; }
systemctl() { echo "$*"; [ "$FAIL_AT" != "$1" ]; }
`
	cmd := exec.Command("sh", "-c", fixture+secureLinuxInstallUnitCommand(stage))
	cmd.Env = append(os.Environ(), "FAIL_AT="+failure)
	raw, err := cmd.CombinedOutput()
	output := string(raw)
	want := "install\ndaemon-reload\nenable " + unit + "\n"
	switch failure {
	case "install":
		want = "install\n"
	case "daemon-reload":
		want = "install\ndaemon-reload\n"
	}
	if output != want || (err != nil) != (failure != "") {
		t.Fatalf("failure=%q: commands=%q, err=%v; want commands=%q", failure, output, err, want)
	}
}
