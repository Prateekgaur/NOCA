// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NVIDIA/NOCA/internal/config"
	"github.com/NVIDIA/NOCA/internal/managedgateway"
	"github.com/NVIDIA/NOCA/internal/openshell"
	"github.com/NVIDIA/NOCA/internal/sandbox"
)

type fakeManagedGatewayService struct {
	manifest           managedgateway.Manifest
	persisted          *managedgateway.Manifest
	newCalls           int
	startCalls         int
	stopCalls          int
	removeCalls        int
	verifyCalls        int
	observedLifecycle  string
	observeDiagnostic  string
	removeStarted      chan struct{}
	releaseRemove      chan struct{}
	startForDestroyErr error
	removeErr          error
	verifyErrs         []error
}

func (f *fakeManagedGatewayService) NewOwned(context.Context, managedgateway.Runtime) (managedgateway.Manifest, error) {
	f.newCalls++
	return f.manifest, nil
}

func (f *fakeManagedGatewayService) Start(_ context.Context, m *managedgateway.Manifest) error {
	f.startCalls++
	m.Lifecycle = managedgateway.LifecycleRunning
	if f.persisted != nil {
		*f.persisted = *m
	}
	return nil
}

func (f *fakeManagedGatewayService) StartForDestroy(_ context.Context, _ *managedgateway.Manifest) error {
	f.startCalls++
	return f.startForDestroyErr
}

func (f *fakeManagedGatewayService) Stop(_ context.Context, m *managedgateway.Manifest) error {
	f.stopCalls++
	m.Lifecycle = managedgateway.LifecycleStopped
	if f.persisted != nil {
		*f.persisted = *m
	}
	return nil
}

func (f *fakeManagedGatewayService) RemoveService(context.Context, managedgateway.Manifest) error {
	f.removeCalls++
	if f.removeStarted != nil {
		close(f.removeStarted)
	}
	if f.releaseRemove != nil {
		<-f.releaseRemove
	}
	return f.removeErr
}

func (f *fakeManagedGatewayService) VerifyStopped(context.Context, managedgateway.Manifest) error {
	f.verifyCalls++
	if len(f.verifyErrs) > 0 {
		err := f.verifyErrs[0]
		f.verifyErrs = f.verifyErrs[1:]
		return err
	}
	return nil
}

func (f *fakeManagedGatewayService) Observe(_ context.Context, manifest managedgateway.Manifest) (string, string) {
	if f.observedLifecycle != "" {
		return f.observedLifecycle, f.observeDiagnostic
	}
	return manifest.Lifecycle, f.observeDiagnostic
}

type gatewayDestroySignalWriter struct {
	bytes.Buffer
	once   sync.Once
	signal chan struct{}
}

func stubGatewayDestroyOperation(t *testing.T) {
	t.Helper()
	originalLoad := loadGatewayDestroyOperation
	originalSave := saveGatewayDestroyOperation
	originalRemove := removeGatewayDestroyOperation
	var operation *managedgateway.Manifest
	loadGatewayDestroyOperation = func() (managedgateway.Manifest, error) {
		if operation == nil {
			return managedgateway.Manifest{}, os.ErrNotExist
		}
		return *operation, nil
	}
	saveGatewayDestroyOperation = func(value managedgateway.Manifest) error {
		copy := value
		operation = &copy
		return nil
	}
	removeGatewayDestroyOperation = func() error {
		operation = nil
		return nil
	}
	t.Cleanup(func() {
		loadGatewayDestroyOperation = originalLoad
		saveGatewayDestroyOperation = originalSave
		removeGatewayDestroyOperation = originalRemove
	})
}

func (w *gatewayDestroySignalWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.signal) })
	return w.Buffer.Write(p)
}

func TestGatewayStopIsIdempotentWhenManifestIsAlreadyStopped(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	originalLoad, originalService := loadGatewayManifest, gatewayServiceManager
	defer func() {
		loadGatewayManifest = originalLoad
		gatewayServiceManager = originalService
	}()
	service := &fakeManagedGatewayService{}
	gatewayServiceManager = func() managedGatewayService { return service }
	loadGatewayManifest = func() (managedgateway.Manifest, error) {
		return managedgateway.Manifest{Name: "noca-test", Endpoint: "https://127.0.0.1:8080", Ownership: managedgateway.OwnershipOwned, Lifecycle: managedgateway.LifecycleStopped}, nil
	}
	var stdout bytes.Buffer
	if err := runGatewayStop(context.Background(), &stdout); err != nil {
		t.Fatal(err)
	}
	if got := stdout.String(); got != "gateway noca-test stopped; registration and data were preserved\n" {
		t.Fatalf("stdout = %q", got)
	}
	if service.stopCalls != 1 {
		t.Fatalf("stop calls = %d, want actual-state reconciliation", service.stopCalls)
	}
}

func TestStoppedManagedGatewaySuppressesExpectedConnectionRefusedDiagnostic(t *testing.T) {
	originalLoad, originalService := loadGatewayManifest, gatewayServiceManager
	defer func() { loadGatewayManifest, gatewayServiceManager = originalLoad, originalService }()
	gatewayServiceManager = func() managedGatewayService { return &fakeManagedGatewayService{} }
	loadGatewayManifest = func() (managedgateway.Manifest, error) {
		return managedgateway.Manifest{Name: "noca-test", Endpoint: "https://127.0.0.1:8080", Ownership: managedgateway.OwnershipOwned, Lifecycle: managedgateway.LifecycleStopped}, nil
	}

	view := gatewayStatusView{Status: "disconnected", Diagnostic: "tcp connect error: Connection refused (os error 61)"}
	enrichGatewayView(context.Background(), &view, gatewayRegistration{Name: "noca-test", Endpoint: "https://127.0.0.1:8080"})
	if view.Status != "stopped" || view.Diagnostic != "" {
		t.Fatalf("stopped view = %#v, want stopped without expected connection diagnostic", view)
	}

	view.Diagnostic = errors.New("client certificate is invalid").Error()
	enrichGatewayView(context.Background(), &view, gatewayRegistration{Name: "noca-test", Endpoint: "https://127.0.0.1:8080"})
	if view.Diagnostic == "" {
		t.Fatal("unexpected stopped-gateway diagnostics must remain visible")
	}
}

func TestGatewayHelpSurfaceIsExactlySixCommands(t *testing.T) {
	var got []string
	for _, command := range gatewayCmd.Commands() {
		got = append(got, command.Name())
	}
	sort.Strings(got)
	want := []string{"destroy", "info", "select", "start", "status", "stop"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("gateway commands = %v, want %v", got, want)
	}
}

func TestGatewayLifecycleActionErrorsDirectRecovery(t *testing.T) {
	tests := []struct {
		lifecycle string
		want      string
	}{
		{managedgateway.LifecycleProvisioning, "gateway start"},
		{managedgateway.LifecycleStarting, "gateway start"},
		{managedgateway.LifecycleStopping, "gateway stop"},
		{managedgateway.LifecycleStopped, "gateway start"},
		{managedgateway.LifecycleDestroying, "gateway destroy"},
	}
	for _, tc := range tests {
		err := gatewayLifecycleActionError(managedgateway.Manifest{Lifecycle: tc.lifecycle})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("lifecycle %q error = %v, want recovery %q", tc.lifecycle, err, tc.want)
		}
	}
}

func TestOperationalRuntimeResolversRejectEveryNonRunningLifecycle(t *testing.T) {
	originalLoad, originalResolve := loadGatewayManifest, resolveGatewayRuntime
	t.Cleanup(func() { loadGatewayManifest, resolveGatewayRuntime = originalLoad, originalResolve })
	resolveGatewayRuntime = func(io.Writer) (gatewayCommandRunner, error) {
		t.Fatal("non-running lifecycle must be rejected before runtime resolution")
		return nil, nil
	}
	tests := []struct {
		lifecycle string
		stage     string
		want      string
	}{
		{lifecycle: managedgateway.LifecycleProvisioning, want: "gateway start"},
		{lifecycle: managedgateway.LifecycleStarting, want: "gateway start"},
		{lifecycle: managedgateway.LifecycleStopping, want: "gateway stop"},
		{lifecycle: managedgateway.LifecycleStopped, want: "gateway start"},
		{lifecycle: managedgateway.LifecycleDestroying, stage: managedgateway.DestroyStageService, want: "gateway destroy"},
	}
	for _, tc := range tests {
		t.Run(tc.lifecycle, func(t *testing.T) {
			manifest := managedgateway.Manifest{Name: "noca-owned", Endpoint: "https://127.0.0.1:18080", Ownership: managedgateway.OwnershipOwned, Lifecycle: tc.lifecycle, DestroyStage: tc.stage}
			loadGatewayManifest = func() (managedgateway.Manifest, error) { return manifest, nil }
			checks := []func() error{
				func() error { _, err := resolveManifestBoundRuntime(io.Discard, io.Discard); return err },
				func() error { _, err := resolveManifestScopedCommandRuntime(io.Discard); return err },
				func() error {
					_, err := resolveRuntimeForSandboxRecord(sandbox.Record{ID: "sandbox"}, io.Discard)
					return err
				},
			}
			for _, check := range checks {
				if err := check(); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("resolver error = %v, want recovery %q", err, tc.want)
				}
			}
		})
	}
}

func TestGatewaySelectRejectsTransitionalLifecycleBeforeRegistrationMutation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	originalLoad, originalResolve := loadGatewayManifest, resolveGatewayRuntime
	t.Cleanup(func() { loadGatewayManifest, resolveGatewayRuntime = originalLoad, originalResolve })
	resolveGatewayRuntime = func(io.Writer) (gatewayCommandRunner, error) {
		t.Fatal("transitional select must not inspect or recreate registration")
		return nil, nil
	}
	for _, tc := range []struct {
		lifecycle string
		stage     string
		want      string
	}{
		{managedgateway.LifecycleProvisioning, "", "gateway start"},
		{managedgateway.LifecycleStarting, "", "gateway start"},
		{managedgateway.LifecycleStopping, "", "gateway stop"},
		{managedgateway.LifecycleDestroying, managedgateway.DestroyStageRegistration, "gateway destroy"},
	} {
		manifest := managedgateway.Manifest{Name: "noca-owned", Lifecycle: tc.lifecycle, DestroyStage: tc.stage}
		loadGatewayManifest = func() (managedgateway.Manifest, error) { return manifest, nil }
		if err := runGatewaySelect(context.Background(), io.Discard, manifest.Name); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("select lifecycle %q error = %v", tc.lifecycle, err)
		}
	}
}

func TestGatewayStartIgnoresExternalRegistrationsAndCreatesManagedGateway(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	originalResolve, originalLoad, originalSave, originalService := resolveGatewayRuntime, loadGatewayManifest, saveGatewayManifest, gatewayServiceManager
	t.Cleanup(func() {
		resolveGatewayRuntime, loadGatewayManifest, saveGatewayManifest, gatewayServiceManager = originalResolve, originalLoad, originalSave, originalService
	})
	managed := managedgateway.Manifest{Name: "noca-owned", Endpoint: "https://127.0.0.1:18080", Ownership: managedgateway.OwnershipOwned, Lifecycle: managedgateway.LifecycleProvisioning, TLSDir: "/tmp/tls"}
	service := &fakeManagedGatewayService{manifest: managed}
	gatewayServiceManager = func() managedGatewayService { return service }
	loadGatewayManifest = func() (managedgateway.Manifest, error) { return managedgateway.Manifest{}, os.ErrNotExist }
	var saved []managedgateway.Manifest
	saveGatewayManifest = func(m managedgateway.Manifest) error { saved = append(saved, m); return nil }
	fake := &fakeGatewayRuntime{results: []openshell.Result{
		{Stdout: `[{"name":"nemoclaw","endpoint":"https://127.0.0.1:8080","active":true}]`},
		{},
		{},
		{Stdout: `{"status":"connected","authentication":{"status":"authenticated"},"version":"0.1.4"}`},
	}}
	resolveGatewayRuntime = func(io.Writer) (gatewayCommandRunner, error) { return fake, nil }

	if err := runGatewayStart(context.Background(), io.Discard); err != nil {
		t.Fatal(err)
	}
	if service.newCalls != 1 || service.startCalls != 1 {
		t.Fatalf("service calls: new=%d start=%d", service.newCalls, service.startCalls)
	}
	joined := make([]string, len(fake.argsHistory))
	for i, args := range fake.argsHistory {
		joined[i] = strings.Join(args, " ")
	}
	if strings.Contains(strings.Join(joined, "\n"), "--gateway nemoclaw") {
		t.Fatalf("external gateway was probed: %#v", joined)
	}
	if !containsString(joined, "gateway add https://127.0.0.1:18080 --local --name noca-owned") {
		t.Fatalf("managed registration not created: %#v", joined)
	}
	// Regression for issue #129: `noca gateway start` must not change the user's
	// active OpenShell registration. Only an explicit `noca gateway select` may.
	for _, args := range fake.argsHistory {
		if len(args) >= 2 && args[0] == "gateway" && args[1] == "select" {
			t.Fatalf("gateway start must not run `gateway select`; got %#v", args)
		}
	}
	if len(saved) == 0 || saved[len(saved)-1].Ownership != managedgateway.OwnershipOwned {
		t.Fatalf("saved manifests = %#v", saved)
	}
}

func TestGatewayStartReusesOnlyManagedManifest(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	originalResolve, originalLoad, originalSave, originalService := resolveGatewayRuntime, loadGatewayManifest, saveGatewayManifest, gatewayServiceManager
	t.Cleanup(func() {
		resolveGatewayRuntime, loadGatewayManifest, saveGatewayManifest, gatewayServiceManager = originalResolve, originalLoad, originalSave, originalService
	})
	managed := managedgateway.Manifest{Name: "noca-owned", Endpoint: "https://127.0.0.1:18080", Ownership: managedgateway.OwnershipOwned, Lifecycle: managedgateway.LifecycleStopped}
	loadGatewayManifest = func() (managedgateway.Manifest, error) { return managed, nil }
	saveGatewayManifest = func(managedgateway.Manifest) error { return nil }
	service := &fakeManagedGatewayService{}
	gatewayServiceManager = func() managedGatewayService { return service }
	fake := &fakeGatewayRuntime{results: []openshell.Result{
		{Stdout: `[{"name":"nemoclaw","endpoint":"https://127.0.0.1:8080","active":true},{"name":"noca-owned","endpoint":"https://127.0.0.1:18080","active":false}]`},
		{Stdout: `{"status":"connected","authentication":{"status":"authenticated"},"version":"0.1.4"}`},
	}}
	resolveGatewayRuntime = func(io.Writer) (gatewayCommandRunner, error) { return fake, nil }

	if err := runGatewayStart(context.Background(), io.Discard); err != nil {
		t.Fatal(err)
	}
	if service.newCalls != 0 || service.startCalls != 1 {
		t.Fatalf("service calls: new=%d start=%d", service.newCalls, service.startCalls)
	}
	// Regression for issue #129: `noca gateway start` must not run `gateway select`.
	// The user's active OpenShell registration is preserved across restarts.
	want := [][]string{
		{"gateway", "list", "--output", "json"},
		{"--gateway", "noca-owned", "--gateway-endpoint", "https://127.0.0.1:18080", "status", "--output", "json"},
	}
	if !reflect.DeepEqual(fake.argsHistory, want) {
		t.Fatalf("OpenShell calls = %#v, want %#v", fake.argsHistory, want)
	}
}

func TestGatewaySelectAcceptsOnlyManagedManifestName(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	originalResolve, originalLoad := resolveGatewayRuntime, loadGatewayManifest
	t.Cleanup(func() { resolveGatewayRuntime, loadGatewayManifest = originalResolve, originalLoad })
	managed := managedgateway.Manifest{Name: "noca-owned", Endpoint: "https://127.0.0.1:18080", Ownership: managedgateway.OwnershipOwned, TLSDir: "/tmp/tls"}
	loadGatewayManifest = func() (managedgateway.Manifest, error) { return managed, nil }
	resolveGatewayRuntime = func(io.Writer) (gatewayCommandRunner, error) {
		t.Fatal("external selection must be rejected before resolving OpenShell")
		return nil, nil
	}
	if err := runGatewaySelect(context.Background(), io.Discard, "nemoclaw"); err == nil || !strings.Contains(err.Error(), `is not the NOCA-managed gateway "noca-owned"`) {
		t.Fatalf("external select error = %v", err)
	}

	fake := &fakeGatewayRuntime{results: []openshell.Result{
		{Stdout: `[{"name":"noca-owned","endpoint":"https://127.0.0.1:18080","active":false}]`},
		{},
	}}
	resolveGatewayRuntime = func(io.Writer) (gatewayCommandRunner, error) { return fake, nil }
	if err := runGatewaySelect(context.Background(), io.Discard, managed.Name); err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"gateway", "list", "--output", "json"}, {"gateway", "select", managed.Name}}
	if !reflect.DeepEqual(fake.argsHistory, want) {
		t.Fatalf("OpenShell calls = %#v, want %#v", fake.argsHistory, want)
	}
}

func TestGatewaySelectWaitsForDestroyAndCannotRecreateRegistration(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stubGatewayDestroyOperation(t)
	originalResolve, originalLoad, originalSave, originalService := resolveGatewayRuntime, loadGatewayManifest, saveGatewayManifest, gatewayServiceManager
	t.Cleanup(func() {
		resolveGatewayRuntime, loadGatewayManifest, saveGatewayManifest, gatewayServiceManager = originalResolve, originalLoad, originalSave, originalService
	})

	managed := managedgateway.Manifest{Name: "noca-owned", Endpoint: "https://127.0.0.1:18080", Ownership: managedgateway.OwnershipOwned, Lifecycle: managedgateway.LifecycleRunning}
	managedName := managed.Name
	destroyed := make(chan struct{})
	manifestLoaded := make(chan struct{}, 2)
	loadGatewayManifest = func() (managedgateway.Manifest, error) {
		manifestLoaded <- struct{}{}
		select {
		case <-destroyed:
			return managedgateway.Manifest{}, os.ErrNotExist
		default:
			return managed, nil
		}
	}
	saveGatewayManifest = func(value managedgateway.Manifest) error {
		managed = value
		return nil
	}

	removeStarted := make(chan struct{})
	releaseRemove := make(chan struct{})
	service := &fakeManagedGatewayService{removeStarted: removeStarted, releaseRemove: releaseRemove}
	gatewayServiceManager = func() managedGatewayService { return service }
	fake := &fakeGatewayRuntime{results: []openshell.Result{
		{Stdout: `[{"name":"noca-owned","endpoint":"https://127.0.0.1:18080","active":true}]`},
		{Stdout: `[{"name":"noca-owned","endpoint":"https://127.0.0.1:18080","active":true}]`},
		{Stdout: `[]`},
		{Stdout: `[{"name":"noca-owned","endpoint":"https://127.0.0.1:18080","active":true}]`},
		{},
		{Stdout: `[]`},
	}}
	resolveGatewayRuntime = func(io.Writer) (gatewayCommandRunner, error) { return fake, nil }

	destroyWriter := &gatewayDestroySignalWriter{signal: destroyed}
	destroyDone := make(chan error, 1)
	go func() { destroyDone <- runGatewayDestroy(context.Background(), destroyWriter, true) }()
	select {
	case <-removeStarted:
	case err := <-destroyDone:
		t.Fatalf("runGatewayDestroy() ended before service removal: %v", err)
	}
	<-manifestLoaded // Destroy loaded the manifest before entering service removal.

	var selectOutput bytes.Buffer
	selectDone := make(chan error, 1)
	go func() { selectDone <- runGatewaySelect(context.Background(), &selectOutput, managedName) }()

	selectLoadedDuringDestroy := false
	select {
	case <-manifestLoaded:
		selectLoadedDuringDestroy = true
	case <-time.After(100 * time.Millisecond):
	}
	close(releaseRemove)
	if err := <-destroyDone; err != nil {
		t.Fatalf("runGatewayDestroy() error = %v", err)
	}
	if err := <-selectDone; err != nil {
		t.Fatalf("runGatewaySelect() error = %v", err)
	}
	if selectLoadedDuringDestroy {
		t.Fatal("gateway select loaded stale managed state while destroy held the mutation lock")
	}
	if got := selectOutput.String(); got != "No gateway configured. Run `noca gateway start`.\n" {
		t.Fatalf("select output = %q", got)
	}
	if len(fake.argsHistory) != 6 {
		t.Fatalf("OpenShell calls = %#v, want destroy calls only; select must not reconcile registration", fake.argsHistory)
	}
	for _, args := range fake.argsHistory {
		if len(args) >= 2 && args[0] == "gateway" && args[1] == "add" {
			t.Fatalf("gateway select recreated registration after destroy: %#v", fake.argsHistory)
		}
	}
}

func TestGatewayStatusAndInfoAreManifestScoped(t *testing.T) {
	originalResolve, originalLoad := resolveGatewayRuntime, loadGatewayManifest
	t.Cleanup(func() { resolveGatewayRuntime, loadGatewayManifest = originalResolve, originalLoad })
	managed := managedgateway.Manifest{Name: "noca-owned", Endpoint: "https://127.0.0.1:18080", Ownership: managedgateway.OwnershipOwned, Lifecycle: managedgateway.LifecycleRunning}
	loadGatewayManifest = func() (managedgateway.Manifest, error) { return managed, nil }
	fake := &fakeGatewayRuntime{results: []openshell.Result{
		{Stdout: `{"gateway":"external","server":"http://127.0.0.1:9","status":"connected","authentication":{"status":"authenticated"},"version":"0.1.4"}`},
		{Stdout: `{"gateway":"external","server":"http://127.0.0.1:9","status":"connected","authentication":{"status":"authenticated"},"version":"0.1.4"}`},
	}}
	resolveGatewayRuntime = func(io.Writer) (gatewayCommandRunner, error) { return fake, nil }
	var statusOut bytes.Buffer
	if err := runGatewayStatus(context.Background(), &statusOut); err != nil {
		t.Fatal(err)
	}
	var infoOut bytes.Buffer
	if err := runGatewayInfo(context.Background(), &infoOut); err != nil {
		t.Fatal(err)
	}
	for name, output := range map[string]string{"status": statusOut.String(), "info": infoOut.String()} {
		if !strings.Contains(output, "Gateway: "+managed.Name) || !strings.Contains(output, "Server: "+managed.Endpoint) || strings.Contains(output, "127.0.0.1:9") {
			t.Fatalf("%s output trusted external gateway identity:\n%s", name, output)
		}
	}
	prefix := []string{"--gateway", managed.Name, "--gateway-endpoint", managed.Endpoint}
	if len(fake.argsHistory) != 2 {
		t.Fatalf("OpenShell calls = %#v, want one scoped status call per view", fake.argsHistory)
	}
	for _, args := range fake.argsHistory {
		if len(args) < len(prefix) || !reflect.DeepEqual(args[:len(prefix)], prefix) {
			t.Fatalf("unscoped OpenShell call = %#v", args)
		}
		if !reflect.DeepEqual(args[len(prefix):], []string{"status", "--output", "json"}) {
			t.Fatalf("managed view used active-registration command: %#v", args)
		}
	}
}

func TestGatewayStopRestartPreservesSandboxRegistryIdentity(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	originalResolve, originalLoad, originalSave, originalService := resolveGatewayRuntime, loadGatewayManifest, saveGatewayManifest, gatewayServiceManager
	t.Cleanup(func() {
		resolveGatewayRuntime, loadGatewayManifest, saveGatewayManifest, gatewayServiceManager = originalResolve, originalLoad, originalSave, originalService
	})
	managed := managedgateway.Manifest{Name: "noca-owned", Endpoint: "https://127.0.0.1:18080", Ownership: managedgateway.OwnershipOwned, Lifecycle: managedgateway.LifecycleRunning, TLSDir: "/tmp/tls"}
	service := &fakeManagedGatewayService{persisted: &managed}
	gatewayServiceManager = func() managedGatewayService { return service }
	loadGatewayManifest = func() (managedgateway.Manifest, error) { return managed, nil }
	saveGatewayManifest = func(m managedgateway.Manifest) error { managed = m; return nil }
	record := sandbox.Record{ID: "persisted", OpenShellObjectID: "object-123", Workspace: "default", GatewayName: managed.Name, GatewayEndpoint: managed.Endpoint}
	store := sandbox.NewStore(config.SandboxesPath())
	if err := store.SaveRegistry([]sandbox.Record{record}); err != nil {
		t.Fatal(err)
	}
	if err := runGatewayStop(context.Background(), io.Discard); err != nil {
		t.Fatal(err)
	}
	fake := &fakeGatewayRuntime{results: []openshell.Result{
		{Stdout: `[{"name":"noca-owned","endpoint":"https://127.0.0.1:18080","active":true}]`},
		{},
		{Stdout: `{"status":"connected","authentication":{"status":"authenticated"},"version":"0.1.4"}`},
	}}
	resolveGatewayRuntime = func(io.Writer) (gatewayCommandRunner, error) { return fake, nil }
	if err := runGatewayStart(context.Background(), io.Discard); err != nil {
		t.Fatal(err)
	}
	records, err := store.ListSandboxes()
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].ID != record.ID || records[0].OpenShellObjectID != record.OpenShellObjectID {
		t.Fatalf("sandbox registry changed across restart: %#v", records)
	}
	for _, args := range fake.argsHistory {
		if strings.Contains(strings.Join(args, " "), "sandbox delete") {
			t.Fatalf("restart issued sandbox deletion: %#v", fake.argsHistory)
		}
	}
}

func TestGatewayDestroyDeletesEverySandboxAndRetainsCache(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	stubGatewayDestroyOperation(t)
	originalResolve, originalLoad, originalSave, originalService := resolveGatewayRuntime, loadGatewayManifest, saveGatewayManifest, gatewayServiceManager
	t.Cleanup(func() {
		resolveGatewayRuntime, loadGatewayManifest, saveGatewayManifest, gatewayServiceManager = originalResolve, originalLoad, originalSave, originalService
	})
	managed := managedgateway.Manifest{Name: "noca-owned", Endpoint: "https://127.0.0.1:18080", Ownership: managedgateway.OwnershipOwned, Lifecycle: managedgateway.LifecycleRunning}
	loadGatewayManifest = func() (managedgateway.Manifest, error) { return managed, nil }
	saveGatewayManifest = func(value managedgateway.Manifest) error { managed = value; return nil }
	service := &fakeManagedGatewayService{}
	gatewayServiceManager = func() managedGatewayService { return service }
	fake := &fakeGatewayRuntime{results: []openshell.Result{
		{Stdout: `[{"name":"noca-owned","endpoint":"https://127.0.0.1:18080","active":true}]`},
		{Stdout: `[{"name":"noca-owned","endpoint":"https://127.0.0.1:18080","active":true}]`},
		{Stdout: `[{"id":"obj-1","name":"one","workspace":"default","phase":"Ready"},{"id":"obj-2","name":"two","workspace":"other","phase":"Ready"}]`},
		{},
		{},
		{Stdout: `[]`},
		{Stdout: `[{"name":"noca-owned","endpoint":"https://127.0.0.1:18080","active":true}]`},
		{},
		{Stdout: `[]`},
	}}
	resolveGatewayRuntime = func(io.Writer) (gatewayCommandRunner, error) { return fake, nil }
	if err := sandbox.NewStore(config.SandboxesPath()).SaveRegistry([]sandbox.Record{{ID: "one"}, {ID: "stale-local"}}); err != nil {
		t.Fatal(err)
	}
	cacheFile := filepath.Join(config.OpenShellRootDir(), openshell.Version, "darwin-arm64", "openshell")
	if err := os.MkdirAll(filepath.Dir(cacheFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cacheFile, []byte("cached"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(config.OpenShellGatewayDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config.OpenShellGatewayDir(), "state"), []byte("state"), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout bytes.Buffer
	if err := runGatewayDestroy(context.Background(), &stdout, true); err != nil {
		t.Fatal(err)
	}
	if stdout.String() != "destroyed NOCA gateway noca-owned; OpenShell cache retained\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if service.removeCalls != 1 {
		t.Fatalf("remove service calls = %d", service.removeCalls)
	}
	if records, err := sandbox.NewStore(config.SandboxesPath()).ListSandboxes(); err != nil || len(records) != 0 {
		t.Fatalf("registry = %#v, error = %v", records, err)
	}
	if _, err := os.Stat(config.OpenShellGatewayDir()); !os.IsNotExist(err) {
		t.Fatalf("gateway state still exists: %v", err)
	}
	if data, err := os.ReadFile(cacheFile); err != nil || string(data) != "cached" {
		t.Fatalf("cache data = %q, error = %v", data, err)
	}
	wantDeletes := []string{
		"--gateway noca-owned --gateway-endpoint https://127.0.0.1:18080 --workspace default sandbox delete one",
		"--gateway noca-owned --gateway-endpoint https://127.0.0.1:18080 --workspace other sandbox delete two",
	}
	requireRuntimeCalls(t, fake.argsHistory, wantDeletes...)
}

func requireRuntimeCalls(t *testing.T, history [][]string, wants ...string) {
	t.Helper()

	joined := make([]string, len(history))
	for i, args := range history {
		joined[i] = strings.Join(args, " ")
	}
	for _, want := range wants {
		if !containsString(joined, want) {
			t.Fatalf("missing delete %q in %#v", want, joined)
		}
	}
}

func TestGatewayDestroyRequiresYesAndRejectsRegistrationDriftWithoutMutation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	originalResolve, originalLoad, originalService := resolveGatewayRuntime, loadGatewayManifest, gatewayServiceManager
	t.Cleanup(func() {
		resolveGatewayRuntime, loadGatewayManifest, gatewayServiceManager = originalResolve, originalLoad, originalService
	})
	managed := managedgateway.Manifest{Name: "noca-owned", Endpoint: "https://127.0.0.1:18080", Ownership: managedgateway.OwnershipOwned, Lifecycle: managedgateway.LifecycleRunning}
	loadGatewayManifest = func() (managedgateway.Manifest, error) { return managed, nil }
	service := &fakeManagedGatewayService{}
	gatewayServiceManager = func() managedGatewayService { return service }
	fake := &fakeGatewayRuntime{result: openshell.Result{Stdout: `[{"name":"noca-owned","endpoint":"https://127.0.0.1:19090","active":true}]`}}
	resolveGatewayRuntime = func(io.Writer) (gatewayCommandRunner, error) { return fake, nil }
	if err := runGatewayDestroy(context.Background(), io.Discard); err == nil || !strings.Contains(err.Error(), "endpoint changed") {
		t.Fatalf("drift error = %v", err)
	}
	if len(fake.argsHistory) != 1 || service.startCalls != 0 || service.removeCalls != 0 {
		t.Fatalf("mutation occurred: calls=%#v service=%#v", fake.argsHistory, service)
	}

	fake = &fakeGatewayRuntime{result: openshell.Result{Stdout: `[{"name":"noca-owned","endpoint":"https://127.0.0.1:18080","active":true}]`}}
	resolveGatewayRuntime = func(io.Writer) (gatewayCommandRunner, error) { return fake, nil }
	if err := runGatewayDestroy(context.Background(), io.Discard); err == nil || !strings.Contains(err.Error(), "requires --yes") {
		t.Fatalf("non-interactive error = %v", err)
	}
	if len(fake.argsHistory) != 1 || service.removeCalls != 0 {
		t.Fatalf("mutation occurred without --yes: calls=%#v service=%#v", fake.argsHistory, service)
	}
}

func TestGatewayDestroyCancellationPerformsNoGatewayMutation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	originalResolve, originalLoad, originalInteractive, originalPrompt := resolveGatewayRuntime, loadGatewayManifest, isInteractiveSession, promptForConfirmation
	t.Cleanup(func() {
		resolveGatewayRuntime, loadGatewayManifest, isInteractiveSession, promptForConfirmation = originalResolve, originalLoad, originalInteractive, originalPrompt
	})
	managed := managedgateway.Manifest{Name: "noca-owned", Endpoint: "https://127.0.0.1:18080", Ownership: managedgateway.OwnershipOwned, Lifecycle: managedgateway.LifecycleRunning}
	loadGatewayManifest = func() (managedgateway.Manifest, error) { return managed, nil }
	fake := &fakeGatewayRuntime{result: openshell.Result{Stdout: `[{"name":"noca-owned","endpoint":"https://127.0.0.1:18080","active":true}]`}}
	resolveGatewayRuntime = func(io.Writer) (gatewayCommandRunner, error) { return fake, nil }
	isInteractiveSession = func(io.Writer) bool { return true }
	var gotPrompt string
	promptForConfirmation = func(_ io.Writer, prompt string) (bool, error) {
		gotPrompt = prompt
		return false, nil
	}
	var stdout bytes.Buffer
	if err := runGatewayDestroy(context.Background(), &stdout); err != nil {
		t.Fatal(err)
	}
	wantPrompt := "Destroy gateway noca-owned and permanently delete every sandbox hosted by it? [y/N]: "
	if gotPrompt != wantPrompt || stdout.String() != "Gateway destroy canceled.\n" {
		t.Fatalf("prompt = %q, stdout = %q", gotPrompt, stdout.String())
	}
	if len(fake.argsHistory) != 1 {
		t.Fatalf("OpenShell calls after cancellation = %#v", fake.argsHistory)
	}
}

func TestGatewayDestroyRestartsStoppedGatewayBeforeInventory(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stubGatewayDestroyOperation(t)
	originalResolve, originalLoad, originalSave, originalService := resolveGatewayRuntime, loadGatewayManifest, saveGatewayManifest, gatewayServiceManager
	t.Cleanup(func() {
		resolveGatewayRuntime, loadGatewayManifest, saveGatewayManifest, gatewayServiceManager = originalResolve, originalLoad, originalSave, originalService
	})
	managed := managedgateway.Manifest{Name: "noca-owned", Endpoint: "https://127.0.0.1:18080", Ownership: managedgateway.OwnershipOwned, Lifecycle: managedgateway.LifecycleStopped}
	loadGatewayManifest = func() (managedgateway.Manifest, error) { return managed, nil }
	saveGatewayManifest = func(value managedgateway.Manifest) error { managed = value; return nil }
	service := &fakeManagedGatewayService{}
	gatewayServiceManager = func() managedGatewayService { return service }
	fake := &fakeGatewayRuntime{results: []openshell.Result{
		{Stdout: `[{"name":"noca-owned","endpoint":"https://127.0.0.1:18080","active":true}]`},
		{Stdout: `[{"name":"noca-owned","endpoint":"https://127.0.0.1:18080","active":true}]`},
		{Stdout: `{"status":"connected","authentication":{"status":"authenticated"},"version":"0.1.4"}`},
		{Stdout: `[]`},
		{Stdout: `[{"name":"noca-owned","endpoint":"https://127.0.0.1:18080","active":true}]`},
		{},
		{Stdout: `[]`},
	}}
	resolveGatewayRuntime = func(io.Writer) (gatewayCommandRunner, error) { return fake, nil }
	if err := runGatewayDestroy(context.Background(), io.Discard, true); err != nil {
		t.Fatal(err)
	}
	if service.startCalls != 1 || service.removeCalls != 1 {
		t.Fatalf("service calls: start=%d remove=%d", service.startCalls, service.removeCalls)
	}
	if len(fake.argsHistory) < 4 || fake.argsHistory[2][4] != "status" || fake.argsHistory[3][4] != "sandbox" || fake.argsHistory[3][5] != "list" {
		t.Fatalf("gateway was not readied before inventory: %#v", fake.argsHistory)
	}
}

func TestGatewayDestroyUsesObservedStoppedStateInsteadOfRunningManifest(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stubGatewayDestroyOperation(t)
	originalResolve, originalLoad, originalSave, originalService := resolveGatewayRuntime, loadGatewayManifest, saveGatewayManifest, gatewayServiceManager
	t.Cleanup(func() {
		resolveGatewayRuntime, loadGatewayManifest, saveGatewayManifest, gatewayServiceManager = originalResolve, originalLoad, originalSave, originalService
	})
	managed := managedgateway.Manifest{Name: "noca-owned", Endpoint: "https://127.0.0.1:18080", Ownership: managedgateway.OwnershipOwned, Lifecycle: managedgateway.LifecycleRunning}
	loadGatewayManifest = func() (managedgateway.Manifest, error) { return managed, nil }
	saveGatewayManifest = func(value managedgateway.Manifest) error { managed = value; return nil }
	service := &fakeManagedGatewayService{observedLifecycle: managedgateway.LifecycleStopped, observeDiagnostic: "manifest lifecycle is running but the managed service is stopped"}
	gatewayServiceManager = func() managedGatewayService { return service }
	fake := &fakeGatewayRuntime{results: []openshell.Result{
		{Stdout: `[{"name":"noca-owned","endpoint":"https://127.0.0.1:18080","active":true}]`},
		{Stdout: `[{"name":"noca-owned","endpoint":"https://127.0.0.1:18080","active":true}]`},
		{Stdout: `{"status":"connected","authentication":{"status":"authenticated"},"version":"0.1.4"}`},
		{Stdout: `[]`},
		{Stdout: `[{"name":"noca-owned","endpoint":"https://127.0.0.1:18080","active":true}]`},
		{},
		{Stdout: `[]`},
	}}
	resolveGatewayRuntime = func(io.Writer) (gatewayCommandRunner, error) { return fake, nil }
	if err := runGatewayDestroy(context.Background(), io.Discard, true); err != nil {
		t.Fatal(err)
	}
	if service.startCalls != 1 || service.removeCalls != 1 || service.verifyCalls != 2 {
		t.Fatalf("service calls: start=%d remove=%d verify=%d", service.startCalls, service.removeCalls, service.verifyCalls)
	}
}

func TestGatewayDestroyResumesRegistrationStageWithoutConfirmation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stubGatewayDestroyOperation(t)
	originalResolve, originalLoad, originalSave, originalService, originalInteractive, originalPrompt := resolveGatewayRuntime, loadGatewayManifest, saveGatewayManifest, gatewayServiceManager, isInteractiveSession, promptForConfirmation
	t.Cleanup(func() {
		resolveGatewayRuntime, loadGatewayManifest, saveGatewayManifest, gatewayServiceManager = originalResolve, originalLoad, originalSave, originalService
		isInteractiveSession, promptForConfirmation = originalInteractive, originalPrompt
	})
	managed := managedgateway.Manifest{Name: "noca-owned", Endpoint: "https://127.0.0.1:18080", Ownership: managedgateway.OwnershipOwned, Lifecycle: managedgateway.LifecycleDestroying, DestroyStage: managedgateway.DestroyStageRegistration}
	loadGatewayManifest = func() (managedgateway.Manifest, error) { return managed, nil }
	var saved []managedgateway.Manifest
	saveGatewayManifest = func(value managedgateway.Manifest) error {
		managed = value
		saved = append(saved, value)
		return nil
	}
	service := &fakeManagedGatewayService{observedLifecycle: managedgateway.LifecycleStopped}
	gatewayServiceManager = func() managedGatewayService { return service }
	fake := &fakeGatewayRuntime{results: []openshell.Result{{Stdout: `[]`}, {Stdout: `[]`}}}
	resolveGatewayRuntime = func(io.Writer) (gatewayCommandRunner, error) { return fake, nil }
	isInteractiveSession = func(io.Writer) bool { return true }
	promptForConfirmation = func(io.Writer, string) (bool, error) {
		t.Fatal("resumed destruction must not prompt again")
		return false, nil
	}

	if err := runGatewayDestroy(context.Background(), io.Discard); err != nil {
		t.Fatal(err)
	}
	if len(saved) != 1 || saved[0].DestroyStage != managedgateway.DestroyStageState {
		t.Fatalf("saved manifests = %#v, want state-stage advancement", saved)
	}
	if service.startCalls != 0 || service.removeCalls != 0 || service.verifyCalls != 1 {
		t.Fatalf("service calls: start=%d remove=%d verify=%d", service.startCalls, service.removeCalls, service.verifyCalls)
	}
	for _, args := range fake.argsHistory {
		if strings.Join(args, " ") == "gateway add https://127.0.0.1:18080 --local --name noca-owned" {
			t.Fatalf("resumed destroy recreated registration: %#v", fake.argsHistory)
		}
	}
}

func TestGatewayDestroySupersedesProvisioningWithoutCreatingRegistration(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stubGatewayDestroyOperation(t)
	originalResolve, originalLoad, originalSave, originalService := resolveGatewayRuntime, loadGatewayManifest, saveGatewayManifest, gatewayServiceManager
	t.Cleanup(func() {
		resolveGatewayRuntime, loadGatewayManifest, saveGatewayManifest, gatewayServiceManager = originalResolve, originalLoad, originalSave, originalService
	})
	managed := managedgateway.Manifest{Name: "noca-owned", Endpoint: "https://127.0.0.1:18080", Ownership: managedgateway.OwnershipOwned, Lifecycle: managedgateway.LifecycleProvisioning}
	loadGatewayManifest = func() (managedgateway.Manifest, error) { return managed, nil }
	saveGatewayManifest = func(value managedgateway.Manifest) error { managed = value; return nil }
	service := &fakeManagedGatewayService{observedLifecycle: managedgateway.LifecycleStopped, observeDiagnostic: "gateway provisioning is incomplete; managed service is stopped"}
	gatewayServiceManager = func() managedGatewayService { return service }
	fake := &fakeGatewayRuntime{results: []openshell.Result{
		{Stdout: `[]`},
		{Stdout: `[]`},
		{Stdout: `{"status":"connected","authentication":{"status":"authenticated"},"version":"0.1.4"}`},
		{Stdout: `[]`},
		{Stdout: `[]`},
		{Stdout: `[]`},
	}}
	resolveGatewayRuntime = func(io.Writer) (gatewayCommandRunner, error) { return fake, nil }

	if err := runGatewayDestroy(context.Background(), io.Discard, true); err != nil {
		t.Fatal(err)
	}
	if service.startCalls != 1 || service.removeCalls != 1 {
		t.Fatalf("service calls: start=%d remove=%d", service.startCalls, service.removeCalls)
	}
	for _, args := range fake.argsHistory {
		if len(args) >= 2 && args[0] == "gateway" && args[1] == "add" {
			t.Fatalf("destroy recreated a never-created registration: %#v", fake.argsHistory)
		}
	}
}

func TestGatewayDestroyFailuresRetainCurrentDurableStage(t *testing.T) {
	wantErr := errors.New("simulated destroy interruption")
	tests := []struct {
		name      string
		stage     string
		service   *fakeManagedGatewayService
		runtime   *fakeGatewayRuntime
		failStage string
	}{
		{
			name:    "sandbox cleanup",
			stage:   managedgateway.DestroyStageSandboxes,
			service: &fakeManagedGatewayService{observedLifecycle: managedgateway.LifecycleRunning},
			runtime: &fakeGatewayRuntime{results: []openshell.Result{{Stdout: `[{"name":"noca-owned","endpoint":"https://127.0.0.1:18080"}]`}, {}}, errs: []error{nil, wantErr}},
		},
		{
			name:    "service removal",
			stage:   managedgateway.DestroyStageService,
			service: &fakeManagedGatewayService{observedLifecycle: managedgateway.LifecycleStopped, removeErr: wantErr},
			runtime: &fakeGatewayRuntime{},
		},
		{
			name:    "registration removal",
			stage:   managedgateway.DestroyStageRegistration,
			service: &fakeManagedGatewayService{observedLifecycle: managedgateway.LifecycleStopped},
			runtime: &fakeGatewayRuntime{results: []openshell.Result{{Stdout: `[{"name":"noca-owned","endpoint":"https://127.0.0.1:18080"}]`}, {}}, errs: []error{nil, wantErr}},
		},
		{
			name:    "final verification",
			stage:   managedgateway.DestroyStageState,
			service: &fakeManagedGatewayService{observedLifecycle: managedgateway.LifecycleStopped, verifyErrs: []error{wantErr}},
			runtime: &fakeGatewayRuntime{},
		},
		{
			name:      "sandbox stage advancement",
			stage:     managedgateway.DestroyStageSandboxes,
			service:   &fakeManagedGatewayService{observedLifecycle: managedgateway.LifecycleRunning},
			runtime:   &fakeGatewayRuntime{results: []openshell.Result{{Stdout: `[{"name":"noca-owned","endpoint":"https://127.0.0.1:18080"}]`}, {Stdout: `[]`}}},
			failStage: managedgateway.DestroyStageService,
		},
		{
			name:      "service stage advancement",
			stage:     managedgateway.DestroyStageService,
			service:   &fakeManagedGatewayService{observedLifecycle: managedgateway.LifecycleStopped},
			runtime:   &fakeGatewayRuntime{},
			failStage: managedgateway.DestroyStageRegistration,
		},
		{
			name:      "registration stage advancement",
			stage:     managedgateway.DestroyStageRegistration,
			service:   &fakeManagedGatewayService{observedLifecycle: managedgateway.LifecycleStopped},
			runtime:   &fakeGatewayRuntime{results: []openshell.Result{{Stdout: `[{"name":"noca-owned","endpoint":"https://127.0.0.1:18080"}]`}, {}}},
			failStage: managedgateway.DestroyStageState,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			originalResolve, originalLoad, originalSave, originalService, originalPrompt := resolveGatewayRuntime, loadGatewayManifest, saveGatewayManifest, gatewayServiceManager, promptForConfirmation
			t.Cleanup(func() {
				resolveGatewayRuntime, loadGatewayManifest, saveGatewayManifest, gatewayServiceManager, promptForConfirmation = originalResolve, originalLoad, originalSave, originalService, originalPrompt
			})
			managed := managedgateway.Manifest{Name: "noca-owned", Endpoint: "https://127.0.0.1:18080", Ownership: managedgateway.OwnershipOwned, Lifecycle: managedgateway.LifecycleDestroying, DestroyStage: tc.stage}
			loadGatewayManifest = func() (managedgateway.Manifest, error) { return managed, nil }
			saveGatewayManifest = func(value managedgateway.Manifest) error {
				if value.DestroyStage == tc.failStage && tc.failStage != "" {
					return wantErr
				}
				managed = value
				return nil
			}
			gatewayServiceManager = func() managedGatewayService { return tc.service }
			resolveGatewayRuntime = func(io.Writer) (gatewayCommandRunner, error) { return tc.runtime, nil }
			promptForConfirmation = func(io.Writer, string) (bool, error) {
				t.Fatal("resumed destroy must not prompt")
				return false, nil
			}

			err := runGatewayDestroy(context.Background(), io.Discard)
			if !errors.Is(err, wantErr) {
				t.Fatalf("runGatewayDestroy() error = %v", err)
			}
			if managed.Lifecycle != managedgateway.LifecycleDestroying || managed.DestroyStage != tc.stage {
				t.Fatalf("durable manifest after failure = %+v", managed)
			}
		})
	}
}

func TestGatewayDestroyRetriesAfterRegistrationWasRemovedBeforeStageSave(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stubGatewayDestroyOperation(t)
	originalResolve, originalLoad, originalSave, originalService := resolveGatewayRuntime, loadGatewayManifest, saveGatewayManifest, gatewayServiceManager
	t.Cleanup(func() {
		resolveGatewayRuntime, loadGatewayManifest, saveGatewayManifest, gatewayServiceManager = originalResolve, originalLoad, originalSave, originalService
	})
	managed := managedgateway.Manifest{Name: "noca-owned", Endpoint: "https://127.0.0.1:18080", Ownership: managedgateway.OwnershipOwned, Lifecycle: managedgateway.LifecycleDestroying, DestroyStage: managedgateway.DestroyStageRegistration}
	loadGatewayManifest = func() (managedgateway.Manifest, error) { return managed, nil }
	wantErr := errors.New("simulated manifest save interruption")
	failSave := true
	saveGatewayManifest = func(value managedgateway.Manifest) error {
		if failSave && value.DestroyStage == managedgateway.DestroyStageState {
			return wantErr
		}
		managed = value
		return nil
	}
	service := &fakeManagedGatewayService{observedLifecycle: managedgateway.LifecycleStopped}
	gatewayServiceManager = func() managedGatewayService { return service }
	first := &fakeGatewayRuntime{results: []openshell.Result{{Stdout: `[{"name":"noca-owned","endpoint":"https://127.0.0.1:18080"}]`}, {}}}
	resolveGatewayRuntime = func(io.Writer) (gatewayCommandRunner, error) { return first, nil }
	if err := runGatewayDestroy(context.Background(), io.Discard); !errors.Is(err, wantErr) {
		t.Fatalf("first destroy error = %v", err)
	}
	if managed.DestroyStage != managedgateway.DestroyStageRegistration {
		t.Fatalf("stage after interrupted save = %q", managed.DestroyStage)
	}

	failSave = false
	second := &fakeGatewayRuntime{results: []openshell.Result{{Stdout: `[]`}, {Stdout: `[]`}}}
	resolveGatewayRuntime = func(io.Writer) (gatewayCommandRunner, error) { return second, nil }
	if err := runGatewayDestroy(context.Background(), io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, args := range second.argsHistory {
		if len(args) >= 2 && args[0] == "gateway" && args[1] == "remove" {
			t.Fatalf("registration retry repeated an already-completed removal: %#v", second.argsHistory)
		}
	}
}

func TestGatewayDestroyStateRemovalFailureRetainsFinalStage(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stubGatewayDestroyOperation(t)
	originalResolve, originalLoad, originalSave, originalService, originalRemove := resolveGatewayRuntime, loadGatewayManifest, saveGatewayManifest, gatewayServiceManager, removeGatewayState
	t.Cleanup(func() {
		resolveGatewayRuntime, loadGatewayManifest, saveGatewayManifest, gatewayServiceManager, removeGatewayState = originalResolve, originalLoad, originalSave, originalService, originalRemove
	})
	managed := managedgateway.Manifest{Name: "noca-owned", Endpoint: "https://127.0.0.1:18080", Ownership: managedgateway.OwnershipOwned, Lifecycle: managedgateway.LifecycleDestroying, DestroyStage: managedgateway.DestroyStageState}
	loadGatewayManifest = func() (managedgateway.Manifest, error) { return managed, nil }
	saveGatewayManifest = func(value managedgateway.Manifest) error { managed = value; return nil }
	service := &fakeManagedGatewayService{observedLifecycle: managedgateway.LifecycleStopped}
	gatewayServiceManager = func() managedGatewayService { return service }
	fake := &fakeGatewayRuntime{results: []openshell.Result{{Stdout: `[]`}}}
	resolveGatewayRuntime = func(io.Writer) (gatewayCommandRunner, error) { return fake, nil }
	wantErr := errors.New("simulated state-directory interruption")
	removeGatewayState = func(string) error { return wantErr }

	if err := runGatewayDestroy(context.Background(), io.Discard); !errors.Is(err, wantErr) {
		t.Fatalf("runGatewayDestroy() error = %v", err)
	}
	if managed.Lifecycle != managedgateway.LifecycleDestroying || managed.DestroyStage != managedgateway.DestroyStageState {
		t.Fatalf("manifest after state removal failure = %+v", managed)
	}
}

func TestGatewayDestroyResumesFinalStateFromOperation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	originalResolve := resolveGatewayRuntime
	originalLoad := loadGatewayManifest
	originalLoadOperation := loadGatewayDestroyOperation
	originalSaveOperation := saveGatewayDestroyOperation
	originalRemoveOperation := removeGatewayDestroyOperation
	originalService := gatewayServiceManager
	originalRemoveState := removeGatewayState
	originalPrompt := promptForConfirmation
	t.Cleanup(func() {
		resolveGatewayRuntime = originalResolve
		loadGatewayManifest = originalLoad
		loadGatewayDestroyOperation = originalLoadOperation
		saveGatewayDestroyOperation = originalSaveOperation
		removeGatewayDestroyOperation = originalRemoveOperation
		gatewayServiceManager = originalService
		removeGatewayState = originalRemoveState
		promptForConfirmation = originalPrompt
	})

	managed := managedgateway.Manifest{Name: "noca-owned", Endpoint: "https://127.0.0.1:18080", Ownership: managedgateway.OwnershipOwned, Lifecycle: managedgateway.LifecycleDestroying, DestroyStage: managedgateway.DestroyStageState}
	loadGatewayManifest = func() (managedgateway.Manifest, error) { return managedgateway.Manifest{}, os.ErrNotExist }
	operationPresent := true
	loadGatewayDestroyOperation = func() (managedgateway.Manifest, error) {
		if !operationPresent {
			return managedgateway.Manifest{}, os.ErrNotExist
		}
		return managed, nil
	}
	saveCalls := 0
	saveGatewayDestroyOperation = func(value managedgateway.Manifest) error {
		saveCalls++
		if value.Name != managed.Name || value.DestroyStage != managedgateway.DestroyStageState {
			t.Fatalf("saved operation = %+v", value)
		}
		return nil
	}
	removeOperationCalls := 0
	removeGatewayDestroyOperation = func() error {
		removeOperationCalls++
		operationPresent = false
		return nil
	}
	removeStateCalls := 0
	removeGatewayState = func(path string) error {
		removeStateCalls++
		if path != config.OpenShellGatewayDir() {
			t.Fatalf("removed path = %q", path)
		}
		return nil
	}
	service := &fakeManagedGatewayService{observedLifecycle: managedgateway.LifecycleStopped}
	gatewayServiceManager = func() managedGatewayService { return service }
	fake := &fakeGatewayRuntime{results: []openshell.Result{{Stdout: `[]`}}}
	resolveGatewayRuntime = func(io.Writer) (gatewayCommandRunner, error) { return fake, nil }
	promptForConfirmation = func(io.Writer, string) (bool, error) {
		t.Fatal("operation recovery must not prompt")
		return false, nil
	}

	var stdout bytes.Buffer
	if err := runGatewayDestroy(context.Background(), &stdout); err != nil {
		t.Fatal(err)
	}
	if saveCalls != 1 || removeStateCalls != 1 || removeOperationCalls != 1 || operationPresent {
		t.Fatalf("recovery calls: save=%d remove-state=%d remove-operation=%d present=%v", saveCalls, removeStateCalls, removeOperationCalls, operationPresent)
	}
	if service.removeCalls != 0 || service.verifyCalls != 1 {
		t.Fatalf("service calls: remove=%d verify=%d", service.removeCalls, service.verifyCalls)
	}
	if !strings.Contains(stdout.String(), "destroyed NOCA gateway noca-owned") {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestGatewayDestroyRetainsOperationUntilStateRemovalSucceeds(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	originalResolve := resolveGatewayRuntime
	originalLoad := loadGatewayManifest
	originalLoadOperation := loadGatewayDestroyOperation
	originalSaveOperation := saveGatewayDestroyOperation
	originalRemoveOperation := removeGatewayDestroyOperation
	originalService := gatewayServiceManager
	originalRemoveState := removeGatewayState
	t.Cleanup(func() {
		resolveGatewayRuntime = originalResolve
		loadGatewayManifest = originalLoad
		loadGatewayDestroyOperation = originalLoadOperation
		saveGatewayDestroyOperation = originalSaveOperation
		removeGatewayDestroyOperation = originalRemoveOperation
		gatewayServiceManager = originalService
		removeGatewayState = originalRemoveState
	})

	managed := managedgateway.Manifest{Name: "noca-owned", Endpoint: "https://127.0.0.1:18080", Ownership: managedgateway.OwnershipOwned, Lifecycle: managedgateway.LifecycleDestroying, DestroyStage: managedgateway.DestroyStageState}
	loadGatewayManifest = func() (managedgateway.Manifest, error) { return managedgateway.Manifest{}, os.ErrNotExist }
	operationPresent := true
	loadGatewayDestroyOperation = func() (managedgateway.Manifest, error) {
		if operationPresent {
			return managed, nil
		}
		return managedgateway.Manifest{}, os.ErrNotExist
	}
	saveGatewayDestroyOperation = func(managedgateway.Manifest) error { return nil }
	removeGatewayDestroyOperation = func() error {
		operationPresent = false
		return nil
	}
	gatewayServiceManager = func() managedGatewayService {
		return &fakeManagedGatewayService{observedLifecycle: managedgateway.LifecycleStopped}
	}
	fake := &fakeGatewayRuntime{result: openshell.Result{Stdout: `[]`}}
	resolveGatewayRuntime = func(io.Writer) (gatewayCommandRunner, error) { return fake, nil }
	wantErr := errors.New("simulated final state interruption")
	failRemoval := true
	removeGatewayState = func(string) error {
		if failRemoval {
			return wantErr
		}
		return nil
	}

	if err := runGatewayDestroy(context.Background(), io.Discard); !errors.Is(err, wantErr) {
		t.Fatalf("first destroy error = %v", err)
	}
	if !operationPresent {
		t.Fatal("state-removal failure cleared the recovery operation")
	}
	failRemoval = false
	if err := runGatewayDestroy(context.Background(), io.Discard); err != nil {
		t.Fatal(err)
	}
	if operationPresent {
		t.Fatal("successful recovery retained the operation")
	}
}

func TestGatewayStatusAndStartRecognizeDestroyOperation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	originalLoad := loadGatewayManifest
	originalLoadOperation := loadGatewayDestroyOperation
	originalResolve := resolveGatewayRuntime
	originalOutput := output
	t.Cleanup(func() {
		loadGatewayManifest = originalLoad
		loadGatewayDestroyOperation = originalLoadOperation
		resolveGatewayRuntime = originalResolve
		output = originalOutput
	})

	managed := managedgateway.Manifest{Name: "noca-owned", Endpoint: "https://127.0.0.1:18080", Ownership: managedgateway.OwnershipOwned, Lifecycle: managedgateway.LifecycleDestroying, DestroyStage: managedgateway.DestroyStageState}
	loadGatewayManifest = func() (managedgateway.Manifest, error) { return managedgateway.Manifest{}, os.ErrNotExist }
	loadGatewayDestroyOperation = func() (managedgateway.Manifest, error) { return managed, nil }
	resolveGatewayRuntime = func(io.Writer) (gatewayCommandRunner, error) {
		t.Fatal("operation status/start must not probe or create a runtime")
		return nil, nil
	}

	output = "json"
	var stdout bytes.Buffer
	if err := runGatewayStatus(context.Background(), &stdout); err != nil {
		t.Fatal(err)
	}
	var view gatewayStatusView
	if err := json.Unmarshal(stdout.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Status != "stopped" || view.Lifecycle != managedgateway.LifecycleDestroying || view.DestroyStage != managedgateway.DestroyStageState || view.ServiceState != managedgateway.LifecycleStopped {
		t.Fatalf("operation status = %+v", view)
	}
	if err := runGatewayStart(context.Background(), io.Discard); err == nil || !strings.Contains(err.Error(), "gateway destroy") {
		t.Fatalf("start error = %v", err)
	}
}

func TestGatewayLifecycleStateValidatesManifestAndOperationTogether(t *testing.T) {
	originalLoad := loadGatewayManifest
	originalLoadOperation := loadGatewayDestroyOperation
	t.Cleanup(func() {
		loadGatewayManifest = originalLoad
		loadGatewayDestroyOperation = originalLoadOperation
	})
	createdAt := time.Now().UTC()
	manifest := managedgateway.Manifest{
		Name:            "noca-owned",
		Endpoint:        "https://127.0.0.1:18080",
		Port:            18080,
		Lifecycle:       managedgateway.LifecycleDestroying,
		DestroyStage:    managedgateway.DestroyStageState,
		GatewayRootHash: strings.Repeat("a", 64),
		ServiceIdentity: "managed-service",
		DatabasePath:    "/managed/database",
		CreatedAt:       createdAt,
	}
	loadGatewayManifest = func() (managedgateway.Manifest, error) { return manifest, nil }
	loadGatewayDestroyOperation = func() (managedgateway.Manifest, error) { return manifest, nil }

	loaded, fromOperation, err := loadGatewayLifecycleState()
	if err != nil {
		t.Fatal(err)
	}
	if !fromOperation || !sameGatewayDestroyResource(loaded, manifest) {
		t.Fatalf("resolved state = %+v, from operation = %v", loaded, fromOperation)
	}

	conflict := manifest
	conflict.Name = "noca-other"
	loadGatewayDestroyOperation = func() (managedgateway.Manifest, error) { return conflict, nil }
	if _, _, err := loadGatewayLifecycleState(); err == nil || !strings.Contains(err.Error(), "manifest identity") {
		t.Fatalf("identity conflict error = %v", err)
	}

	loadGatewayDestroyOperation = func() (managedgateway.Manifest, error) { return manifest, nil }
	manifest.Lifecycle = managedgateway.LifecycleRunning
	manifest.DestroyStage = ""
	if _, _, err := loadGatewayLifecycleState(); err == nil || !strings.Contains(err.Error(), "manifest lifecycle") {
		t.Fatalf("lifecycle conflict error = %v", err)
	}
}

func TestGatewayStatusKeepsLifecycleSeparateFromObservedServiceState(t *testing.T) {
	originalLoad, originalService := loadGatewayManifest, gatewayServiceManager
	t.Cleanup(func() { loadGatewayManifest, gatewayServiceManager = originalLoad, originalService })
	managed := managedgateway.Manifest{Name: "noca-owned", Endpoint: "https://127.0.0.1:18080", Ownership: managedgateway.OwnershipOwned, Lifecycle: managedgateway.LifecycleStarting}
	loadGatewayManifest = func() (managedgateway.Manifest, error) { return managed, nil }
	gatewayServiceManager = func() managedGatewayService {
		return &fakeManagedGatewayService{observedLifecycle: managedgateway.LifecycleRunning, observeDiagnostic: "gateway start is incomplete; managed service is running"}
	}
	view := gatewayStatusView{Status: "connected"}
	enrichGatewayView(context.Background(), &view, gatewayRegistration{Name: managed.Name, Endpoint: managed.Endpoint})
	if view.Lifecycle != managedgateway.LifecycleStarting || view.ServiceState != managedgateway.LifecycleRunning {
		t.Fatalf("status view = %#v", view)
	}
	if !strings.Contains(view.Diagnostic, "start is incomplete") {
		t.Fatalf("diagnostic = %q", view.Diagnostic)
	}
}

func TestGatewayStatusRendersLocalLifecycleWhenRuntimeIsUnavailable(t *testing.T) {
	originalLoad, originalResolve, originalService, originalOutput := loadGatewayManifest, resolveGatewayRuntime, gatewayServiceManager, output
	t.Cleanup(func() {
		loadGatewayManifest, resolveGatewayRuntime, gatewayServiceManager, output = originalLoad, originalResolve, originalService, originalOutput
	})
	managed := managedgateway.Manifest{Name: "noca-owned", Endpoint: "https://127.0.0.1:18080", Ownership: managedgateway.OwnershipOwned, Lifecycle: managedgateway.LifecycleDestroying, DestroyStage: managedgateway.DestroyStageRegistration}
	loadGatewayManifest = func() (managedgateway.Manifest, error) { return managed, nil }
	resolveGatewayRuntime = func(io.Writer) (gatewayCommandRunner, error) { return nil, errors.New("OpenShell probe unavailable") }
	gatewayServiceManager = func() managedGatewayService {
		return &fakeManagedGatewayService{observedLifecycle: managedgateway.LifecycleStopped, observeDiagnostic: "gateway destruction is incomplete at registration stage; managed service is stopped"}
	}

	var textOut bytes.Buffer
	if err := runGatewayStatus(context.Background(), &textOut); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Status: stopped", "Lifecycle: destroying", "Service state: stopped", "OpenShell probe unavailable", "registration stage"} {
		if !strings.Contains(textOut.String(), want) {
			t.Fatalf("status output missing %q:\n%s", want, textOut.String())
		}
	}

	output = "json"
	var jsonOut bytes.Buffer
	if err := runGatewayStatus(context.Background(), &jsonOut); err != nil {
		t.Fatal(err)
	}
	var view gatewayStatusView
	if err := json.Unmarshal(jsonOut.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Lifecycle != managedgateway.LifecycleDestroying || view.ServiceState != managedgateway.LifecycleStopped || view.Status != "stopped" {
		t.Fatalf("JSON status view = %+v", view)
	}
}

func TestDeleteAllLiveSandboxesInventoriesEveryPageBeforeDeleting(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	items := make([]liveSandboxIdentity, 100)
	for i := range items {
		items[i] = liveSandboxIdentity{ID: fmt.Sprintf("obj-%d", i), Name: fmt.Sprintf("sandbox-%d", i), Workspace: "default", Phase: "ready"}
	}
	firstPage, err := json.Marshal(map[string]any{"sandboxes": items, "next_page_token": "opaque-next"})
	if err != nil {
		t.Fatal(err)
	}
	lastPage := `[ {"id":"obj-last","name":"sandbox-last","workspace":"other","phase":"ready"} ]`
	fake := &fakeGatewayRuntime{results: []openshell.Result{{Stdout: string(firstPage)}, {Stdout: lastPage}}, result: openshell.Result{Stdout: `[]`}}
	reg := gatewayRegistration{Name: "noca-owned", Endpoint: "https://127.0.0.1:18080"}
	if err := deleteAllLiveSandboxes(context.Background(), fake, reg); err != nil {
		t.Fatal(err)
	}
	if len(fake.argsHistory) != 104 {
		t.Fatalf("OpenShell calls = %d, want 2 inventory pages plus 101 deletes and a final empty inventory", len(fake.argsHistory))
	}
	if got := strings.Join(fake.argsHistory[0], " "); !strings.Contains(got, "--page-size 100") || strings.Contains(got, "--page-token") {
		t.Fatalf("first page call = %q", got)
	}
	if got := strings.Join(fake.argsHistory[1], " "); !strings.Contains(got, "--page-token opaque-next") {
		t.Fatalf("second page call = %q", got)
	}
	if got := strings.Join(fake.argsHistory[102], " "); !strings.Contains(got, "--workspace other sandbox delete sandbox-last") {
		t.Fatalf("last delete call = %q", got)
	}
	if got := strings.Join(fake.argsHistory[103], " "); !strings.Contains(got, "sandbox list") || (!strings.Contains(got, "--page-size 100") || strings.Contains(got, "--page-token")) {
		t.Fatalf("final reconciliation call = %q", got)
	}
}

func TestDeleteAllLiveSandboxesReconcilesSandboxCreatedAfterInitialInventory(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	store := sandbox.NewStore(config.SandboxesPath())
	if err := store.SaveRegistry([]sandbox.Record{{ID: "initial"}, {ID: "late"}}); err != nil {
		t.Fatal(err)
	}

	listCalls := 0
	var deletes []string
	fake := &fakeGatewayRuntime{runFn: func(args []string) (openshell.Result, error) {
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "sandbox list") {
			listCalls++
			switch listCalls {
			case 1:
				return openshell.Result{Stdout: `[{"id":"obj-initial","name":"initial","workspace":"default","phase":"Ready"}]`}, nil
			case 2:
				// This sandbox appeared after the first inventory snapshot was
				// collected and must be found by the reconciliation pass.
				return openshell.Result{Stdout: `[{"id":"obj-late","name":"late","workspace":"other","phase":"Ready"}]`}, nil
			default:
				return openshell.Result{Stdout: `[]`}, nil
			}
		}
		if strings.Contains(joined, "sandbox delete") {
			deletes = append(deletes, joined)
			return openshell.Result{}, nil
		}
		return openshell.Result{}, fmt.Errorf("unexpected OpenShell call: %s", joined)
	}}
	reg := gatewayRegistration{Name: "noca-owned", Endpoint: "https://127.0.0.1:18080"}
	if err := deleteAllLiveSandboxes(context.Background(), fake, reg); err != nil {
		t.Fatal(err)
	}
	if listCalls != 3 {
		t.Fatalf("inventory calls = %d, want initial, late-sandbox, and final-empty passes", listCalls)
	}
	if len(deletes) != 2 || !strings.Contains(deletes[0], "--workspace default sandbox delete initial") || !strings.Contains(deletes[1], "--workspace other sandbox delete late") {
		t.Fatalf("sandbox deletes = %#v", deletes)
	}
	records, err := store.ListSandboxes()
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 0 {
		t.Fatalf("registry after reconciliation = %#v", records)
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
