// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package vm

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"strings"
)

func (i RemoteServiceInstaller) stopServicesForInstall(ctx context.Context, client sshClient, opts InstallOptions, destination string) (bool, error) {
	platform := opts.Package.Platform
	if isMacOSServicePlatform(platform) || platform == "windows" {
		stages, err := i.replacementStages(ctx, client, platform, destination)
		if err != nil {
			return false, err
		}
		remoteInstallProgress(opts.Progress, "Stopping managed controllers before replacing package files")
		if platform == "windows" {
			_, err := i.runCommand()(ctx, client, windowsServiceStopStagesCommand(stages))
			return true, err
		}
		return i.stopMacOSReplacement(ctx, client, stages)
	}
	if !isLinuxServicePlatform(platform) {
		return false, nil
	}
	if !opts.SecureCredentials {
		stages, err := i.replacementStages(ctx, client, platform, destination)
		if err != nil {
			return false, err
		}
		return i.stopLegacyLinuxReplacement(ctx, client, stages)
	}
	return i.stopSecureLinuxReplacement(ctx, client, platform, destination, opts.Progress)
}

// Called under the installation lock, after verification, preflight and upload,
// but before extracting over executables or replacing TLS credentials.
// The bool records a stop attempt, including a possibly partial failed stop.
func (i RemoteServiceInstaller) stopSecureLinuxReplacement(ctx context.Context, client sshClient, platform, destination string, progress RemoteInstallProgressFunc) (bool, error) {
	stages, err := i.replacementStages(ctx, client, platform, destination)
	if err != nil {
		return false, err
	}
	var units []string
	var legacyStages []string
	for _, stage := range stages {
		unit := secureLinuxUnit(stage)
		command := "sudo -n systemctl show --property=LoadState --value " + shellQuote(unit)
		state, err := i.runCommand()(ctx, client, command)
		if err != nil {
			return false, fmt.Errorf("inspect controller unit %s: %w", unit, err)
		}
		switch strings.TrimSpace(state) {
		case "not-found":
			legacyStages = append(legacyStages, stage)
			continue
		case "loaded":
			units = append(units, shellQuote(unit))
		default:
			return false, fmt.Errorf("cannot replace controller unit %s with load state %q", unit, strings.TrimSpace(state))
		}
	}
	if len(units) == 0 {
		return i.stopLegacyLinuxReplacement(ctx, client, legacyStages)
	}
	remoteInstallProgress(progress, "Stopping managed controller units before replacing package files")
	// systemctl stop waits for the stop jobs. Do not use --no-block or ignore a
	// failed stop: binaries must not be overwritten while their unit is running.
	command := "set -eu\nsudo -n systemctl stop " + strings.Join(units, " ") + "\n" +
		"for unit in " + strings.Join(units, " ") + "; do\n" +
		" state=$(sudo -n systemctl show --property=ActiveState --value \"$unit\")\n" +
		" case \"$state\" in inactive|failed) ;; *) exit 1 ;; esac\ndone\n" +
		// Retired versions must not compete for the same ports after a reboot.
		// Installation re-enables only the destination unit after replacement.
		"sudo -n systemctl disable " + strings.Join(units, " ")
	if _, err := i.runCommand()(ctx, client, command); err != nil {
		return true, fmt.Errorf("stop managed controller units before replacement: %w", err)
	}
	_, err = i.stopLegacyLinuxReplacement(ctx, client, legacyStages)
	return true, err
}

func (i RemoteServiceInstaller) stopLegacyLinuxReplacement(ctx context.Context, client sshClient, stages []string) (bool, error) {
	// Stop the current stage before inspecting a new destination, whose lifecycle
	// ownership checks would otherwise reject the current stage's listeners.
	for index := len(stages) - 1; index >= 0; index-- {
		stage := stages[index]
		if err := i.stopLinuxServices(ctx, client, stage); err != nil {
			return true, fmt.Errorf("stop legacy controllers in %s before replacement: %w", stage, err)
		}
		// A non-secure install can replace a systemd-managed deployment. Retire
		// its boot registration here, without changing ordinary service stops.
		unit := secureLinuxUnit(stage)
		command := "if [ -f " + shellQuote("/etc/systemd/system/"+unit) + " ]; then sudo -n systemctl disable " + shellQuote(unit) + "; fi"
		if _, err := i.runCommand()(ctx, client, command); err != nil {
			return true, fmt.Errorf("disable controller unit %s before replacement: %w", unit, err)
		}
	}
	return len(stages) > 0, nil
}

func (i RemoteServiceInstaller) replacementStages(ctx context.Context, client sshClient, platform, destination string) ([]string, error) {
	stages := []string{destination}
	root := path.Dir(destination)
	markerPath := path.Join(root, serviceActiveStageFileName)
	// A missing marker is normal for a first installation. Other read failures or
	// malformed markers must not be mistaken for a machine without controllers.
	command := "set -eu\np=" + shellQuote(markerPath) + `
if [ ! -e "$p" ] && [ ! -L "$p" ]; then exit 0; fi
test ! -L "$p"
test -f "$p"
test -s "$p"
cat -- "$p"`
	if platform == "windows" {
		command = encodedPowerShellCommand(fmt.Sprintf(`$ErrorActionPreference = 'Stop'
$marker = %s
if (Test-Path -LiteralPath $marker) {
 $file = Get-Item -LiteralPath $marker
 if ($file.PSIsContainer -or ($file.Attributes -band [IO.FileAttributes]::ReparsePoint) -or $file.Length -eq 0) { throw 'invalid controller stage marker' }
 Get-Content -LiteralPath $marker -Raw
}`, powershellSingleQuote(markerPath)))
	}
	output, err := i.runCommand()(ctx, client, command)
	if err != nil {
		return nil, fmt.Errorf("read controller stage before replacement: %w", err)
	}
	if output == "" {
		return stages, nil
	}
	var marker activeServiceStage
	if err := json.Unmarshal([]byte(output), &marker); err != nil {
		return nil, fmt.Errorf("decode controller stage before replacement: %w", err)
	}
	current, err := validateActiveServiceStage(marker, platform, root)
	if err != nil {
		return nil, err
	}
	if platform == "windows" && !strings.EqualFold(path.Dir(current), root) {
		return nil, fmt.Errorf("active controller stage is outside the installation root")
	}
	if isMacOSServicePlatform(platform) {
		if _, err := i.runCommand()(ctx, client, "test -f "+shellQuote(path.Join(current, "run_macos.sh"))); err != nil {
			return nil, fmt.Errorf("active macOS controller stage is missing run_macos.sh: %w", err)
		}
	}
	same := current == destination
	if platform == "windows" {
		same = strings.EqualFold(current, destination)
	}
	if !same {
		stages = append(stages, current)
	}
	return stages, nil
}

// Inspect both stages before stopping either. The destination may be new, while
// an active marker must reference a usable existing launcher.
func (i RemoteServiceInstaller) stopMacOSReplacement(ctx context.Context, client sshClient, stages []string) (bool, error) {
	var installed []string
	for index, stage := range stages {
		command := "if [ -f " + shellQuote(path.Join(stage, "run_macos.sh")) + " ]; then printf present; fi"
		output, err := i.runCommand()(ctx, client, command)
		if err != nil {
			return false, fmt.Errorf("inspect macOS controller stage: %w", err)
		}
		if output == "present" {
			installed = append(installed, stage)
		} else if index > 0 {
			return false, fmt.Errorf("active macOS controller stage is missing run_macos.sh")
		}
	}
	for _, stage := range installed {
		if err := i.stopMacOSServices(ctx, client, stage); err != nil {
			return true, err
		}
		// Older launchers can report success after bootout fails or a PID file
		// disappears. Confirm the job and its workers are gone before extraction.
		if _, err := i.runCommand()(ctx, client, macOSReplacementStoppedCommand(stage)); err != nil {
			return true, fmt.Errorf("wait for macOS controllers to stop: %w", err)
		}
	}
	return len(installed) > 0, nil
}

func macOSReplacementStoppedCommand(stage string) string {
	return "set -eu\nstage=" + shellQuote(stage) + `
domain="gui/$(id -u)"
label="com.noca.services.$(printf '%s' "$stage" | shasum -a 256 | cut -c1-12)"
attempt=0
while [ "$attempt" -lt 40 ]; do
 remaining=false
 processes=$(ps -axo comm=)
 for name in computer_controller browser_controller terminal_controller; do
  if launchctl print "$domain/$label.$name" >/dev/null 2>&1; then remaining=true; fi
  if printf '%s\n' "$processes" | awk -v root="$stage" -v name="$name" '
   $0 == root "/" name || $0 == root "/dist/" name { found=1 }
   END { exit !found }
  '; then remaining=true; fi
 done
 if [ "$remaining" = false ]; then exit 0; fi
 attempt=$((attempt+1))
 sleep 0.25
done
echo 'macOS controller jobs or processes remain after stop' >&2
exit 1`
}
