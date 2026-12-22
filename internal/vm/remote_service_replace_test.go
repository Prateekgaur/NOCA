// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package vm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestSecureReplacementSelectsCurrentAndDestinationUnits(t *testing.T) {
	for _, current := range []string{"", "dev-1.2.3", "1.0.0"} {
		t.Run("current="+current, func(t *testing.T) { testSecureReplacementSelection(t, current) })
	}
}

func testSecureReplacementSelection(t *testing.T, current string) {
	t.Helper()
	destination := linuxServiceInstallRoot + "/dev-1.2.3"
	var inspected []string
	var stop string
	installer := RemoteServiceInstaller{RunCommand: replacementSelectionCommands(current, &inspected, &stop)}
	attempted, err := installer.stopSecureLinuxReplacement(t.Context(), &fakeSSHClient{}, linuxARM64ServicePlatform, destination, nil)
	if err != nil {
		t.Fatal(err)
	}
	if current == "" {
		if !attempted || stop != linuxServiceStopCommand(destination) {
			t.Fatal("missing legacy process stop when the unit is absent")
		}
		return
	}
	want := []string{secureLinuxUnit(destination)}
	if current != "dev-1.2.3" {
		want = append(want, secureLinuxUnit(linuxServiceInstallRoot+"/"+current))
	}
	if !attempted || len(inspected) != len(want) {
		t.Fatalf("inspection mismatch: %v", inspected)
	}
	for index, unit := range want {
		want[index] = shellQuote(unit)
	}
	if !strings.HasPrefix(stop, "set -eu\nsudo -n systemctl stop "+strings.Join(want, " ")+"\n") {
		t.Fatal("stop must wait for exactly the selected units")
	}
	if !strings.HasSuffix(stop, "\nsudo -n systemctl disable "+strings.Join(want, " ")) {
		t.Fatal("replaced units must not start again at boot")
	}
}

func TestSecureReplacementReadAndInspectionFailuresDoNotStop(t *testing.T) {
	for _, scenario := range []string{"read-error", "invalid-json", "invalid-path", "inspect-error", "masked"} {
		t.Run(scenario, func(t *testing.T) {
			installer := RemoteServiceInstaller{RunCommand: replacementFailureCommands(t, scenario)}
			attempted, err := installer.stopSecureLinuxReplacement(t.Context(), &fakeSSHClient{}, linuxARM64ServicePlatform, linuxServiceInstallRoot+"/dev-1.2.3", nil)
			if err == nil || attempted {
				t.Fatalf("failure %s attempted stop=%v: %v", scenario, attempted, err)
			}
		})
	}
}

func replacementFailureCommands(t *testing.T, scenario string) func(context.Context, sshClient, string) (string, error) {
	return func(_ context.Context, _ sshClient, command string) (string, error) {
		if strings.Contains(command, "systemctl stop") {
			t.Fatal("stopped before completing checks")
		}
		if strings.Contains(command, "cat --") {
			switch scenario {
			case "read-error":
				return "", errors.New("read denied")
			case "invalid-json":
				return "{", nil
			case "invalid-path":
				return `{"version":"bad","path":"/tmp/bad"}`, nil
			}
			return "", nil
		}
		if scenario == "inspect-error" {
			return "", errors.New("systemd unavailable")
		}
		return "masked", nil
	}
}

func TestSecureReplacementStopScriptWaitsAndRejectsFailedStops(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	for _, scenario := range []string{"success", "stop-failure", "still-active", "disable-failure"} {
		t.Run(scenario, func(t *testing.T) { testSecureStopScript(t, scenario) })
	}
}

func testSecureStopScript(t *testing.T, scenario string) {
	t.Helper()
	directory := t.TempDir()
	script := `#!/bin/sh
case "$1" in
stop)
 [ "$STOP_CASE" != stop-failure ] || exit 1
 sleep 0.05
 touch "$STOP_DONE"
 ;;
show)
 test -f "$STOP_DONE" || exit 2
 if [ "$STOP_CASE" = still-active ]; then echo active; else echo inactive; fi
 ;;
disable)
 touch "$STOP_DONE.disable-attempted"
 test -f "$STOP_DONE" || exit 2
 [ "$STOP_CASE" != disable-failure ] || exit 4
 ;;
esac
`
	if err := os.WriteFile(filepath.Join(directory, "systemctl"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "sudo"), []byte("#!/bin/sh\nshift\nexec \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	installer := RemoteServiceInstaller{RunCommand: func(_ context.Context, _ sshClient, command string) (string, error) {
		if strings.Contains(command, "cat --") {
			return "", nil
		}
		if strings.Contains(command, "--property=LoadState") {
			return "loaded", nil
		}
		cmd := exec.Command("sh", "-c", command)
		cmd.Env = append(os.Environ(), "PATH="+directory+string(os.PathListSeparator)+os.Getenv("PATH"), "STOP_CASE="+scenario, "STOP_DONE="+filepath.Join(directory, "stopped"))
		output, err := cmd.CombinedOutput()
		return string(output), err
	}}
	attempted, err := installer.stopSecureLinuxReplacement(t.Context(), &fakeSSHClient{}, linuxARM64ServicePlatform, linuxServiceInstallRoot+"/dev-1.2.3", nil)
	if !attempted || (err != nil) != (scenario != "success") {
		t.Fatalf("scenario %s attempted=%v err=%v", scenario, attempted, err)
	}
	_, disableErr := os.Stat(filepath.Join(directory, "stopped.disable-attempted"))
	wantDisable := scenario == "success" || scenario == "disable-failure"
	if (disableErr == nil) != wantDisable {
		t.Fatalf("scenario %s: unexpected boot disable attempt: %v", scenario, disableErr)
	}
}

func TestSecureInstallValidationAndStopPrecedeReplacement(t *testing.T) {
	for _, failure := range []string{"signature", "preflight", "upload", "stop", "extract"} {
		t.Run(failure, func(t *testing.T) { testSecureInstallFailureOrder(t, failure) })
	}
}

func testSecureInstallFailureOrder(t *testing.T, failure string) {
	t.Helper()
	archive := filepath.Join(t.TempDir(), "controllers.tar.gz")
	if err := os.WriteFile(archive, mustTarGzArchiveBytes(t, map[string]string{"credential-contract.json": `{"version":1,"token_format":"sha256-v1","runtime_tls":true}`}), 0600); err != nil {
		t.Fatal(err)
	}
	var events []string
	locked := false
	record := func(event string) error {
		if !locked {
			t.Fatal("installation mutated services outside the lifecycle lock")
		}
		events = append(events, event)
		if event == failure {
			return fmt.Errorf("injected %s failure", event)
		}
		return nil
	}
	installer := RemoteServiceInstaller{
		LockServices: func(_ context.Context, _ sshClient, _ string, installer RemoteServiceInstaller) (RemoteServiceInstaller, func(), error) {
			locked = true
			return installer, func() { locked = false }, nil
		},
		Dial: func(context.Context, string, string, *ssh.ClientConfig) (sshClient, error) {
			return &fakeSSHClient{}, nil
		},
		verifyPackage: func(context.Context, ServicePackageRef) error { return record("signature") },
		UploadArchive: func(context.Context, sshClient, string, string) error { return record("upload") },
		RunCommand: func(_ context.Context, _ sshClient, command string) (string, error) {
			switch {
			case strings.Contains(command, "sudo -n true"):
				return "", record("preflight")
			case strings.Contains(command, "cat --"):
				return "", nil
			case strings.Contains(command, "--property=LoadState"):
				return "loaded", nil
			case strings.Contains(command, "systemctl stop"):
				return "", record("stop")
			case strings.Contains(command, "tar -xzf"):
				return "", record("extract")
			case strings.Contains(command, "install -d"):
				return "", nil
			default:
				t.Fatalf("unexpected command %s", command)
				return "", nil
			}
		},
	}
	err := installer.Install(t.Context(), InstallOptions{SecureCredentials: true, ServiceAuthToken: "token", ServiceTLS: testServiceTLSMaterial(), Connection: SSHConnectionInfo{Host: "test", Port: 22, Username: "test"}, Package: ServicePackageRef{Platform: linuxARM64ServicePlatform, Version: "dev-1.2.3", FileName: "noca-controllers-linux-arm64-vdev-1.2.3.tar.gz", LocalPath: archive}})
	if locked {
		t.Fatal("installation did not release lifecycle lock")
	}
	if err == nil {
		t.Fatal("expected injected failure")
	}
	sequence := []string{"signature", "preflight", "upload", "stop", "extract"}
	end := 0
	for sequence[end] != failure {
		end++
	}
	if strings.Join(events, ",") != strings.Join(sequence[:end+1], ",") {
		t.Fatalf("unexpected order %v: %v", events, err)
	}
	wantWarning := failure == "stop" || failure == "extract"
	if strings.Contains(err.Error(), "no automatic rollback") != wantWarning {
		t.Fatalf("incorrect failure guidance: %v", err)
	}
}

func TestSecureReplacementStartsDestinationBeforeHealthCheck(t *testing.T) {
	var events []string
	stage := linuxServiceInstallRoot + "/dev-1.2.3"
	installer := RemoteServiceInstaller{
		RunCommand: func(_ context.Context, _ sshClient, command string) (string, error) {
			if command != "sudo -n systemctl start "+shellQuote(secureLinuxUnit(stage)) {
				t.Fatalf("unexpected launch %s", command)
			}
			events = append(events, "start")
			return "", nil
		},
		RunInput: func(_ context.Context, _ sshClient, command string, _ []byte) error {
			if !strings.Contains(command, "8000/health/ready") {
				t.Fatal("missing authenticated service verification")
			}
			events = append(events, "health")
			return nil
		},
	}
	_, err := installer.launchRemoteServices(t.Context(), &fakeSSHClient{}, InstallOptions{SecureCredentials: true, ServiceAuthToken: "token", Package: ServicePackageRef{Platform: linuxARM64ServicePlatform}}, remoteInstallPlan{stageDir: stage})
	if err != nil || strings.Join(events, ",") != "start,health" {
		t.Fatalf("events=%v err=%v", events, err)
	}
}

func replacementSelectionCommands(current string, inspected *[]string, stop *string) func(context.Context, sshClient, string) (string, error) {
	return func(_ context.Context, _ sshClient, command string) (string, error) {
		if strings.Contains(command, "cat --") {
			if current == "" {
				return "", nil
			}
			return fmt.Sprintf(`{"version":%q,"path":%q}`, current, linuxServiceInstallRoot+"/"+current), nil
		}
		if strings.Contains(command, "--property=LoadState") {
			*inspected = append(*inspected, command)
			if current == "" {
				return "not-found", nil
			}
			return "loaded", nil
		}
		if strings.HasPrefix(command, "if [ -f ") {
			return "", nil
		}
		*stop = command
		if strings.Contains(command, "NOCA_SERVICES_STOPPED=true") {
			return "NOCA_SERVICES_STOPPED=true", nil
		}
		return "", nil
	}
}

func TestSecureReplacementLeavesOtherInstallModesAlone(t *testing.T) {
	installer := RemoteServiceInstaller{RunCommand: func(context.Context, sshClient, string) (string, error) {
		t.Fatal("unexpected unit inspection")
		return "", nil
	}}
	for _, opts := range []InstallOptions{
		{Package: ServicePackageRef{Platform: "unsupported"}},
	} {
		attempted, err := installer.stopServicesForInstall(t.Context(), &fakeSSHClient{}, opts, "stage")
		if attempted || err != nil {
			t.Fatalf("unexpected replacement: %v", err)
		}
	}
}

func TestSecureReplacementStopsOldUnitWhenDestinationIsNew(t *testing.T) {
	destination := linuxServiceInstallRoot + "/dev-1.2.3"
	current := linuxServiceInstallRoot + "/1.0.0"
	var stop string
	legacyStopped := false
	installer := RemoteServiceInstaller{RunCommand: func(_ context.Context, _ sshClient, command string) (string, error) {
		switch {
		case strings.Contains(command, "cat --"):
			return fmt.Sprintf(`{"version":"1.0.0","path":%q}`, current), nil
		case strings.Contains(command, "--property=LoadState"):
			if strings.Contains(command, secureLinuxUnit(destination)) {
				return "not-found", nil
			}
			return "loaded", nil
		case command == linuxServiceStopCommand(destination):
			if stop == "" {
				t.Fatal("checked destination listeners before stopping the current unit")
			}
			legacyStopped = true
			return "NOCA_SERVICES_STOPPED=true", nil
		case strings.HasPrefix(command, "if [ -f "):
			return "", nil
		default:
			stop = command
			return "", nil
		}
	}}
	attempted, err := installer.stopSecureLinuxReplacement(t.Context(), &fakeSSHClient{}, linuxARM64ServicePlatform, destination, nil)
	if err != nil || !attempted || !legacyStopped {
		t.Fatalf("attempted=%v err=%v", attempted, err)
	}
	if !strings.Contains(stop, secureLinuxUnit(current)) || strings.Contains(stop, secureLinuxUnit(destination)) {
		t.Fatalf("wrong units stopped: %s", stop)
	}
}

func TestLinuxReplacementStopsLegacyBeforeExtraction(t *testing.T) {
	for _, secure := range []bool{false, true} {
		for _, current := range []string{"", "dev-1.2.3", "1.0.0"} {
			for _, outcome := range []string{"stopped", "stop-error", "unconfirmed", "disable-error"} {
				t.Run(fmt.Sprintf("secure=%t/current=%s/%s", secure, current, outcome), func(t *testing.T) {
					testLinuxLegacyReplacement(t, secure, current, outcome)
				})
			}
		}
	}
}

func testLinuxLegacyReplacement(t *testing.T, secure bool, current, outcome string) {
	t.Helper()
	destination := linuxServiceInstallRoot + "/dev-1.2.3"
	marker, pending := legacyReplacementStageFixture(current, destination)
	extracted := false
	stopAttempts := 0
	disableAttempts := 0
	disableErrors := map[string]error{"disable-error": errors.New("disable failed")}
	extractErr := errors.New("stop fixture after extraction begins")
	installer := RemoteServiceInstaller{
		UploadArchive: func(context.Context, sshClient, string, string) error { return nil },
		RunCommand: func(_ context.Context, _ sshClient, command string) (string, error) {
			switch {
			case command == "create-stage":
				return "", nil
			case strings.Contains(command, "cat --"):
				return marker, nil
			case strings.Contains(command, "--property=LoadState"):
				return "not-found", nil
			case strings.HasPrefix(command, "if [ -f "):
				disableAttempts++
				return "", disableErrors[outcome]
			case command == "extract-package":
				extracted = true
				if len(pending) != 0 || disableAttempts != stopAttempts {
					t.Fatalf("extraction began before stopping stages and retiring their units: pending=%v stops=%d disables=%d", pending, stopAttempts, disableAttempts)
				}
				return "", extractErr
			case len(pending) > 0 && command == linuxServiceStopCommand(pending[0]):
				stopAttempts++
				switch outcome {
				case "stop-error":
					return "foreign listener or process could not be stopped", errors.New("exit status 1")
				case "unconfirmed":
					return "", nil
				}
				pending = pending[1:]
				return "NOCA_SERVICES_STOPPED=true", nil
			default:
				t.Fatalf("unexpected replacement command: %s", command)
				return "", nil
			}
		},
	}
	opts := InstallOptions{SecureCredentials: secure, Package: ServicePackageRef{Platform: linuxARM64ServicePlatform}}
	plan := remoteInstallPlan{stageDir: destination, remoteArchive: destination + "/archive", createCmd: "create-stage", extractCmd: "extract-package"}
	err := installer.executeInstallPlan(t.Context(), &fakeSSHClient{}, opts, plan)
	if err == nil || stopAttempts == 0 || !strings.Contains(err.Error(), "no automatic rollback") {
		t.Fatalf("missing stop attempt/failure guidance: attempts=%d err=%v", stopAttempts, err)
	}
	if extracted != (outcome == "stopped") || errors.Is(err, extractErr) != extracted {
		t.Fatalf("incorrect extraction boundary for %s: extracted=%t err=%v", outcome, extracted, err)
	}
}

func TestNonSecureReplacementDisablesOnlyInstalledUnits(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	for _, scenario := range []string{"absent", "installed", "disable-failure"} {
		t.Run(scenario, func(t *testing.T) { testNonSecureReplacementDisable(t, scenario) })
	}
}

func testNonSecureReplacementDisable(t *testing.T, scenario string) {
	t.Helper()
	stage := linuxServiceInstallRoot + "/1.0.0"
	unit := secureLinuxUnit(stage)
	directory := t.TempDir()
	if scenario != "absent" {
		if err := os.WriteFile(filepath.Join(directory, unit), []byte("test unit"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var output string
	installer := RemoteServiceInstaller{RunCommand: func(_ context.Context, _ sshClient, command string) (string, error) {
		if strings.Contains(command, "cat --") {
			return "", nil
		}
		if command == linuxServiceStopCommand(stage) {
			return "NOCA_SERVICES_STOPPED=true", nil
		}
		// Run the retirement command against a temporary unit directory, with
		// no privilege escalation or changes to the host's actual systemd units.
		fixture := `sudo() { shift; "$@"; }
systemctl() { echo "$*"; [ "$DISABLE_CASE" != disable-failure ]; }
`
		command = strings.ReplaceAll(command, "/etc/systemd/system", directory)
		cmd := exec.Command("sh", "-c", fixture+command)
		cmd.Env = append(os.Environ(), "DISABLE_CASE="+scenario)
		raw, err := cmd.CombinedOutput()
		output = string(raw)
		return output, err
	}}
	opts := InstallOptions{SecureCredentials: false, Package: ServicePackageRef{Platform: linuxARM64ServicePlatform}}
	attempted, err := installer.stopServicesForInstall(t.Context(), &fakeSSHClient{}, opts, stage)
	want := "disable " + unit + "\n"
	if scenario == "absent" {
		want = ""
	}
	if !attempted || output != want || (err != nil) != (scenario == "disable-failure") {
		t.Fatalf("attempted=%t output=%q err=%v; want output=%q", attempted, output, err, want)
	}
}

func legacyReplacementStageFixture(current, destination string) (string, []string) {
	pending := []string{destination}
	marker := ""
	if current != "" {
		stage := linuxServiceInstallRoot + "/" + current
		marker = fmt.Sprintf(`{"version":%q,"path":%q}`, current, stage)
		if stage != destination {
			pending = append([]string{stage}, pending...)
		}
	}
	return marker, pending
}
