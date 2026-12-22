// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/gofrs/flock"

	"github.com/NVIDIA/NOCA/internal/config"
	"github.com/NVIDIA/NOCA/internal/credentials"
	"github.com/NVIDIA/NOCA/internal/managedgateway"
	"github.com/NVIDIA/NOCA/internal/openshell"
	"github.com/NVIDIA/NOCA/internal/sandbox"
)

type managedRuntime interface {
	gatewayCommandRunner
	EnsureBinary(context.Context) (string, error)
	EnsureGatewayBinary(context.Context) (string, error)
	EnsureSandboxBinary(context.Context, string) (string, error)
	RunWithEnv(context.Context, map[string]string, ...string) (openshell.Result, error)
	CurrentCompatibility() openshell.Compatibility
}

const managedRuntimeRequiredErrorMessage = "managed OpenShell runtime is required"

var loadGatewayManifest = managedgateway.Load
var saveGatewayManifest = managedgateway.Save
var loadGatewayDestroyOperation = managedgateway.LoadDestroyOperation
var saveGatewayDestroyOperation = managedgateway.SaveDestroyOperation
var removeGatewayDestroyOperation = managedgateway.RemoveDestroyOperation
var removeGatewayState = os.RemoveAll

type managedGatewayService interface {
	NewOwned(context.Context, managedgateway.Runtime) (managedgateway.Manifest, error)
	Start(context.Context, *managedgateway.Manifest) error
	StartForDestroy(context.Context, *managedgateway.Manifest) error
	Stop(context.Context, *managedgateway.Manifest) error
	RemoveService(context.Context, managedgateway.Manifest) error
	VerifyStopped(context.Context, managedgateway.Manifest) error
}

type managedGatewayObserver interface {
	Observe(context.Context, managedgateway.Manifest) (string, string)
}

var gatewayServiceManager = func() managedGatewayService { return &managedgateway.Manager{} }

type gatewayRegistration struct {
	Name     string `json:"name"`
	Endpoint string `json:"endpoint"`
	Active   bool   `json:"active"`
}
type gatewayStatusView struct {
	Gateway      string `json:"gateway,omitempty"`
	Server       string `json:"server,omitempty"`
	Status       string `json:"status"`
	Version      string `json:"version,omitempty"`
	Ownership    string `json:"ownership,omitempty"`
	Lifecycle    string `json:"lifecycle,omitempty"`
	DestroyStage string `json:"destroy_stage,omitempty"`
	ServiceState string `json:"service_state,omitempty"`
	Diagnostic   string `json:"diagnostic,omitempty"`
}
type liveSandboxIdentity struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Workspace string            `json:"workspace"`
	Phase     string            `json:"phase"`
	Labels    map[string]string `json:"labels"`
}

func withGatewayMutation(ctx context.Context, fn func() error) error {
	if err := os.MkdirAll(config.OpenShellRootDir(), 0o700); err != nil {
		return err
	}
	lock := flock.New(config.OpenShellMutationLockPath(), flock.SetPermissions(0o600))
	locked, err := lock.TryLockContext(ctx, 100*time.Millisecond)
	if err != nil {
		return err
	}
	if !locked {
		return errors.New("another gateway mutation is in progress")
	}
	defer func() { _ = lock.Unlock() }()
	return fn()
}

func runGatewayStart(ctx context.Context, stdout io.Writer) error {
	return withGatewayMutation(ctx, func() error {
		manifest, err := startManagedGateway(ctx)
		if err != nil {
			return err
		}
		return renderGatewayStart(stdout, manifest)
	})
}

func startManagedGateway(ctx context.Context) (managedgateway.Manifest, error) {
	manifest, fromOperation, loadErr := loadGatewayLifecycleState()
	switch {
	case loadErr != nil && !os.IsNotExist(loadErr):
		return managedgateway.Manifest{}, loadErr
	case fromOperation:
		return managedgateway.Manifest{}, gatewayLifecycleActionError(manifest)
	}

	rt, err := resolveManagedGatewayRuntime()
	if err != nil {
		return managedgateway.Manifest{}, err
	}

	service := gatewayServiceManager()
	if os.IsNotExist(loadErr) {
		manifest, err = service.NewOwned(ctx, rt)
		if err != nil {
			return managedgateway.Manifest{}, err
		}
	}

	if err := service.Start(ctx, &manifest); err != nil {
		return managedgateway.Manifest{}, err
	}
	if err := ensureRegistration(ctx, rt, &manifest); err != nil {
		return managedgateway.Manifest{}, err
	}
	if err := waitGatewayReady(ctx, rt, manifest); err != nil {
		return managedgateway.Manifest{}, err
	}
	return manifest, nil
}

func resolveManagedGatewayRuntime() (managedRuntime, error) {
	base, err := resolveGatewayRuntime(io.Discard)
	if err != nil {
		return nil, err
	}
	rt, ok := base.(managedRuntime)
	if !ok {
		return nil, errors.New(managedRuntimeRequiredErrorMessage)
	}
	return rt, nil
}

func normalizeVersion(v string) string { return strings.TrimPrefix(strings.TrimSpace(v), "v") }

func renderGatewayStart(stdout io.Writer, m managedgateway.Manifest) error {
	if wantJSON() {
		return writeJSON(stdout, gatewayStatusView{Gateway: m.Name, Server: m.Endpoint, Status: "connected", Version: openshell.Version, Ownership: m.Ownership, Lifecycle: m.Lifecycle})
	}
	_, err := fmt.Fprintf(stdout, "gateway %s ready at %s (NOCA-managed, OpenShell %s)\n", m.Name, m.Endpoint, openshell.Version)
	return err
}

func ensureRegistration(ctx context.Context, rt managedRuntime, m *managedgateway.Manifest) error {
	secure := managedgateway.RegistrationProtected(*m)
	store := credentials.Default()
	if secure {
		if err := managedgateway.PrepareRegistration(ctx, *m, store, false); err != nil {
			return err
		}
	}
	regs, err := listGatewayRegistrations(ctx, rt)
	if err != nil {
		return err
	}
	if found, err := selectExistingRegistration(ctx, rt, *m, regs); found || err != nil {
		return err
	}

	environment := map[string]string{"OPENSHELL_LOCAL_TLS_DIR": m.TLSDir}
	if secure {
		root, err := managedgateway.RegistrationConfigDirectory(*m)
		if err != nil {
			return err
		}
		environment["XDG_CONFIG_HOME"] = root
	}
	if _, err = rt.RunWithEnv(ctx, environment, "gateway", "add", m.Endpoint, "--local", "--name", m.Name); err != nil {
		return err
	}
	if secure {
		if err := managedgateway.PersistRegistration(ctx, *m, store); err != nil {
			return err
		}
	}
	m.RegistrationCreated = true
	if err := saveGatewayManifest(*m); err != nil {
		return err
	}
	// Intentionally do not run `gateway select` here. Per docs/cli-protocol-spec.md,
	// status, info, stop, and sandbox operations bind to the managed manifest rather
	// than the user's active OpenShell registration. Selecting on every start would
	// silently overwrite whatever gateway the user has set with their own OpenShell CLI.
	return nil
}

func listGatewayRegistrations(ctx context.Context, rt gatewayCommandRunner) ([]gatewayRegistration, error) {
	result, err := rt.Run(ctx, "gateway", "list", "--output", "json")
	if err != nil {
		return nil, err
	}
	var regs []gatewayRegistration
	if err := json.Unmarshal([]byte(result.Stdout), &regs); err == nil {
		return regs, nil
	}
	var wrapped struct {
		Gateways []gatewayRegistration `json:"gateways"`
	}
	if err := json.Unmarshal([]byte(result.Stdout), &wrapped); err != nil {
		return nil, fmt.Errorf("decode OpenShell gateway list: %w", err)
	}
	return wrapped.Gateways, nil
}

func readGatewayStatus(ctx context.Context, rt gatewayCommandRunner, reg gatewayRegistration) (gatewayStatusView, error) {
	result, err := rt.Run(ctx, "--gateway", reg.Name, "--gateway-endpoint", reg.Endpoint, "status", "--output", "json")
	if err != nil {
		return gatewayStatusView{Gateway: reg.Name, Server: reg.Endpoint, Status: "disconnected", Diagnostic: err.Error()}, err
	}
	var raw struct {
		Status         string `json:"status"`
		Version        string `json:"version"`
		Authentication struct {
			Status string `json:"status"`
		} `json:"authentication"`
	}
	if err := json.Unmarshal([]byte(result.Stdout), &raw); err != nil {
		return gatewayStatusView{}, fmt.Errorf("decode OpenShell status: %w", err)
	}
	status := strings.ToLower(raw.Status)
	if raw.Authentication.Status != "authenticated" {
		status = "unauthenticated"
	}
	if status == "" {
		status = "disconnected"
	}
	// The managed manifest is authoritative for identity. OpenShell can report
	// its independently active registration in display fields even when the
	// command itself is explicitly scoped to this managed endpoint.
	return gatewayStatusView{Gateway: reg.Name, Server: reg.Endpoint, Status: status, Version: raw.Version}, nil
}

func waitGatewayReady(ctx context.Context, rt gatewayCommandRunner, m managedgateway.Manifest) error {
	deadline := time.NewTimer(45 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		status, err := readGatewayStatus(ctx, rt, gatewayRegistration{Name: m.Name, Endpoint: m.Endpoint})
		if err == nil && status.Status == "connected" && normalizeVersion(status.Version) == normalizeVersion(openshell.Version) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("gateway %s did not become ready at %s", m.Name, m.Endpoint)
		case <-tick.C:
		}
	}
}

func runGatewaySelect(ctx context.Context, stdout io.Writer, name string) error {
	return withGatewayMutation(ctx, func() error {
		return selectManagedGateway(ctx, stdout, name)
	})
}

func selectManagedGateway(ctx context.Context, stdout io.Writer, name string) error {
	m, _, err := loadGatewayLifecycleState()
	if os.IsNotExist(err) {
		return printNoGatewayConfigured(stdout)
	}
	if err != nil {
		return err
	}
	if name != m.Name {
		return fmt.Errorf("gateway %q is not the NOCA-managed gateway %q", name, m.Name)
	}
	if m.Lifecycle != "" && m.Lifecycle != managedgateway.LifecycleRunning && m.Lifecycle != managedgateway.LifecycleStopped {
		return gatewayLifecycleActionError(m)
	}
	rt, err := resolveManagedGatewayRuntime()
	if err != nil {
		return err
	}
	if err := ensureRegistration(ctx, rt, &m); err != nil {
		return err
	}
	// Explicit `noca gateway select <name>` is the only path that should change the
	// user's active OpenShell registration. `noca gateway start` must not.
	if _, err := rt.Run(ctx, "gateway", "select", m.Name); err != nil {
		return err
	}
	if wantJSON() {
		return writeJSON(stdout, map[string]any{"gateway": name, "selected": true})
	}
	_, err = fmt.Fprintf(stdout, "selected gateway %s\n", name)
	return err
}

func runGatewayStatus(ctx context.Context, stdout io.Writer) error {
	m, fromOperation, err := loadGatewayLifecycleState()
	if os.IsNotExist(err) {
		return printNoGatewayConfigured(stdout)
	}
	if err != nil {
		return err
	}
	if fromOperation {
		return renderGatewayView(stdout, gatewayStatusView{
			Gateway:      m.Name,
			Server:       m.Endpoint,
			Status:       "stopped",
			Ownership:    m.Ownership,
			Lifecycle:    m.Lifecycle,
			DestroyStage: m.DestroyStage,
			ServiceState: managedgateway.LifecycleStopped,
			Diagnostic:   "gateway destruction is incomplete at the state stage; rerun `noca gateway destroy`",
		})
	}
	reg := gatewayRegistration{Name: m.Name, Endpoint: m.Endpoint, Active: true}
	view := gatewayStatusView{Gateway: m.Name, Server: m.Endpoint, Status: "unknown", Ownership: m.Ownership, Lifecycle: m.Lifecycle, DestroyStage: m.DestroyStage}
	rt, resolveErr := resolveGatewayRuntime(io.Discard)
	if resolveErr != nil {
		view.Diagnostic = resolveErr.Error()
	} else {
		remote, statusErr := readGatewayStatus(ctx, rt, reg)
		view.Status, view.Version = remote.Status, remote.Version
		if remote.Server != "" {
			view.Server = remote.Server
		}
		if statusErr != nil {
			view.Diagnostic = statusErr.Error()
		}
	}
	enrichGatewayView(ctx, &view, reg)
	return renderGatewayView(stdout, view)
}

func runGatewayInfo(ctx context.Context, stdout io.Writer) error {
	// OpenShell's `gateway info` describes its independently active local
	// registration and does not honor connection scoping consistently. The
	// explicitly scoped status endpoint provides every field in our managed
	// info view, so use it without merging active-registration state.
	return runGatewayStatus(ctx, stdout)
}

func enrichGatewayView(ctx context.Context, v *gatewayStatusView, reg gatewayRegistration) {
	m, err := loadGatewayManifest()
	if err != nil || m.Name != reg.Name || m.Endpoint != reg.Endpoint {
		return
	}

	v.Ownership = m.Ownership
	v.Lifecycle = m.Lifecycle
	v.DestroyStage = m.DestroyStage
	if observer, ok := gatewayServiceManager().(managedGatewayObserver); ok {
		actual, diagnostic := observer.Observe(ctx, m)
		v.ServiceState = actual
		appendGatewayDiagnostic(v, diagnostic)
	}
	if v.ServiceState != managedgateway.LifecycleStopped {
		return
	}

	v.Status = "stopped"
	if v.Lifecycle == managedgateway.LifecycleStopped && strings.Contains(strings.ToLower(v.Diagnostic), "connection refused") {
		v.Diagnostic = ""
	}
}

func appendGatewayDiagnostic(v *gatewayStatusView, diagnostic string) {
	if diagnostic == "" {
		return
	}
	if v.Diagnostic == "" {
		v.Diagnostic = diagnostic
		return
	}
	v.Diagnostic += "; " + diagnostic
}

func renderGatewayView(stdout io.Writer, v gatewayStatusView) error {
	if wantJSON() {
		return writeJSON(stdout, v)
	}
	if _, err := fmt.Fprintf(stdout, "Gateway: %s\nServer: %s\nStatus: %s\n", v.Gateway, v.Server, v.Status); err != nil {
		return err
	}
	if err := writeOptionalGatewayField(stdout, "Version", v.Version); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(stdout, "Ownership: %s\n", v.Ownership); err != nil {
		return err
	}
	if err := writeOptionalGatewayField(stdout, "Lifecycle", v.Lifecycle); err != nil {
		return err
	}
	if err := writeOptionalGatewayField(stdout, "Destroy stage", v.DestroyStage); err != nil {
		return err
	}
	if err := writeOptionalGatewayField(stdout, "Service state", v.ServiceState); err != nil {
		return err
	}
	return writeOptionalGatewayField(stdout, "Diagnostic", v.Diagnostic)
}

func writeOptionalGatewayField(stdout io.Writer, label, value string) error {
	if value == "" {
		return nil
	}
	_, err := fmt.Fprintf(stdout, "%s: %s\n", label, value)
	return err
}

func gatewayLifecycleActionError(m managedgateway.Manifest) error {
	switch m.Lifecycle {
	case managedgateway.LifecycleProvisioning, managedgateway.LifecycleStarting:
		return fmt.Errorf("gateway lifecycle is %s; rerun `noca gateway start`", m.Lifecycle)
	case managedgateway.LifecycleStopping:
		return errors.New("gateway lifecycle is stopping; rerun `noca gateway stop`")
	case managedgateway.LifecycleStopped:
		return errors.New("gateway is stopped; run `noca gateway start`")
	case managedgateway.LifecycleDestroying:
		return errors.New("gateway lifecycle is destroying; rerun `noca gateway destroy`")
	default:
		return fmt.Errorf("gateway lifecycle %q is not operational", m.Lifecycle)
	}
}
func printNoGatewayConfigured(stdout io.Writer) error {
	if wantJSON() {
		return writeJSON(stdout, gatewayStatusView{Status: "not_configured"})
	}
	_, err := fmt.Fprintln(stdout, "No gateway configured. Run `noca gateway start`.")
	return err
}

func loadGatewayLifecycleState() (managedgateway.Manifest, bool, error) {
	manifest, err := loadGatewayManifest()
	if err == nil {
		operation, operationErr := loadGatewayDestroyOperation()
		if os.IsNotExist(operationErr) {
			return manifest, false, nil
		}
		if operationErr != nil {
			return managedgateway.Manifest{}, false, operationErr
		}
		if manifest.Lifecycle != managedgateway.LifecycleDestroying || manifest.DestroyStage != managedgateway.DestroyStageState {
			return managedgateway.Manifest{}, false, errors.New("gateway destroy operation conflicts with the current manifest lifecycle")
		}
		if !sameGatewayDestroyResource(manifest, operation) {
			return managedgateway.Manifest{}, false, errors.New("gateway destroy operation conflicts with the current manifest identity")
		}
		return manifest, true, nil
	}
	if !os.IsNotExist(err) {
		return managedgateway.Manifest{}, false, err
	}
	operation, operationErr := loadGatewayDestroyOperation()
	return operation, operationErr == nil, operationErr
}

func sameGatewayDestroyResource(manifest, operation managedgateway.Manifest) bool {
	return manifest.Name == operation.Name &&
		manifest.Endpoint == operation.Endpoint &&
		manifest.Port == operation.Port &&
		manifest.GatewayRootHash == operation.GatewayRootHash &&
		manifest.ServiceIdentity == operation.ServiceIdentity &&
		manifest.DatabasePath == operation.DatabasePath &&
		manifest.CreatedAt.Equal(operation.CreatedAt)
}

func runGatewayStop(ctx context.Context, stdout io.Writer) error {
	return withGatewayMutation(ctx, func() error {
		m, fromOperation, err := loadGatewayLifecycleState()
		if os.IsNotExist(err) {
			return printNoGatewayConfigured(stdout)
		}
		if err != nil {
			return err
		}
		if fromOperation {
			return gatewayLifecycleActionError(m)
		}
		if err := gatewayServiceManager().Stop(ctx, &m); err != nil {
			return err
		}
		if wantJSON() {
			return writeJSON(stdout, gatewayStatusView{Gateway: m.Name, Server: m.Endpoint, Status: "stopped", Ownership: m.Ownership, Lifecycle: m.Lifecycle})
		}
		_, err = fmt.Fprintf(stdout, "gateway %s stopped; registration and data were preserved\n", m.Name)
		return err
	})
}

func runGatewayDestroy(ctx context.Context, stdout io.Writer, yesValues ...bool) error {
	yes := len(yesValues) > 0 && yesValues[0]
	return withGatewayMutation(ctx, func() error {
		return destroyManagedGateway(ctx, stdout, yes)
	})
}

type gatewayDestroyPlan struct {
	manifest        managedgateway.Manifest
	runtime         managedRuntime
	service         managedGatewayService
	actualLifecycle string
}

func destroyManagedGateway(ctx context.Context, stdout io.Writer, yes bool) error {
	plan, proceed, err := prepareGatewayDestroy(ctx, stdout, yes)
	if err != nil || !proceed {
		return err
	}
	if err := plan.execute(ctx); err != nil {
		return err
	}
	return renderGatewayDestroyed(stdout, plan.manifest)
}

func prepareGatewayDestroy(ctx context.Context, stdout io.Writer, yes bool) (gatewayDestroyPlan, bool, error) {
	m, _, err := loadGatewayLifecycleState()
	if os.IsNotExist(err) {
		return gatewayDestroyPlan{}, false, printNoGatewayConfigured(stdout)
	}
	if err != nil {
		return gatewayDestroyPlan{}, false, err
	}
	rt, err := resolveManagedGatewayRuntime()
	if err != nil {
		return gatewayDestroyPlan{}, false, err
	}

	resuming := m.Lifecycle == managedgateway.LifecycleDestroying
	if err := validateGatewayDestroyRegistration(ctx, rt, m, resuming); err != nil {
		return gatewayDestroyPlan{}, false, err
	}
	proceed, err := confirmGatewayDestroy(stdout, m, resuming, yes)
	if err != nil || !proceed {
		return gatewayDestroyPlan{}, false, err
	}

	actualLifecycle, err := observeGatewayDestroyService(ctx, gatewayServiceManager(), m)
	if err != nil {
		return gatewayDestroyPlan{}, false, err
	}
	if !resuming {
		m.Lifecycle = managedgateway.LifecycleDestroying
		m.DestroyStage = managedgateway.DestroyStageSandboxes
		if err := saveGatewayManifest(m); err != nil {
			return gatewayDestroyPlan{}, false, fmt.Errorf("record gateway destruction intent: %w", err)
		}
	}

	return gatewayDestroyPlan{manifest: m, runtime: rt, service: gatewayServiceManager(), actualLifecycle: actualLifecycle}, true, nil
}

func validateGatewayDestroyRegistration(ctx context.Context, rt gatewayCommandRunner, m managedgateway.Manifest, resuming bool) error {
	if resuming {
		return nil
	}
	// Absence is valid for interrupted provisioning/start. Still inspect the
	// local registry before confirmation so endpoint drift and duplicate managed
	// names fail closed.
	reg, err := optionalManagedRegistration(ctx, rt, m)
	if err != nil {
		return err
	}
	if reg != nil || m.Lifecycle == managedgateway.LifecycleProvisioning || m.Lifecycle == managedgateway.LifecycleStarting {
		return nil
	}
	return fmt.Errorf("managed gateway registration %q is missing; refusing destruction", m.Name)
}

func confirmGatewayDestroy(stdout io.Writer, m managedgateway.Manifest, resuming, yes bool) (bool, error) {
	if resuming || yes {
		return true, nil
	}
	if !isInteractiveSession(stdout) {
		return false, errors.New("gateway destroy requires --yes in non-interactive mode")
	}
	prompt := fmt.Sprintf("Destroy gateway %s and permanently delete every sandbox hosted by it? [y/N]: ", m.Name)
	ok, err := promptForConfirmation(stdout, prompt)
	if err != nil || ok {
		return ok, err
	}
	_, err = fmt.Fprintln(stdout, "Gateway destroy canceled.")
	return false, err
}

func observeGatewayDestroyService(ctx context.Context, service managedGatewayService, m managedgateway.Manifest) (string, error) {
	actualLifecycle := m.Lifecycle
	observer, ok := service.(managedGatewayObserver)
	if !ok {
		return actualLifecycle, nil
	}
	actualLifecycle, diagnostic := observer.Observe(ctx, m)
	if diagnostic != "" && !isLifecycleTransitionDiagnostic(diagnostic) {
		return "", fmt.Errorf("gateway service state is unsafe: %s", diagnostic)
	}
	return actualLifecycle, nil
}

func (p *gatewayDestroyPlan) execute(ctx context.Context) error {
	for {
		done, err := p.executeStage(ctx)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
	}
}

func (p *gatewayDestroyPlan) executeStage(ctx context.Context) (bool, error) {
	switch p.manifest.DestroyStage {
	case managedgateway.DestroyStageSandboxes:
		return false, p.destroySandboxes(ctx)
	case managedgateway.DestroyStageService:
		return false, p.destroyService(ctx)
	case managedgateway.DestroyStageRegistration:
		return false, p.destroyRegistration(ctx)
	case managedgateway.DestroyStageState:
		return true, p.destroyState(ctx)
	default:
		return false, fmt.Errorf("invalid gateway destroy stage %q", p.manifest.DestroyStage)
	}
}

func (p *gatewayDestroyPlan) destroySandboxes(ctx context.Context) error {
	reg, err := optionalManagedRegistration(ctx, p.runtime, p.manifest)
	if err != nil {
		return err
	}
	registration := gatewayRegistration{Name: p.manifest.Name, Endpoint: p.manifest.Endpoint}
	if reg != nil {
		registration = *reg
	}
	if err := p.service.StartForDestroy(ctx, &p.manifest); err != nil {
		return err
	}
	if err := p.ensureReadyForSandboxCleanup(ctx); err != nil {
		return err
	}
	if err := deleteAllLiveSandboxes(ctx, p.runtime, registration); err != nil {
		return err
	}
	return advanceGatewayDestroyStage(&p.manifest, managedgateway.DestroyStageService)
}

func (p *gatewayDestroyPlan) ensureReadyForSandboxCleanup(ctx context.Context) error {
	switch p.actualLifecycle {
	case managedgateway.LifecycleStopped:
		return waitGatewayReady(ctx, p.runtime, p.manifest)
	case managedgateway.LifecycleRunning:
		return nil
	default:
		return fmt.Errorf("cannot resume sandbox cleanup while managed service state is %s", p.actualLifecycle)
	}
}

func (p *gatewayDestroyPlan) destroyService(ctx context.Context) error {
	if err := p.service.RemoveService(ctx, p.manifest); err != nil {
		return err
	}
	if err := p.service.VerifyStopped(ctx, p.manifest); err != nil {
		return err
	}
	return advanceGatewayDestroyStage(&p.manifest, managedgateway.DestroyStageRegistration)
}

func (p *gatewayDestroyPlan) destroyRegistration(ctx context.Context) error {
	if err := removeGatewayRegistrationIfPresent(ctx, p.runtime, p.manifest); err != nil {
		return err
	}
	return advanceGatewayDestroyStage(&p.manifest, managedgateway.DestroyStageState)
}

func (p *gatewayDestroyPlan) destroyState(ctx context.Context) error {
	if err := p.service.VerifyStopped(ctx, p.manifest); err != nil {
		return fmt.Errorf("gateway registration was removed but managed state was retained: %w", err)
	}
	if err := removeGatewayRegistrationIfPresent(ctx, p.runtime, p.manifest); err != nil {
		return err
	}
	if err := saveGatewayDestroyOperation(p.manifest); err != nil {
		return fmt.Errorf("record final gateway destruction intent: %w", err)
	}
	if managedgateway.RegistrationProtected(p.manifest) {
		if err := managedgateway.RetireCredentials(ctx, p.manifest, credentials.Default()); err != nil {
			return err
		}
	}
	if err := removeGatewayState(config.OpenShellGatewayDir()); err != nil {
		return err
	}
	if err := removeGatewayDestroyOperation(); err != nil {
		return fmt.Errorf("clear final gateway destruction intent: %w", err)
	}
	return nil
}

func removeGatewayRegistrationIfPresent(ctx context.Context, rt gatewayCommandRunner, m managedgateway.Manifest) error {
	reg, err := optionalManagedRegistration(ctx, rt, m)
	if err != nil || reg == nil {
		return err
	}
	_, err = rt.Run(ctx, "gateway", "remove", m.Name)
	return err
}

func advanceGatewayDestroyStage(m *managedgateway.Manifest, stage string) error {
	m.DestroyStage = stage
	return saveGatewayManifest(*m)
}

func renderGatewayDestroyed(stdout io.Writer, m managedgateway.Manifest) error {
	if wantJSON() {
		return writeJSON(stdout, map[string]any{"gateway": m.Name, "destroyed": true})
	}
	_, err := fmt.Fprintf(stdout, "destroyed NOCA gateway %s; OpenShell cache retained\n", m.Name)
	return err
}

func isLifecycleTransitionDiagnostic(value string) bool {
	for _, prefix := range []string{
		"manifest lifecycle is ",
		"gateway provisioning is incomplete; ",
		"gateway start is incomplete; ",
		"gateway stop is incomplete; ",
		"gateway destruction is incomplete at ",
	} {
		if strings.HasPrefix(value, prefix) {
			return true
		}
	}
	return false
}

func optionalManagedRegistration(ctx context.Context, rt gatewayCommandRunner, m managedgateway.Manifest) (*gatewayRegistration, error) {
	regs, err := listGatewayRegistrations(ctx, rt)
	if err != nil {
		return nil, err
	}
	var found *gatewayRegistration
	for _, reg := range regs {
		if reg.Name != m.Name {
			continue
		}
		if reg.Endpoint != m.Endpoint {
			return nil, errors.New("gateway registration endpoint changed; refusing managed operation")
		}
		if found != nil {
			return nil, errors.New("managed gateway registration is duplicated; refusing managed operation")
		}
		copy := reg
		found = &copy
	}
	return found, nil
}

func deleteAllLiveSandboxes(ctx context.Context, rt gatewayCommandRunner, reg gatewayRegistration) error {
	store := sandbox.NewStore(config.SandboxesPath())
	for {
		items, err := listAllLiveSandboxes(ctx, rt, reg)
		if err != nil {
			return err
		}
		if len(items) == 0 {
			return store.SaveRegistry(nil)
		}
		for _, item := range items {
			args := []string{"--gateway", reg.Name, "--gateway-endpoint", reg.Endpoint, "--workspace", item.Workspace, "sandbox", "delete", item.Name}
			result, err := rt.Run(ctx, args...)
			if err != nil {
				return err
			}
			if err := openshell.WaitSandboxDeletion(ctx, rt, result, item.Name, "--gateway", reg.Name, "--gateway-endpoint", reg.Endpoint, "--workspace", item.Workspace); err != nil {
				return err
			}
		}
	}
}

func listAllLiveSandboxes(ctx context.Context, rt gatewayCommandRunner, reg gatewayRegistration) ([]liveSandboxIdentity, error) {
	result, err := openshell.ListSandboxes(ctx, rt, "--gateway", reg.Name, "--gateway-endpoint", reg.Endpoint)
	if err != nil {
		return nil, err
	}
	return parseLiveSandboxes(result.Stdout)
}

func parseLiveSandboxes(raw string) ([]liveSandboxIdentity, error) {
	var items []liveSandboxIdentity
	if err := json.Unmarshal([]byte(raw), &items); err != nil || items == nil {
		var wrapped struct {
			Sandboxes []liveSandboxIdentity `json:"sandboxes"`
		}
		if wrappedErr := json.Unmarshal([]byte(raw), &wrapped); wrappedErr != nil || wrapped.Sandboxes == nil {
			if err != nil {
				return nil, fmt.Errorf("decode sandbox inventory: %w", err)
			}
			return nil, errors.New("decode sandbox inventory: missing sandboxes")
		}
		items = wrapped.Sandboxes
	}
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		if strings.TrimSpace(item.Name) == "" || strings.TrimSpace(item.Workspace) == "" {
			return nil, errors.New("sandbox inventory contains an incomplete identity")
		}
		key := item.Workspace + "\x00" + item.Name
		if _, exists := seen[key]; exists {
			return nil, fmt.Errorf("sandbox inventory contains duplicate %s/%s", item.Workspace, item.Name)
		}
		seen[key] = struct{}{}
	}
	return items, nil
}

func selectExistingRegistration(ctx context.Context, rt managedRuntime, m managedgateway.Manifest, regs []gatewayRegistration) (bool, error) {
	for _, reg := range regs {
		if reg.Name == m.Name {
			if reg.Endpoint != m.Endpoint {
				return true, fmt.Errorf("gateway registration %q points to %s, want %s", m.Name, reg.Endpoint, m.Endpoint)
			}
			_, err := rt.Run(ctx, "gateway", "select", m.Name)
			return true, err
		}
	}
	return false, nil
}
