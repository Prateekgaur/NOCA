// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"
	"golang.org/x/crypto/ssh"
	"golang.org/x/term"

	"github.com/NVIDIA/NOCA/internal/config"
	"github.com/NVIDIA/NOCA/internal/sandbox"
	"github.com/NVIDIA/NOCA/internal/strutil"
	"github.com/NVIDIA/NOCA/internal/vm"
	"github.com/NVIDIA/NOCA/internal/vmdashboard"
)

var vmCmd = &cobra.Command{
	Use:   "vm",
	Short: "Manage local and BYOVM machines",
}

const (
	defaultServiceReleaseAPIURL = vm.DefaultServiceReleaseAPIURL
	servicePackageS3URIEnv      = "NOCA_SERVICE_PACKAGE_S3_BASE_URI"
	defaultServicePackageS3URI  = ""
	defaultSSHPort              = 22
	loopbackIPv4Address         = "127.0.0.1"
	passwordStdinFlagName       = "password-stdin"
	serviceTagFlagName          = "service-tag"
)

var vmCreateCmd = &cobra.Command{
	Use:   "create",
	Short: "Create and provision a new local Multipass VM",
	RunE: func(cmd *cobra.Command, args []string) error {
		reporter := newVMCreateReporter(cmd)
		record, err := newVMManager().Create(cmd.Context(), vm.CreateOptions{
			NOCAServicesVersion: vmServiceVersionFromFlagOrConfig(cmd),
			Progress:            reporter.Handle,
		})
		if err != nil {
			reporter.Close()
			return err
		}
		reporter.Close()
		record, err = prepareCreatedNoVNC(record)
		if err != nil {
			return err
		}
		if wantJSON() {
			return writeJSON(cmd.OutOrStdout(), newVMActionJSON(record))
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "created vm %s at %s\n", record.DisplayName, record.Address)
		_ = printVMAccessHints(cmd.OutOrStdout(), record)
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Link a sandbox with: noca sandbox link <sandbox-name> %s\n", record.DisplayName)
		return nil
	},
}

var vmAddCmd = &cobra.Command{
	Use:   "add",
	Short: "Register an existing Multipass VM or external machine",
	RunE: func(cmd *cobra.Command, args []string) error {
		opts, fromFlags, err := vmAddOptionsFromFlags(cmd)
		if err != nil {
			return err
		}
		if !fromFlags {
			prompter := newVMPrompter(os.Stdin, cmd.OutOrStdout())
			opts, err = prompter.PromptAdd()
			if err != nil {
				return err
			}
		}
		reporter := newVMAddReporter(cmd)
		opts.NOCAServicesVersion = vmServiceVersionFromFlagOrConfig(cmd)
		opts.Verbose = verbose
		opts.Progress = reporter.Handle
		record, err := newVMManager().Add(cmd.Context(), opts)
		if err != nil {
			reporter.Close()
			return err
		}
		reporter.Close()
		if wantJSON() {
			return writeJSON(cmd.OutOrStdout(), newVMActionJSON(record))
		}
		if err := renderVMAddSummary(cmd.OutOrStdout(), record); err != nil {
			return err
		}
		if err := printVMAccessHints(cmd.OutOrStdout(), record); err != nil {
			return err
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "Link a sandbox with: noca sandbox link <sandbox-name> %s\n", record.DisplayName)
		return err
	},
}

// vmAddOptionsFromFlags reads the non-interactive flag set used by the TUI
// and any scripted caller. It returns (_, false, nil) only when no vm add flags
// are set, in which case the caller falls back to the interactive prompter.
// Field validation mirrors vm.TerminalPrompter.PromptAdd so both paths are
// behaviourally equivalent.
func vmAddOptionsFromFlags(cmd *cobra.Command) (vm.AddOptions, bool, error) {
	if !vmAddFlagChanged(cmd) {
		return vm.AddOptions{}, false, nil
	}
	name := strings.TrimSpace(mustGetString(cmd, "name"))
	kind, err := vmAddKind(cmd)
	if err != nil {
		return vm.AddOptions{}, true, err
	}
	user := strings.TrimSpace(mustGetString(cmd, "user"))
	passwordStdin, _ := cmd.Flags().GetBool(passwordStdinFlagName)
	if err := validateVMAddPasswordFlags(cmd, passwordStdin); err != nil {
		return vm.AddOptions{}, true, err
	}
	missing := missingVMAddFlags(name, user, passwordStdin)
	if len(missing) > 0 {
		return vm.AddOptions{}, true, fmt.Errorf("%s required in non-interactive mode", joinRequiredFlags(missing))
	}
	port, _ := cmd.Flags().GetInt("port")
	if port <= 0 {
		port = defaultSSHPort
	}
	host := strings.TrimSpace(mustGetString(cmd, "host"))
	instance := strings.TrimSpace(mustGetString(cmd, "instance"))
	if err := validateVMAddTarget(kind, host, instance); err != nil {
		return vm.AddOptions{}, true, err
	}
	osName := strings.TrimSpace(mustGetString(cmd, "os"))
	if osName == "" {
		osName = "ubuntu-24.04"
	}
	password, err := readVMAddPasswordStdin(cmd)
	if err != nil {
		return vm.AddOptions{}, true, err
	}
	return vm.AddOptions{
		Kind:         kind,
		DisplayName:  name,
		Address:      host,
		Port:         port,
		Username:     user,
		Password:     password,
		OS:           osName,
		InstanceName: instance,
	}, true, nil
}

func vmAddKind(cmd *cobra.Command) (vm.Kind, error) {
	raw := strings.ToLower(strings.TrimSpace(mustGetString(cmd, "kind")))
	if raw == "" {
		raw = string(vm.KindBYOVM)
	}
	kind := vm.Kind(raw)
	if kind != vm.KindBYOVM && kind != vm.KindMultipass {
		return kind, fmt.Errorf("invalid --kind %q (want byovm|multipass)", raw)
	}
	return kind, nil
}

func validateVMAddPasswordFlags(cmd *cobra.Command, passwordStdin bool) error {
	passwordFlag := cmd.Flags().Lookup("password")
	passwordFlagSet := passwordFlag != nil && passwordFlag.Changed
	if passwordFlagSet && passwordStdin {
		return fmt.Errorf("use either --password or --password-stdin, not both")
	}
	if passwordFlagSet {
		return fmt.Errorf("--password is deprecated; use --password-stdin")
	}
	return nil
}

func missingVMAddFlags(name, user string, passwordStdin bool) []string {
	var missing []string
	if name == "" {
		missing = append(missing, "--name")
	}
	if user == "" {
		missing = append(missing, "--user")
	}
	if !passwordStdin {
		missing = append(missing, "--password-stdin")
	}
	return missing
}

func validateVMAddTarget(kind vm.Kind, host, instance string) error {
	if kind == vm.KindBYOVM && host == "" {
		return fmt.Errorf("--host is required when --kind=byovm")
	}
	if kind == vm.KindMultipass && instance == "" {
		return fmt.Errorf("--instance is required when --kind=multipass")
	}
	return nil
}

func vmAddFlagChanged(cmd *cobra.Command) bool {
	for _, name := range []string{"kind", "name", "user", "password", passwordStdinFlagName, "port", "os", "host", "instance"} {
		flag := cmd.Flags().Lookup(name)
		if flag != nil && flag.Changed {
			return true
		}
	}
	return false
}

func joinRequiredFlags(flags []string) string {
	switch len(flags) {
	case 0:
		return ""
	case 1:
		return flags[0] + " is"
	case 2:
		return flags[0] + " and " + flags[1] + " are"
	default:
		return strings.Join(flags[:len(flags)-1], ", ") + ", and " + flags[len(flags)-1] + " are"
	}
}

func readVMAddPasswordStdin(cmd *cobra.Command) (string, error) {
	data, err := io.ReadAll(cmd.InOrStdin())
	if err != nil {
		return "", fmt.Errorf("read password from stdin: %w", err)
	}
	password := trimPasswordStdinLineEnding(string(data))
	if password == "" {
		return "", errors.New("password stdin is empty")
	}
	return password, nil
}

func trimPasswordStdinLineEnding(password string) string {
	if strings.HasSuffix(password, "\n") {
		return strings.TrimSuffix(strings.TrimSuffix(password, "\n"), "\r")
	}
	return password
}

func renderVMAddSummary(out io.Writer, record vm.Record) error {
	if _, err := fmt.Fprintln(out, "VM registered successfully"); err != nil {
		return err
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(tw, "NAME\tHOST\tPLATFORM\tSERVICES_VERSION\tSTATUS"); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
		record.DisplayName,
		valueOrDash(record.Address),
		valueOrDash(strutil.FirstNonEmpty(record.ServicePlatform, record.OS)),
		valueOrDash(record.NOCAServicesVersion),
		valueOrDash(string(record.Status)),
	); err != nil {
		return err
	}
	return tw.Flush()
}

func valueOrDash(value string) string {
	if strings.TrimSpace(value) == "" {
		return "-"
	}
	return value
}

var vmListCmd = &cobra.Command{
	Use:   "list",
	Short: "List registered VMs",
	RunE: func(cmd *cobra.Command, args []string) error {
		records, err := newVMManager().List(cmd.Context())
		if err != nil {
			return err
		}
		sandboxRecords, err := newSandboxStore().ListSandboxes()
		if err != nil {
			return err
		}
		linkedSandboxByVM := sandbox.BuildVMLinkIndex(sandboxRecords)
		if wantJSON() {
			return writeJSON(cmd.OutOrStdout(), newVMListJSON(records, linkedSandboxByVM))
		}
		return renderVMList(cmd.OutOrStdout(), records, linkedSandboxByVM)
	},
}

var vmTestCmd = &cobra.Command{
	Use:   "test <name>",
	Short: "Validate SSH connectivity, or service health for a local target",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		record, err := newVMStore().Get(args[0])
		if err != nil {
			return err
		}
		if record.Kind == vm.KindLocal {
			ctx, stop := vmServiceContext(cmd)
			defer stop()
			status, err := newVMManager().ServicesStatus(ctx, args[0])
			if err == nil && status.State != vm.ServiceStateRunning {
				err = fmt.Errorf("VM %q service health check failed: state is %s", args[0], status.State)
				status.Error = err.Error()
			}
			return renderVMServicesResult(cmd.OutOrStdout(), status, err)
		}
		port := record.Port
		if port <= 0 {
			port = defaultSSHPort
		}
		validator := vm.SSHValidator{Timeout: 30 * time.Second}
		if details, _ := cmd.Flags().GetBool("ssh-details"); details {
			return runVMTestWithSSHDetails(cmd, record, port, validator)
		}
		err = validator.Validate(cmd.Context(), record.Address, port, record.Username, record.Password)
		if wantJSON() {
			return writeJSON(cmd.OutOrStdout(), newVMTestJSON(err))
		}
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "VM %s is reachable at %s\n", record.DisplayName, record.Address)
		return err
	},
}

var vmRemoveCmd = &cobra.Command{
	Use:   "remove <name>",
	Short: "Remove a VM from the local registry",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		record, err := newVMStore().Get(args[0])
		if err != nil {
			return err
		}
		if err := newVMManager().Remove(cmd.Context(), args[0]); err != nil {
			return err
		}
		if err := stopTunnel(vmTunnelID(record)); err != nil {
			return err
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "Removed VM %s at %s\n", record.DisplayName, record.Address)
		return err
	},
}

var vmDestroyCmd = &cobra.Command{
	Use:   "destroy <name>",
	Short: "Delete a Multipass VM and remove it from the registry",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		record, err := newVMStore().Get(args[0])
		if err != nil {
			return err
		}
		if err := newVMManager().Destroy(cmd.Context(), args[0]); err != nil {
			return err
		}
		if err := stopTunnel(vmTunnelID(record)); err != nil {
			return err
		}
		if wantJSON() {
			record.Status = vm.StatusStopped
			return writeJSON(cmd.OutOrStdout(), newVMActionJSON(record))
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "Destroyed VM %s at %s\n", record.DisplayName, record.Address)
		return err
	},
}

var vmDashboardCmd = &cobra.Command{
	Use:   "dashboard",
	Short: "Start a local web dashboard for registered VM desktops",
	RunE: func(cmd *cobra.Command, args []string) error {
		server := newVMDashboardServer()
		url, err := server.Start(cmd.Context())
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintln(cmd.OutOrStdout(), url); err != nil {
			return errors.Join(err, server.Close())
		}
		return server.Wait()
	},
}

var vmCredentialsCmd = &cobra.Command{
	Use:   "credentials <name>",
	Short: "Print stored VM connection credentials",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		record, err := newVMStore().Get(args[0])
		if err != nil {
			return err
		}
		return renderVMCredentials(cmd.OutOrStdout(), record)
	},
}

var vmTunnelCmd = &cobra.Command{
	Use:   "tunnel <name>",
	Short: "Forward a VM noVNC desktop to localhost",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		localHost, _ := cmd.Flags().GetString("local-host")
		localPort, _ := cmd.Flags().GetInt("local-port")
		remotePort, _ := cmd.Flags().GetInt("remote-port")
		record, err := newVMStore().Get(args[0])
		if err != nil {
			return err
		}
		return runNoVNCTunnel(cmd.Context(), noVNCTunnelOptions{
			Record:     record,
			LocalHost:  localHost,
			LocalPort:  localPort,
			RemotePort: remotePort,
		})
	},
}

type vmManager interface {
	Create(context.Context, vm.CreateOptions) (vm.Record, error)
	Add(context.Context, vm.AddOptions) (vm.Record, error)
	List(context.Context) ([]vm.Record, error)
	ServicesStatus(context.Context, string) (vm.ServiceLifecycleStatus, error)
	ServicesStart(context.Context, string) (vm.ServiceLifecycleStatus, error)
	ServicesStop(context.Context, string) (vm.ServiceLifecycleStatus, error)
	ServicesRestart(context.Context, string) (vm.ServiceLifecycleStatus, error)
	Remove(context.Context, string) error
	Destroy(context.Context, string) error
}

type vmPrompter interface {
	PromptAdd() (vm.AddOptions, error)
}

type vmDashboardServer interface {
	Start(context.Context) (string, error)
	Wait() error
	Close() error
}

var newVMManager = func() vmManager {
	manager := vm.NewManager(
		vm.NewStore(config.VMsPath()),
		vm.NewMultipassClient(),
		vm.SSHValidator{Timeout: 10 * time.Second},
	)
	manager.PlatformDetector = vm.SSHPlatformDetector{}
	manager.ServicePackages = vm.ServicePackageManager{
		CacheDir:      config.ServicePackagesCacheDir(),
		Version:       strings.TrimSpace(viper.GetString("noca_services_version")),
		AWS:           awsEnvironmentEnabled(),
		S3BaseURI:     servicePackageS3BaseURI(),
		ReleaseAPIURL: configString("service_release_api_url", defaultServiceReleaseAPIURL),
		HTTPClient:    &http.Client{Timeout: vm.ServicePackageHTTPTimeout},
	}
	serviceInstaller := vm.NewRemoteServiceInstaller()
	manager.ServiceInstaller = serviceInstaller
	manager.ServiceStatusChecker = serviceInstaller
	manager.ServiceController = serviceInstaller
	manager.SandboxLinkStore = sandboxLinkStoreAdapter{store: sandbox.NewStore(config.SandboxesPath())}
	manager.UnlinkSandbox = func(ctx context.Context, sandboxID string) error {
		linker := buildSandboxLinker(manager.Store)
		_, err := unlinkSandboxWithGatewayLock(ctx, linker, sandboxID)
		return err
	}
	return manager
}

func configString(key, fallback string) string {
	if value := strings.TrimSpace(viper.GetString(key)); value != "" {
		return value
	}
	return fallback
}

func servicePackageS3BaseURI() string {
	if value := strings.TrimSpace(os.Getenv(servicePackageS3URIEnv)); value != "" {
		return value
	}
	return configString("service_package_s3_base_uri", defaultServicePackageS3URI)
}

func vmServiceVersionFromFlagOrConfig(cmd *cobra.Command) string {
	if value := normalizeServiceTag(mustGetString(cmd, serviceTagFlagName)); value != "" {
		return value
	}
	return strings.TrimSpace(viper.GetString("noca_services_version"))
}

func normalizeServiceTag(tag string) string {
	tag = strings.TrimSpace(tag)
	if len(tag) > 0 && (tag[0] == 'v' || tag[0] == 'V') {
		return strings.TrimSpace(tag[1:])
	}
	return tag
}

var newSandboxStore = func() *sandbox.Store {
	return sandbox.NewStore(config.SandboxesPath())
}

var newVMStore = func() *vm.Store {
	return vm.NewStore(config.VMsPath())
}

var prepareCreatedNoVNC = prepareCreatedMultipassNoVNC

type supervisedTunnel struct {
	cmd  *exec.Cmd
	done chan error
}

var (
	tunnelProcsMu sync.Mutex
	tunnelProcs   = map[string]*supervisedTunnel{}
)

type sandboxLinkStoreAdapter struct {
	store *sandbox.Store
}

func (a sandboxLinkStoreAdapter) LoadSandboxLinks() ([]vm.SandboxLinkRecord, error) {
	records, err := a.store.ListSandboxes()
	if err != nil {
		return nil, err
	}
	links := make([]vm.SandboxLinkRecord, 0, len(records))
	for _, record := range records {
		links = append(links, vm.SandboxLinkRecord{
			ID:           record.ID,
			LinkedVM:     record.LinkedVM,
			LinkedVMHost: record.LinkedVMHost,
		})
	}
	return links, nil
}

var newVMPrompter = func(in io.Reader, out io.Writer) vmPrompter {
	return vm.TerminalPrompter{
		In:         in,
		Out:        out,
		IsTerminal: func() bool { return term.IsTerminal(int(os.Stdin.Fd())) },
		ReadPassword: func() ([]byte, error) {
			return term.ReadPassword(int(os.Stdin.Fd()))
		},
	}
}

var newVMDashboardServer = func() vmDashboardServer {
	return &cobraVMDashboardServer{
		server: vmdashboard.New(vm.NewStore(config.VMsPath()), nil),
	}
}

type cobraVMDashboardServer struct {
	server *vmdashboard.Server
	done   <-chan struct{}
	cancel context.CancelFunc
}

func (s *cobraVMDashboardServer) Start(ctx context.Context) (string, error) {
	signalCtx, cancel := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	s.done = signalCtx.Done()
	s.cancel = cancel
	if err := s.server.Start(""); err != nil {
		s.cancel()
		s.cancel = nil
		s.done = nil
		return "", err
	}
	return s.server.URL(), nil
}

func (s *cobraVMDashboardServer) Wait() error {
	if s.done == nil {
		return nil
	}
	<-s.done
	if s.cancel != nil {
		s.cancel()
	}
	return s.server.Close()
}

func (s *cobraVMDashboardServer) Close() error {
	if s.cancel != nil {
		s.cancel()
	}
	return s.server.Close()
}

func renderVMList(out io.Writer, records []vm.Record, linkedSandboxByVM map[string]string) error {
	if len(records) == 0 {
		_, err := fmt.Fprintln(out, "no registered vms")
		return err
	}

	groups := map[vm.Kind][]vm.Record{}
	for _, record := range records {
		groups[record.Kind] = append(groups[record.Kind], record)
	}

	order := []vm.Kind{vm.KindMultipass, vm.KindBYOVM, vm.KindLocal}
	for _, kind := range order {
		group := groups[kind]
		if len(group) == 0 {
			continue
		}
		if err := renderVMGroup(out, kind, group, linkedSandboxByVM); err != nil {
			return err
		}
	}
	return nil
}

func renderVMGroup(out io.Writer, kind vm.Kind, records []vm.Record, linkedSandboxByVM map[string]string) error {
	title := "BYOVM"
	if kind == vm.KindMultipass {
		title = "Multipass"
	}
	if kind == vm.KindLocal {
		title = "Local"
	}
	if _, err := fmt.Fprintln(out, title); err != nil {
		return err
	}
	sort.Slice(records, func(i, j int) bool { return records[i].DisplayName < records[j].DisplayName })
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(tw, "NAME\tHOST\tUSER\tSTATUS\tLINKED_SANDBOX\tSERVICES_VERSION"); err != nil {
		return err
	}
	for _, record := range records {
		if _, err := fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", record.DisplayName, record.Address, record.Username, record.Status, linkedSandboxByVM[record.ID], valueOrDash(record.NOCAServicesVersion)); err != nil {
			return err
		}
	}
	return tw.Flush()
}

func printVMAccessHints(out io.Writer, record vm.Record) error {
	if tunnel := noVNCTunnelCommand(record); tunnel != "" {
		if _, err := fmt.Fprintf(out, "Desktop tunnel: %s\n", tunnel); err != nil {
			return err
		}
	}
	if url := noVNCWebURL(record); url != "" {
		if _, err := fmt.Fprintf(out, "View desktop: %s\n", url); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(out, "View credentials with: noca vm credentials %s\n", record.DisplayName)
	return err
}

func renderVMCredentials(out io.Writer, record vm.Record) error {
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	lines := [][2]string{
		{"NAME", record.DisplayName},
		{"KIND", string(record.Kind)},
		{"SSH", sshEndpoint(record)},
		{"SSH_PASSWORD", record.Password},
		{"SERVICE_AUTH_TOKEN", record.ServiceAuthToken},
		{"VNC", vncEndpoint(record)},
		{"VNC_PASSWORD", record.DesktopPassword},
		{"NOVNC", noVNCWebURL(record)},
		{"NOVNC_TUNNEL", noVNCTunnelCommand(record)},
	}
	for _, line := range lines {
		if _, err := fmt.Fprintf(tw, "%s\t%s\n", line[0], valueOrDash(line[1])); err != nil {
			return err
		}
	}
	return tw.Flush()
}

func sshEndpoint(record vm.Record) string {
	if record.Username == "" || record.Address == "" || record.Port <= 0 {
		return ""
	}
	return fmt.Sprintf("%s@%s:%d", record.Username, record.Address, record.Port)
}

func vncEndpoint(record vm.Record) string {
	if record.DesktopHost == "" || record.DesktopPort <= 0 {
		return ""
	}
	return fmt.Sprintf("%s:%d", record.DesktopHost, record.DesktopPort)
}

func noVNCTunnelCommand(record vm.Record) string {
	if record.Kind != vm.KindMultipass || record.Username == "" || record.Address == "" {
		return ""
	}
	id := record.ID
	if id == "" {
		id = record.DisplayName
	}
	if id == "" {
		return ""
	}
	return fmt.Sprintf("noca vm tunnel %s --local-port %d", id, noVNCLocalPort(record))
}

func noVNCWebURL(record vm.Record) string {
	if record.Kind != vm.KindMultipass {
		return record.DesktopWebURL
	}
	port := noVNCLocalPort(record)
	if port <= 0 {
		return record.DesktopWebURL
	}
	return noVNCWebURLForLocalPort(port)
}

func noVNCLocalPort(record vm.Record) int {
	if record.DesktopWebURL != "" {
		if port := localPortFromWebURL(record.DesktopWebURL); port > 0 {
			return port
		}
	}
	id := record.ID
	if id == "" {
		id = record.DisplayName
	}
	if id == "" {
		return 0
	}
	return vm.MultipassNoVNCLocalPort(id)
}

func noVNCWebURLForLocalPort(port int) string {
	return fmt.Sprintf("http://127.0.0.1:%d/vnc.html?autoconnect=true&resize=scale", port)
}

func localPortFromWebURL(raw string) int {
	host := strings.TrimSpace(raw)
	if strings.HasPrefix(host, "http://") || strings.HasPrefix(host, "https://") {
		parsed, err := url.Parse(host)
		if err != nil {
			return 0
		}
		host = parsed.Host
	}
	hostname, portText, err := net.SplitHostPort(host)
	if err != nil || hostname != loopbackIPv4Address {
		return 0
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return 0
	}
	return port
}

func prepareCreatedMultipassNoVNC(record vm.Record) (vm.Record, error) {
	if record.Kind != vm.KindMultipass {
		return record, nil
	}
	port, err := freeLocalTCPPort()
	if err != nil {
		return record, err
	}
	if err := startDetachedNoVNCTunnel(record, port); err != nil {
		return record, err
	}
	record.DesktopWebURL = noVNCWebURLForLocalPort(port)
	if err := newVMStore().Upsert(record); err != nil {
		_ = stopTunnel(vmTunnelID(record))
		return record, err
	}
	return record, nil
}

func freeLocalTCPPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("find free noVNC local port: %w", err)
	}
	defer func() {
		_ = ln.Close()
	}()
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		return 0, fmt.Errorf("find free noVNC local port: unexpected listener address %s", ln.Addr())
	}
	return addr.Port, nil
}

func startDetachedNoVNCTunnel(record vm.Record, localPort int) error {
	id := vmTunnelID(record)
	if id == "" {
		return fmt.Errorf("start noVNC tunnel: vm id is required")
	}
	if err := stopTunnel(id); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve tunnel helper executable: %w", err)
	}
	args := []string{}
	if cfgFile != "" {
		args = append(args, "--config", cfgFile)
	}
	args = append(args, "vm", "tunnel", id, "--local-port", strconv.Itoa(localPort))
	helper := exec.Command(exe, args...)
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("open null device for noVNC tunnel: %w", err)
	}
	helper.Stdin = null
	helper.Stdout = null
	helper.Stderr = null
	if err := helper.Start(); err != nil {
		_ = null.Close()
		return fmt.Errorf("start noVNC tunnel: %w", err)
	}
	superviseTunnel(id, helper, null)
	if err := waitForLocalTCPPort(loopbackIPv4Address, localPort, 10*time.Second); err != nil {
		_ = stopTunnel(id)
		return err
	}
	return nil
}

func vmTunnelID(record vm.Record) string {
	if record.ID != "" {
		return record.ID
	}
	return record.DisplayName
}

func superviseTunnel(id string, cmd *exec.Cmd, null *os.File) {
	tunnel := &supervisedTunnel{cmd: cmd, done: make(chan error, 1)}
	tunnelProcsMu.Lock()
	tunnelProcs[id] = tunnel
	tunnelProcsMu.Unlock()

	go func() {
		err := cmd.Wait()
		_ = null.Close()
		tunnelProcsMu.Lock()
		if tunnelProcs[id] == tunnel {
			delete(tunnelProcs, id)
		}
		tunnelProcsMu.Unlock()
		tunnel.done <- err
		close(tunnel.done)
	}()
}

func stopTunnel(id string) error {
	if id == "" {
		return nil
	}
	tunnelProcsMu.Lock()
	tunnel, ok := tunnelProcs[id]
	if ok {
		delete(tunnelProcs, id)
	}
	tunnelProcsMu.Unlock()
	if !ok {
		return nil
	}
	var killErr error
	if tunnel.cmd.Process != nil {
		if err := tunnel.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			killErr = err
		}
	}
	<-tunnel.done
	if killErr != nil {
		return fmt.Errorf("stop noVNC tunnel %s: %w", id, killErr)
	}
	return nil
}

func waitForLocalTCPPort(host string, port int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	for {
		conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("noVNC tunnel did not become ready on %s within %s", addr, timeout)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

type noVNCTunnelOptions struct {
	Record     vm.Record
	LocalHost  string
	LocalPort  int
	RemotePort int
}

func runNoVNCTunnel(ctx context.Context, opts noVNCTunnelOptions) error {
	if opts.LocalHost == "" {
		opts.LocalHost = loopbackIPv4Address
	}
	if opts.LocalPort <= 0 {
		return fmt.Errorf("local port is required")
	}
	if opts.RemotePort <= 0 {
		opts.RemotePort = 6080
	}
	record := opts.Record
	if record.Address == "" || record.Port <= 0 || record.Username == "" || record.Password == "" {
		return fmt.Errorf("vm SSH credentials are incomplete")
	}
	config := &ssh.ClientConfig{
		User:              record.Username,
		Auth:              []ssh.AuthMethod{ssh.Password(record.Password), ssh.KeyboardInteractive(passwordKeyboardInteractive(record.Password))},
		HostKeyCallback:   vm.ManagedHostKeyCallback(),
		HostKeyAlgorithms: vm.ManagedHostKeyAlgorithms(record.Address, record.Port),
		Timeout:           15 * time.Second,
	}
	client, err := ssh.Dial("tcp", net.JoinHostPort(record.Address, strconv.Itoa(record.Port)), config)
	if err != nil {
		return fmt.Errorf("connect SSH tunnel to %s: %w", sshEndpoint(record), err)
	}
	defer func() {
		_ = client.Close()
	}()
	ln, err := net.Listen("tcp", net.JoinHostPort(opts.LocalHost, strconv.Itoa(opts.LocalPort)))
	if err != nil {
		return fmt.Errorf("listen noVNC tunnel on %s:%d: %w", opts.LocalHost, opts.LocalPort, err)
	}
	defer func() {
		_ = ln.Close()
	}()
	if err := serveNoVNCTunnel(ctx, client, ln, opts.RemotePort); err != nil {
		return fmt.Errorf("noVNC SSH tunnel to %s: %w", sshEndpoint(record), err)
	}
	return nil
}

func serveNoVNCTunnel(ctx context.Context, client *ssh.Client, ln net.Listener, remotePort int) error {
	stopCancel := context.AfterFunc(ctx, func() {
		_ = ln.Close()
		_ = client.Close()
	})
	defer stopCancel()
	sshDone := make(chan error, 1)
	go func() {
		err := client.Wait()
		if err == nil {
			err = errors.New("SSH connection closed")
		}
		// Publish the SSH error before waking Accept by closing the listener.
		sshDone <- err
		_ = ln.Close()
	}()
	for {
		localConn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			select {
			case sshErr := <-sshDone:
				return fmt.Errorf("SSH connection closed: %w", sshErr)
			default:
			}
			return fmt.Errorf("accept noVNC tunnel connection: %w", err)
		}
		go handleNoVNCTunnelConnection(client, localConn, remotePort)
	}
}

func handleNoVNCTunnelConnection(client *ssh.Client, localConn net.Conn, remotePort int) {
	defer func() {
		_ = localConn.Close()
	}()
	remoteConn, err := client.Dial("tcp", net.JoinHostPort("localhost", strconv.Itoa(remotePort)))
	if err != nil {
		return
	}
	defer func() {
		_ = remoteConn.Close()
	}()
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(remoteConn, localConn)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(localConn, remoteConn)
		done <- struct{}{}
	}()
	<-done
}

func passwordKeyboardInteractive(password string) ssh.KeyboardInteractiveChallenge {
	return func(_ string, _ string, prompts []string, _ []bool) ([]string, error) {
		answers := make([]string, len(prompts))
		for i := range answers {
			answers[i] = password
		}
		return answers, nil
	}
}

func init() {
	vmTestCmd.Flags().Bool("ssh-details", false, "Report negotiated SSH algorithms and the verified host-key fingerprint")
	vmCreateCmd.Flags().String(serviceTagFlagName, "", "Controller package tag (v0.0.6 from Releases or controllers-dev-1.2.3 from Actions); overrides configured version")

	vmAddCmd.Flags().String("kind", "", "VM kind (byovm|multipass); defaults to byovm in non-interactive mode. Multipass add only provisions desktop access; use byovm to deploy NOCA services")
	vmAddCmd.Flags().String("name", "", "Display name for the VM (required in non-interactive mode)")
	vmAddCmd.Flags().String("user", "", "SSH username (required in non-interactive mode)")
	vmAddCmd.Flags().String("password", "", "SSH password (deprecated; prefer --password-stdin)")
	vmAddCmd.Flags().Bool(passwordStdinFlagName, false, "Read SSH password from stdin (required in non-interactive mode)")
	vmAddCmd.Flags().Int("port", defaultSSHPort, "SSH port")
	vmAddCmd.Flags().String("os", "", "Target OS (e.g. ubuntu-24.04, windows); default ubuntu-24.04")
	vmAddCmd.Flags().String("host", "", "Host or IP address (required for --kind=byovm)")
	vmAddCmd.Flags().String("instance", "", "Multipass instance name (required for --kind=multipass)")
	vmAddCmd.Flags().String(serviceTagFlagName, "", "Controller package tag (v0.0.6 from Releases or controllers-dev-1.2.3 from Actions); overrides configured version")
	_ = vmAddCmd.Flags().MarkDeprecated("password", "use --password-stdin instead")
	_ = vmAddCmd.Flags().MarkHidden("password")

	vmTunnelCmd.Flags().String("local-host", loopbackIPv4Address, "local tunnel bind host")
	vmTunnelCmd.Flags().Int("local-port", 0, "local tunnel bind port")
	vmTunnelCmd.Flags().Int("remote-port", 6080, "remote noVNC port")
	vmCmd.AddCommand(vmCreateCmd, vmAddCmd, vmListCmd, vmTestCmd, vmRemoveCmd, vmDestroyCmd, vmDashboardCmd, vmCredentialsCmd, vmTunnelCmd, newVMTrustCommand())
	rootCmd.AddCommand(vmCmd)
}

// ─── JSON output (consumed by the TUI runtime) ──────────────────────────────
//
// Field names intentionally mirror cliVMRecord / operationVMActionResponse /
// operationVMTestResponse in internal/tui/state. Keep in sync.

type vmRecordJSON struct {
	ID            string    `json:"id"`
	Kind          string    `json:"kind"`
	DisplayName   string    `json:"display_name"`
	Address       string    `json:"address"`
	Port          int       `json:"port"`
	Username      string    `json:"username"`
	OS            string    `json:"os"`
	Status        string    `json:"status"`
	LinkedSandbox string    `json:"linked_sandbox"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type vmListJSON struct {
	VMs []vmRecordJSON `json:"vms"`
}

type vmActionJSON struct {
	VM vmRecordJSON `json:"vm"`
}

type vmTestJSON struct {
	OK    bool                    `json:"ok"`
	Error string                  `json:"error,omitempty"`
	SSH   *vm.SSHTransportDetails `json:"ssh,omitempty"`
}

func newVMListJSON(records []vm.Record, linkedSandboxByVM map[string]string) vmListJSON {
	out := vmListJSON{VMs: make([]vmRecordJSON, 0, len(records))}
	for _, r := range records {
		j := vmRecordToJSON(r)
		j.LinkedSandbox = linkedSandboxByVM[j.ID]
		out.VMs = append(out.VMs, j)
	}
	sort.SliceStable(out.VMs, func(i, j int) bool { return out.VMs[i].ID < out.VMs[j].ID })
	return out
}

func newVMActionJSON(r vm.Record) vmActionJSON {
	return vmActionJSON{VM: vmRecordToJSON(r)}
}

func newVMTestJSON(err error) vmTestJSON {
	if err == nil {
		return vmTestJSON{OK: true}
	}
	return vmTestJSON{OK: false, Error: err.Error()}
}

func vmRecordToJSON(r vm.Record) vmRecordJSON {
	id := strings.TrimSpace(r.ID)
	if id == "" {
		id = r.DisplayName
	}
	return vmRecordJSON{
		ID:          id,
		Kind:        string(r.Kind),
		DisplayName: r.DisplayName,
		Address:     r.Address,
		Port:        r.Port,
		Username:    r.Username,
		OS:          r.OS,
		Status:      string(r.Status),
		CreatedAt:   r.CreatedAt,
		UpdatedAt:   r.UpdatedAt,
	}
}
