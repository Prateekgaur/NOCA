// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package vm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/NVIDIA/NOCA/internal/credentials"
	"golang.org/x/crypto/ssh"
)

func secureLinuxUnit(stage string) string {
	return "noca-services-" + credentials.RuntimeName(stage)[:16] + ".service"
}
func secureLinuxLaunchCommand(stage string) string {
	return "sudo -n systemctl start " + shellQuote(secureLinuxUnit(stage))
}

func secureLinuxInstallUnitCommand(stage string) string {
	unit := secureLinuxUnit(stage)
	// Enable without starting: host setup must finish before the launcher runs.
	return "sudo -n install -m 0644 -- " + shellQuote(path.Join(stage, unit)) + " " + shellQuote("/etc/systemd/system/"+unit) + " && sudo -n systemctl daemon-reload && sudo -n systemctl enable " + shellQuote(unit)
}

func (i RemoteServiceInstaller) runCredentialInput(ctx context.Context, client sshClient, script string, value []byte) error {
	if i.RunInput != nil {
		return i.RunInput(ctx, client, script, value)
	}
	if i.local {
		command := localServiceCommand(ctx, script)
		command.Stdin = bytes.NewReader(value)
		command.Stdout = io.Discard
		command.Stderr = io.Discard
		if command.Run() != nil {
			return errors.New("credential input operation failed (diagnostics withheld)")
		}
		return nil
	}
	raw, ok := client.(interface{ rawClient() *ssh.Client })
	if !ok {
		return errors.New("secure credential delivery requires a streaming SSH session")
	}
	session, err := raw.rawClient().NewSession()
	if err != nil {
		return err
	}
	defer func() { _ = session.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = session.Close() })
	defer stop()
	session.Stdin = bytes.NewReader(value)
	session.Stdout = io.Discard
	session.Stderr = io.Discard
	if session.Run(script) != nil {
		return errors.New("credential input operation failed (diagnostics withheld)")
	}
	return nil
}

func (i RemoteServiceInstaller) installSecureLinuxCredentials(ctx context.Context, client sshClient, opts InstallOptions, stage string) error {
	if !regexp.MustCompile(`^/opt/noca/services/[A-Za-z0-9][A-Za-z0-9._-]*$`).MatchString(stage) {
		return errors.New("invalid secure service stage")
	}
	if !regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`).MatchString(opts.Connection.Username) {
		return errors.New("invalid secure service user")
	}
	contract, err := i.readSecureLinuxFile(ctx, client, path.Join(stage, "credential-contract.json"), false)
	if err != nil || !validCredentialContract([]byte(contract)) {
		return errors.New("signed service package does not support secure credential delivery")
	}
	tls := opts.ServiceTLS
	if tls == nil || tls.ServerPrivateKey == "" {
		return errors.New("service TLS material required")
	}
	for name, value := range map[string]string{"ca.pem": tls.CACertificate, "server-cert.pem": tls.ServerCertificate} {
		if err := i.uploadText()(ctx, client, path.Join(stage, serviceTLSDirectoryName, name), value, 0o600); err != nil {
			return err
		}
	}
	encrypted := path.Join(stage, serviceTLSDirectoryName, "server-key.cred")
	temporary := encrypted + "." + randomSecret(16) + ".new"
	cleanup := "sudo -n rm -f -- " + shellQuote(temporary)
	encrypt := "trap " + shellQuote(cleanup) + " EXIT; sudo -n systemd-creds encrypt --with-key=host --name=noca-tls-key - " + shellQuote(temporary) + " && sudo -n mv -- " + shellQuote(temporary) + " " + shellQuote(encrypted)
	if err := i.runCredentialInput(ctx, client, encrypt, []byte(tls.ServerPrivateKey)); err != nil {
		return err
	}
	if err := i.writeSecureVerifier(ctx, client, stage, opts.ServiceAuthToken); err != nil {
		return fmt.Errorf("stage service verifier: %w", err)
	}
	launcher := `#!/bin/sh
set -eu
: "${CREDENTIALS_DIRECTORY:?systemd credential delivery is required}"
export NOCA_SECURE_CREDENTIALS=1
export NOCA_SERVICE_CREDENTIAL_FORMAT=sha256-v1
export NOCA_SERVICE_AUTH_TOKEN_FILE=` + shellQuote(path.Join(stage, "service-auth-token")) + `
export NOCA_SERVICE_TLS_CERT_FILE=` + shellQuote(path.Join(stage, serviceTLSDirectoryName, "server-cert.pem")) + `
export NOCA_SERVICE_TLS_KEY_FILE="$CREDENTIALS_DIRECTORY/noca-tls-key"
cd ` + shellQuote(stage) + `
exec bash ./run_executables.sh
`
	launcherPath := path.Join(stage, "secure-launch.sh")
	if err := i.uploadText()(ctx, client, launcherPath, launcher, 0o700); err != nil {
		return err
	}
	quote := func(value string) string { return strconv.Quote(strings.ReplaceAll(value, "%", "%%")) }
	// The package launcher backgrounds its controllers and exits. Track the
	// entire cgroup so systemd keeps those children alive after launcher exit.
	// Space retries while the desktop session starts to avoid exhausting
	// systemd's default start limit before the session bus becomes available.
	unit := fmt.Sprintf("[Unit]\nDescription=NOCA services with encrypted credentials\nAfter=network.target\n[Service]\nType=simple\nExitType=cgroup\nUser=%s\nWorkingDirectory=%s\nLoadCredentialEncrypted=noca-tls-key:%s\nExecStart=/bin/sh %s\nRestart=on-failure\nRestartSec=5s\nUMask=0077\n[Install]\nWantedBy=multi-user.target\n", opts.Connection.Username, stage, encrypted, quote(launcherPath))
	unitPath := path.Join(stage, secureLinuxUnit(stage))
	if err := i.uploadText()(ctx, client, unitPath, unit, 0o600); err != nil {
		return err
	}
	install := secureLinuxInstallUnitCommand(stage)
	if _, err := i.runCommand()(ctx, client, install); err != nil {
		return fmt.Errorf("install credential service unit: %w", err)
	}
	return nil
}

// RetireServiceAuth removes previous verifier generations only after the caller
// has moved dependent clients and the active token has passed live TLS checks.
func (i RemoteServiceInstaller) RetireServiceAuth(ctx context.Context, opts ServiceLifecycleOptions) error {
	if !opts.SecureCredentials || !isLinuxServicePlatform(opts.Platform) {
		return errors.New("credential retirement requires a secure Linux deployment")
	}
	_, err := i.runServiceLifecycle(ctx, opts, true, func(ctx context.Context, i RemoteServiceInstaller, client sshClient, stage string) (ServiceLifecycleStatus, error) {
		secure, err := i.secureLinuxDeployment(ctx, client, stage)
		if err != nil {
			return ServiceLifecycleStatus{}, err
		}
		if !secure {
			return ServiceLifecycleStatus{}, errors.New("credential retirement requires a secure Linux deployment")
		}
		if err := i.verifySecureLinuxServices(ctx, client, stage, opts.ServiceAuthToken); err != nil {
			return ServiceLifecycleStatus{}, err
		}
		digest := sha256.Sum256([]byte(opts.ServiceAuthToken))
		verifier := "sha256:" + hex.EncodeToString(digest[:]) + "\n"
		if err := i.uploadText()(ctx, client, path.Join(stage, "service-auth-token"), verifier, 0o600); err != nil {
			return ServiceLifecycleStatus{}, err
		}
		if err := i.verifySecureLinuxServices(ctx, client, stage, opts.ServiceAuthToken); err != nil {
			return ServiceLifecycleStatus{}, err
		}
		return i.observeServices(ctx, client, opts.Platform, stage)
	})
	return err
}

func (i RemoteServiceInstaller) writeSecureVerifier(ctx context.Context, client sshClient, stage, token string) error {
	filename := path.Join(stage, "service-auth-token")
	previous, err := i.readSecureLinuxFile(ctx, client, filename, true)
	if err != nil {
		return err
	}
	verifiers, err := serviceTokenVerifiers(previous, token)
	if err != nil {
		return err
	}
	// The service lifecycle lock serializes read/modify/replace. Only hashes cross
	// this write boundary; legacy plaintext is kept in memory while converting it.
	script := `set -eu
umask 077
p=` + shellQuote(filename) + `
test ! -L "$p"
tmp=$(mktemp "${p}.XXXXXXXX")
trap 'rm -f -- "$tmp"' EXIT
cat > "$tmp"
chmod 600 "$tmp"
sync -- "$tmp"
mv -fT -- "$tmp" "$p"
sync -- "$(dirname "$p")"
`
	return i.runCredentialInput(ctx, client, "bash -c "+shellQuote(script), []byte(verifiers))
}

func validCredentialContract(raw []byte) bool {
	var contract struct {
		Version     int    `json:"version"`
		TokenFormat string `json:"token_format"`
		RuntimeTLS  bool   `json:"runtime_tls"`
	}
	return json.Unmarshal(raw, &contract) == nil && contract.Version == 1 && contract.TokenFormat == "sha256-v1" && contract.RuntimeTLS
}

func validServiceToken(token string) bool {
	return token != "" && len(token) <= credentials.MaxBytes && !strings.ContainsAny(token, "\r\n\x00")
}

func serviceTokenVerifiers(previous, token string) (string, error) {
	if len(previous) > credentials.MaxBytes || !validServiceToken(token) || strings.ContainsRune(previous, '\x00') {
		return "", errors.New("invalid service credential file")
	}

	var lines []string
	seen := make(map[string]bool)
	appendLine := func(line string) {
		if !seen[line] {
			lines = append(lines, line)
			seen[line] = true
		}
	}
	for _, line := range strings.Split(previous, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		value, err := normalizeServiceTokenVerifier(line)
		if err != nil {
			return "", err
		}
		appendLine(value)
	}
	appendLine(hashServiceToken(token))
	result := strings.Join(lines, "\n") + "\n"
	if len(result) > credentials.MaxBytes {
		return "", errors.New("service credential file is too large")
	}
	return result, nil
}

func hashServiceToken(value string) string {
	digest := sha256.Sum256([]byte(value))
	return "sha256:" + hex.EncodeToString(digest[:])
}

func normalizeServiceTokenVerifier(line string) (string, error) {
	value, scopes, scoped := strings.Cut(line, "\t")
	if strings.HasPrefix(value, "sha256:") {
		digest, err := hex.DecodeString(strings.TrimPrefix(value, "sha256:"))
		if err != nil || len(digest) != sha256.Size || value != strings.ToLower(value) {
			return "", errors.New("invalid service credential verifier")
		}
	} else {
		value = hashServiceToken(value)
	}
	if scoped {
		value += "\t" + scopes
	}
	return value, nil
}

// Read a bounded, owned regular file without following the final symlink. dd's
// nonblocking open also prevents a replaced FIFO from hanging the operation.
// Diagnostics are suppressed because legacy files can still contain tokens.
func (i RemoteServiceInstaller) readSecureLinuxFile(ctx context.Context, client sshClient, filename string, missingOK bool) (string, error) {
	script := `set -eu
p=` + shellQuote(filename) + `
parent=$(dirname "$p")
while [ "$parent" != / ] && [ "$parent" != . ]; do
  test ! -L "$parent"
  parent=$(dirname "$parent")
done
test ! -L "$p"
`
	if missingOK {
		script += `if [ ! -e "$p" ]; then exit 0; fi
`
	}
	script += `test -f "$p"
test -O "$p"
test "$(stat -c %s -- "$p")" -le 1048576
dd if="$p" iflag=nofollow,nonblock,fullblock bs=1048577 count=1 status=none
`
	data, err := i.runCredentialCapture(ctx, client, "bash -c "+shellQuote(script), nil)
	if err != nil || len(data) > credentials.MaxBytes {
		return "", errors.New("cannot read secure service file (diagnostics withheld)")
	}
	return data, nil
}

func (i RemoteServiceInstaller) verifySecureLinuxServices(ctx context.Context, client sshClient, stage, token string) error {
	if !validServiceToken(token) {
		return errors.New("invalid service credential")
	}
	script := `set -eu
IFS= read -r -d '' token
deadline=$((SECONDS + 60))
for endpoint in 8000/health/ready 8001/health 8002/health; do
  while :; do
    remaining=$((deadline - SECONDS))
    [ "$remaining" -gt 0 ] || exit 1
    [ "$remaining" -le 5 ] || remaining=5
    status=$(printf 'Authorization: Bearer %s\n' "$token" | curl -q --silent --noproxy '*' --proto '=https' --cacert ` + shellQuote(path.Join(stage, serviceTLSDirectoryName, "ca.pem")) + ` --header @- --connect-timeout "$remaining" --max-time "$remaining" --output /dev/null --write-out '%{http_code}' "https://127.0.0.1:$endpoint") || status=000
    [ "$status" = 200 ] && break
    [ "$SECONDS" -lt "$deadline" ] || exit 1
    sleep 1
  done
done
`
	return i.runCredentialInput(ctx, client, "bash -c "+shellQuote(script), []byte(token+"\x00"))
}

func (i RemoteServiceInstaller) runCredentialCapture(ctx context.Context, client sshClient, script string, value []byte) (string, error) {
	var output bytes.Buffer
	if i.local {
		command := localServiceCommand(ctx, script)
		command.Stdin = bytes.NewReader(value)
		command.Stdout = &output
		command.Stderr = io.Discard
		if command.Run() != nil {
			return "", errors.New("credential operation failed (diagnostics withheld)")
		}
		return output.String(), nil
	}
	raw, ok := client.(interface{ rawClient() *ssh.Client })
	if !ok {
		return "", errors.New("credential operation requires streaming SSH")
	}
	session, err := raw.rawClient().NewSession()
	if err != nil {
		return "", err
	}
	defer func() { _ = session.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = session.Close() })
	defer stop()
	session.Stdin = bytes.NewReader(value)
	session.Stdout = &output
	session.Stderr = io.Discard
	if session.Run(script) != nil {
		return "", errors.New("credential operation failed (diagnostics withheld)")
	}
	return output.String(), nil
}

func (i RemoteServiceInstaller) withRuntimeToken(token string) RemoteServiceInstaller {
	previous := i.runCommand()
	i.RunCommand = func(ctx context.Context, client sshClient, script string) (string, error) {
		if !strings.Contains(script, "auth_token") && !strings.Contains(script, "token=$(tail") && !strings.Contains(script, "NOCA_SERVICE_RUNTIME_TOKEN") {
			return previous(ctx, client, script)
		}
		if !validServiceToken(token) || strings.ContainsRune(script, '\x00') {
			return "", errors.New("invalid service credential input")
		}
		// NUL framing preserves shell metacharacters without evaluating them. The
		// token is exported only to the existing lifecycle child, never in argv.
		wrapper := `set -eu; IFS= read -r -d '' NOCA_SERVICE_RUNTIME_TOKEN; IFS= read -r -d '' script; export NOCA_SERVICE_RUNTIME_TOKEN; exec sh -c "$script"`
		return i.runCredentialCapture(ctx, client, "bash -c "+shellQuote(wrapper), []byte(token+"\x00"+script+"\x00"))
	}
	return i
}

// An existing deployment chooses its credential mode, independently of the
// controller's local credential backend. Partial/tampered secure installations
// fail closed instead of being treated as legacy installations.
func (i RemoteServiceInstaller) secureLinuxDeployment(ctx context.Context, client sshClient, stage string) (bool, error) {
	unit := shellQuote(path.Join(stage, secureLinuxUnit(stage)))
	installed := shellQuote(path.Join("/etc/systemd/system", secureLinuxUnit(stage)))
	script := "if [ -s " + unit + " ]; then cmp -s -- " + unit + " " + installed + " && printf secure; else test ! -e " + shellQuote(path.Join(stage, "secure-launch.sh")) + " && test ! -e " + shellQuote(path.Join(stage, serviceTLSDirectoryName, "server-key.cred")) + "; fi"
	output, err := i.runCommand()(ctx, client, script)
	if err != nil {
		return false, errors.New("cannot verify target credential deployment; repair the secure service installation before continuing")
	}
	switch strings.TrimSpace(output) {
	case "secure":
		return true, nil
	case "":
		return false, nil
	default:
		return false, errors.New("unrecognized target credential deployment")
	}
}

func (i RemoteServiceInstaller) preflightSecureInstall(ctx context.Context, client sshClient, opts InstallOptions) error {
	if !opts.SecureCredentials || !isLinuxServicePlatform(opts.Package.Platform) {
		return nil
	}
	raw, err := readTarGzEntry(opts.Package.LocalPath, "credential-contract.json")
	if err != nil || !validCredentialContract(raw) {
		return errors.New("secure service deployment requires a signed package with credential-contract.json v1 (sha256-v1 and runtime TLS); select a compatible service version before retrying")
	}
	return i.preflightSecureLinuxTarget(ctx, client)
}

func (i RemoteServiceInstaller) preflightSecureLinuxTarget(ctx context.Context, client sshClient) error {
	// Verify prerequisites without writing credentials, staging files or units.
	script := `set -eu
test -d /run/systemd/system
for tool in bash curl systemd-creds dd stat mktemp cat chmod mv rm sync dirname; do command -v "$tool" >/dev/null; done
sudo -n true
version=$(systemctl show --property=Version --value)
version=${version%%[!0-9]*}
test -n "$version" && test "$version" -ge 250
`
	if _, err := i.runCommand()(ctx, client, script); err != nil {
		return errors.New("secure service deployment requires systemd 250 or newer, systemd-creds, Bash, curl, GNU coreutils and passwordless sudo on the target; configure these prerequisites before retrying")
	}
	return nil
}

func (i RemoteServiceInstaller) secureAuthRefreshRequired(ctx context.Context, client sshClient, opts ServiceAuthOptions, stage string) (bool, error) {
	if !isLinuxServicePlatform(opts.Platform) {
		return false, nil
	}
	secure, err := i.secureLinuxDeployment(ctx, client, stage)
	if err != nil {
		return false, err
	}
	if !secure && !opts.SecureCredentials {
		return false, nil
	}
	return true, i.preflightSecureLinuxTarget(ctx, client)
}
