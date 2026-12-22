// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package vm

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Explicit opt-in. Deploys a uniquely named signed synthetic package on free
// local ports 8000-8002, then removes only that deployment and its systemd unit.
func TestLiveSecureCredentialDeployment(t *testing.T) {
	if os.Getenv("NOCA_CREDENTIAL_RUNTIME_LIVE") != "1" || runtime.GOOS != "linux" {
		t.Skip("explicit Linux runtime qualification required")
	}
	fixture := os.Getenv("NOCA_CREDENTIAL_SERVICE_FIXTURE")
	if fixture == "" {
		t.Fatal("synthetic service fixture binary required")
	}
	if _, err := os.Stat(filepath.Join(linuxServiceInstallRoot, serviceActiveStageFileName)); err == nil {
		t.Skip("a local service deployment already exists; refusing to replace it")
	}
	requireLiveCredentialPorts(t)
	if exec.Command("sudo", "-n", "true").Run() != nil {
		t.Fatal("noninteractive sudo is required for the isolated systemd fixture")
	}
	owner, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	version := "0.0.0-credential." + strconv.Itoa(os.Getpid())
	stage := filepath.Join(linuxServiceInstallRoot, version)
	unit := secureLinuxUnit(stage)
	t.Cleanup(func() { cleanupLiveCredentialDeployment(t, stage, unit, version) })
	ref := liveCredentialFixturePackage(t, binary, version)
	material, err := generateServiceTLSMaterial("127.0.0.1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	installer := NewRemoteServiceInstaller()
	token := "synthetic-runtime-credential-" + version
	connection := SSHConnectionInfo{Local: true, Username: owner.Username, Host: "127.0.0.1"}
	err = installer.Install(ctx, InstallOptions{Connection: connection, Package: ref, ServiceAuthToken: token, ServiceTLS: material, SecureCredentials: true})
	if err != nil {
		t.Fatal("secure signed fixture deployment failed:", err)
	}
	checkLiveCredentialLauncherExited(t, unit)
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(material.CACertificate))
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}, Timeout: 5 * time.Second}
	checkLiveCredentialAdmission(t, client, token)
	checkLiveCredentialPersistence(t, stage, token)

	opts := ServiceLifecycleOptions{Connection: connection, Platform: linuxARM64ServicePlatform, ServiceAuthToken: token, SecureCredentials: true}
	checkLiveCredentialLifecycle(t, ctx, installer, opts)
	checkLiveCredentialLauncherExited(t, unit)
	rotated := token + "-rotated"
	if err := installer.RefreshServiceAuth(ctx, ServiceAuthOptions{Connection: connection, Platform: linuxARM64ServicePlatform, ServiceAuthToken: rotated, ServiceTLS: material, SecureCredentials: true}); err != nil {
		t.Fatal(err)
	}

	checkLiveCredentialToken(t, client, token, 200)
	checkLiveCredentialToken(t, client, rotated, 200)
	opts.ServiceAuthToken = rotated
	if err := installer.RetireServiceAuth(ctx, opts); err != nil {
		t.Fatal(err)
	}
	checkLiveCredentialToken(t, client, token, 403)
	checkLiveCredentialToken(t, client, rotated, 200)
	t.Log("PASS: signed deployment, OS-encrypted TLS key, verifier-only tokens, authenticated/denied requests, lifecycle status/stop/start, rotation grace and retirement")
}

func checkLiveCredentialLauncherExited(t *testing.T, unit string) {
	t.Helper()
	// Readiness alone can race the launcher's exit. Require an active unit with
	// no main process before checking the controllers' authenticated endpoints.
	deadline := time.Now().Add(10 * time.Second)
	for {
		output, err := exec.Command("systemctl", "show", unit, "-p", "ActiveState", "-p", "MainPID").CombinedOutput()
		state := "\n" + string(output)
		if err == nil && strings.Contains(state, "\nActiveState=active\n") && strings.Contains(state, "\nMainPID=0\n") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("service did not remain active after launcher exit: %s (%v)", output, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func requireLiveCredentialPorts(t *testing.T) {
	t.Helper()
	for _, port := range []int{8000, 8001, 8002} {
		listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			t.Skip("required port already in use")
		}
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func cleanupLiveCredentialDeployment(t *testing.T, stage, unit, version string) {
	t.Helper()

	if t.Failed() {
		log, _ := exec.Command("sudo", "-n", "journalctl", "--unit", unit, "-n", "12", "--no-pager").CombinedOutput()
		t.Log("synthetic unit diagnostics:", string(log))
	}
	_ = exec.Command("sudo", "-n", "systemctl", "disable", "--now", unit).Run()
	_ = exec.Command("sudo", "-n", "rm", "-f", "/etc/systemd/system/"+unit).Run()
	_ = exec.Command("sudo", "-n", "systemctl", "daemon-reload").Run()
	_ = os.RemoveAll(stage)
	raw, _ := os.ReadFile(filepath.Join(linuxServiceInstallRoot, serviceActiveStageFileName))
	if strings.Contains(string(raw), version) {
		_ = os.Remove(filepath.Join(linuxServiceInstallRoot, serviceActiveStageFileName))
	}
}

func liveCredentialFixturePackage(t *testing.T, binary []byte, version string) ServicePackageRef {
	t.Helper()
	// Like the production launcher, start children in the background and exit.
	// systemd must retain the children after the launcher finishes.
	runner := "#!/bin/bash\nset -eu\ncd \"$(dirname \"$0\")\"\nfor exe in computer-interaction-service browser-use-service terminal-use-service; do nohup ./$exe > /dev/null 2>&1 & done\n"
	files := map[string]string{"run_executables.sh": runner, "noca-host-setup.sh": "#!/bin/sh\nexit 0\n", "credential-contract.json": `{"version":1,"token_format":"sha256-v1","runtime_tls":true}`}
	for _, name := range []string{"computer-interaction-service", "browser-use-service", "terminal-use-service"} {
		files[name] = string(binary)
	}
	files[serviceTransportManifestName] = `{"version":1,"services":{"computer_use":"https","browser_use":"https","terminal_use":"https"}}`
	var packed bytes.Buffer
	compressed := gzip.NewWriter(&packed)
	writer := tar.NewWriter(compressed)
	for name, content := range files {
		mode := int64(0o700)
		if strings.HasSuffix(name, ".json") {
			mode = 0o600
		}
		if err := writer.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	archive := packed.Bytes()
	name, err := serviceArchiveFileName(linuxARM64ServicePlatform, version)
	if err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(archivePath, archive, 0o600); err != nil {
		t.Fatal(err)
	}
	writeTestServiceManifest(t, archivePath) // Real signature validation, synthetic test trust key.
	return ServicePackageRef{Platform: linuxARM64ServicePlatform, Version: version, FileName: name, LocalPath: archivePath}
}

func checkLiveCredentialAdmission(t *testing.T, client *http.Client, token string) {
	t.Helper()
	for _, port := range []int{8000, 8001, 8002} {
		request, _ := http.NewRequest("GET", fmt.Sprintf("https://127.0.0.1:%d/health", port), nil)
		request.Header.Set("Authorization", "Bearer "+token)
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		if err := response.Body.Close(); err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != 200 {
			t.Fatal("authenticated health failed")
		}
		request.Header.Set("Authorization", "Bearer invalid")
		response, err = client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		if err := response.Body.Close(); err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != 403 {
			t.Fatal("invalid token accepted")
		}
	}
}

func checkLiveCredentialPersistence(t *testing.T, stage, token string) {
	t.Helper()

	if _, err := os.Lstat(filepath.Join(stage, "service-tls/server-key.pem")); !os.IsNotExist(err) {
		t.Fatal("durable plaintext TLS key exists")
	}
	verifier, err := os.ReadFile(filepath.Join(stage, "service-auth-token"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(verifier), token) || !strings.Contains(string(verifier), "sha256:") {
		t.Fatal("bearer token was persisted")
	}
}

func checkLiveCredentialToken(t *testing.T, client *http.Client, value string, want int) {
	t.Helper()
	request, _ := http.NewRequest("GET", "https://127.0.0.1:8000/health", nil)
	request.Header.Set("Authorization", "Bearer "+value)
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != want {
		t.Fatalf("rotation admission = %d, expected %d", response.StatusCode, want)
	}
}

func checkLiveCredentialLifecycle(t *testing.T, ctx context.Context, installer RemoteServiceInstaller, opts ServiceLifecycleOptions) {
	t.Helper()
	status, err := installer.ObserveServices(ctx, opts)
	if err != nil || status.State != ServiceStateRunning {
		t.Fatalf("secure status failed: %s %v", status.State, err)
	}
	status, err = installer.StopServices(ctx, opts)
	if err != nil || status.State != ServiceStateStopped {
		t.Fatalf("secure stop failed: %s %v", status.State, err)
	}
	status, err = installer.StartServices(ctx, opts)
	if err != nil || status.State != ServiceStateRunning {
		t.Fatalf("secure restart failed: %s %v", status.State, err)
	}
}
