# NVIDIA-Labs Open Computer Agent (NOCA) CLI

The command-line interface for NOCA, a computer-use agent that runs in NVIDIA OpenShell sandboxes.

NOCA CLI manages the full lifecycle of NOCA Agent sandboxes, pairs them with target environments, and provides a streamlined interface for task execution and monitoring.

## Operator handbook

Start with the [CLI guide](../../hosted_docs/docs/docs/index.mdx), [product overview](../../hosted_docs/docs/overview.mdx), [platform requirements](../../hosted_docs/docs/quickstart/requirements.mdx), and [installation](../../hosted_docs/docs/quickstart/installation.mdx). Then follow the [first autonomous task](../../hosted_docs/docs/quickstart/index.mdx) or [first Lite session](../../hosted_docs/docs/docs/managed.mdx#lite).

The operator handbook uses Fern. From `hosted_docs`, run `npm ci` and `npm start`, then open `http://localhost:3000/noca`.

The handbook includes a [generated CLI reference](../../hosted_docs/docs/docs/cli-reference.mdx), [lifecycle and cleanup guide](../../hosted_docs/docs/docs/lifecycles.mdx), and [diagnostics](../../hosted_docs/docs/docs/diagnostics.mdx). See the [hosted documentation README](../../hosted_docs/README.md) for preview, validation, and publishing instructions.

## GitHub migration status

The GitHub destination is [NVIDIA/NOCA](https://github.com/NVIDIA/NOCA). The source, CLI releases, service releases, and agent images have separate delivery paths:

| Component | Distribution | Current status |
| --- | --- | --- |
| CLI source and issues | NVIDIA/NOCA | GitHub destination; public-release approval is still required |
| Agent source | [`agent/`](../../agent/) | Python package, tests, container build, and GitHub CI; see the [agent README](../../agent/README.md) and [agent docs](../../agent/docs/README.md) |
| Controllers source | [`controllers/`](../../controllers/) | Browser, Computer Interaction, and terminal APIs; see the [migration record](../../controllers/docs/repository-migration.md) |
| CLI binaries | GitHub Releases, `vX.Y.Z` or `vX.Y.Z-dev-vN` | GitHub Actions builds four platform archives and checksums |
| VM controller packages | GitHub Releases, `v<version>` or `services-v<version>` | Signed archive/manifest pairs; private releases need GitHub credentials |
| Native and Lite agent image | `ghcr.io/nvidia/noca` | Signature verification is required; private packages need GHCR access |
| Optional Codex image | `noca-codex:local` | Build locally before sandbox creation; no registry publication |
| Installer scripts and standalone skill | GitHub CLI release assets | Published with checksums by the release workflow |
| Hosted docs | Fern | Validation, PR preview, staging, and tag-based publication workflows; see [hosting setup](../../hosted_docs/README.md#fern-automation) |

Repository visibility does not change package visibility or grant model-provider access. GitHub API tokens, GHCR Docker credentials, and model API keys are separate. Do not put secret values in command arguments. See [OPEN_SOURCE_CHECKLIST.md](../../OPEN_SOURCE_CHECKLIST.md) for the remaining publication steps.

## Quick Start

### Install

Use the CLI archives from [NVIDIA/NOCA Releases](https://github.com/NVIDIA/NOCA/releases), or [build from source](#build-from-source). CLI archives are named `noca_<version>_<os>_<arch>.tar.gz`, where `os` is `linux` or `darwin` and `arch` is `amd64` or `arm64`. Check the selected archive against the release's `checksums.txt` before extracting it. Keep the included legal notices and third-party licenses.

Choose a release containing NOCA archives. In Bash, enter its full tag, including the leading `v`. Keep the same shell open for the following steps.

```bash
read -r -p 'NOCA release tag: ' NOCA_TAG
```

**Public release.** The installer checks the archive against the checksums for the selected tag.

```bash
curl -fsSL "https://github.com/NVIDIA/NOCA/releases/download/$NOCA_TAG/install.sh" | NOCA_INSTALL_VERSION="$NOCA_TAG" sh
export PATH="$HOME/.local/bin:$PATH"
noca version
```

**Private release.** Download the archive and `checksums.txt` with an authenticated GitHub CLI. For example, on Apple silicon, run this in an empty directory after setting `NOCA_TAG`:

```bash
archive="noca_${NOCA_TAG#v}_darwin_arm64.tar.gz"
gh release download "$NOCA_TAG" --repo NVIDIA/NOCA --pattern "$archive" --pattern checksums.txt &&
  awk -v name="$archive" '$2 == name {print}' checksums.txt | shasum -a 256 -c - &&
  tar -xzf "$archive" &&
  ./noca version
```

Use `./noca` for that download or add the extracted directory to your PATH. If no release has the NOCA archives yet, [build from source](#build-from-source). Full sandbox testing also needs matching signed controllers and an agent image.

### Install Agent Skill

Install the editable `noca-cli` skill for local Codex, Claude, and generic agents:

```bash
noca agent-skill install
```

To install the skill without the CLI, use the same public release tag as above:

```bash
curl -fsSL "https://github.com/NVIDIA/NOCA/releases/download/$NOCA_TAG/install-agent-skill.sh" | NOCA_AGENT_SKILL_VERSION="$NOCA_TAG" sh
```

The packaged skill source lives in `agent_skills/noca-cli/`. Use `noca agent-skill install` from the installed CLI. The release workflow also publishes a checksummed `noca-cli.tar.gz` skill archive and `install-agent-skill.sh`.

### Usage

After [starting the gateway](#openshell-gateway-lifecycle), use the same development release tag for the CLI, controllers and agent. Start with a fresh Multipass base. A previously provisioned `noca-vm-base` can reuse its installed controllers even with an explicit tag.

```bash
noca vm create --service-tag "$NOCA_TAG"
noca sandbox create --name smoke-main --base-tag "$NOCA_TAG" --pull-policy always
```

The examples below show independent commands. Unpinned sandbox creation requires a published `latest` image.

```bash
# Create a VM first or later
noca vm create

# Create a managed sandbox; if run interactively, NOCA will offer to link
# it to a suggested VM. Non-interactive runs print the follow-up link command.
noca sandbox create

# Or choose an exact RFC1123-friendly name (maximum 19 characters).
noca sandbox create --name lucid-forge

# Use a compatible NOCA agent image from another registry.
noca sandbox create --agent-image registry.example/team/noca-agent --base-tag v1

# Override image refresh behavior when needed. The default refreshes :latest
# and reuses a locally cached versioned tag or digest.
noca sandbox create --pull-policy always

# Create a managed sandbox that runs Codex instead of the default NOCA agent.
# Codex rejects parser flags; use --agent-image to select a compatible test image.
noca sandbox create --codex

# Create a sandbox with parser enabled in the agent config. This only toggles
# [parser].enabled in the sandbox; parser endpoint/model settings stay in the
# packaged agent config.
noca sandbox create --parser
noca sandbox edit <sandbox-name> --parser
noca sandbox edit <sandbox-name> --no-parser

# Link or relink explicitly at any time
noca sandbox link <sandbox-name> <vm-name>
noca sandbox unlink <sandbox-name>

# Persisted task execution requires a linked VM
noca task start <sandbox-name> --task-id demo-task --query "open settings"

# List all sandboxes
noca sandbox list

# Inspect a sandbox
noca sandbox status abc123

# Check router and route state
noca router status
noca router route list

# Watch logs interactively
noca sandbox log abc123

# Or print persisted task events for native and Codex sandboxes
noca task logs abc123 --task-id demo-task --limit 100

# Poll events after the last sequence received (use --after 0 to start)
noca task events abc123 --task-id demo-task --after 1000 --limit 100

# Tear down when done
noca sandbox destroy abc123
```

### OpenShell Gateway Lifecycle

NOCA supports exactly OpenShell `v0.1.4`. Docker must be running before the gateway or a sandbox is started. When using Colima, export its absolute Unix socket and verify the daemon first:

```bash
colima start
export DOCKER_HOST="unix://$HOME/.colima/default/docker.sock"
docker info
```

Start the gateway before creating a sandbox:

```bash
noca gateway start
noca gateway status
noca gateway info
```

`gateway start` creates one isolated NOCA-managed user service with a unique `noca-<suffix>` registration. The service identity is deterministic: it is derived from the canonical `~/.noca/openshell/gateway` path, not from the random registration name. Repeated starts therefore reconcile and reuse one exact launchd/systemd service for that state directory. Other OpenShell registrations are ignored.

The manifest records durable operation intent with `provisioning`, `starting`, `running`, `stopping`, `stopped`, or `destroying`. Status reports that lifecycle separately from the observed `Service state`. For example, `Lifecycle: starting` with `Service state: running` means a previous start launched the process but was interrupted before finalization. Rerun the same operation to resume it: rerun `gateway start` for `provisioning`/`starting`, `gateway stop` for `stopping`, and `gateway destroy` for `destroying`. Final state deletion is protected by a resource-scoped record under `~/.noca/operations/openshell-gateway/`, which remains outside the gateway directory until that directory is completely removed; status and destroy use it to report and resume `destroying`/`state` even if `manifest.yaml` is already gone. Gateway-dependent sandbox, task, log, and MCP-sync commands remain disabled until the lifecycle is `running`.

Before starting, stopping, or destroying the gateway, NOCA inspects the exact service and every process holding `gateway/data/openshell.db`. A process is considered managed only when its user, executable, configuration, database, port, and managed root all match. Unknown or ambiguous database users fail closed and are reported; NOCA never kills them. `gateway stop` waits for the service, PID, listener, and database handle to disappear before recording `stopped`, so repeated stop is a true inactive no-op and a stale live process cannot be hidden by manifest state.

The gateway uses TLS and mTLS user authentication for CLI RPCs. OpenShell issues and manages sandbox bearer tokens; user private keys are never mounted into workloads. Protected RPCs reject unauthenticated callers. Gateway JWT keys stay in owner-only files and use OpenShell's session defaults. On macOS, gateway provisioning discovers the native host address from Docker's host network using a pinned, disposable BusyBox DNS probe. The numeric callback address is recorded in the manifest and certificate SANs. Native Linux uses loopback. The CLI registration remains loopback HTTPS.

The CLI and gateway release archives are downloaded from the fixed NVIDIA `v0.1.4` release. Each archive is checked against its matching official SHA-256 manifest. If a compatible external executable reports exactly `0.1.4`, NOCA atomically symlinks it into its own cache and never modifies the external target. Binary reuse does not transfer gateway ownership.

```bash
# Restore/select the exact gateway recorded in the managed manifest.
noca gateway select <name>

# Stop and restart the managed gateway.
noca gateway stop
noca gateway start

# Interactive destroy asks for confirmation. Automation must pass --yes.
noca gateway destroy
noca gateway destroy --yes
```

After confirmation, destroy durably records `destroying` and advances through `sandboxes`, `service`, `registration`, and `state` stages. Sandbox creation shares the gateway mutation lock, so a NOCA create either commits before destroy inventories it or waits until destruction finishes and then fails against the removed manifest. Destroy starts a stopped managed gateway if necessary, repeatedly inventories and deletes every sandbox it hosts across all workspaces until the inventory is empty, clears the local sandbox registry, removes the exact recorded service and registration, and deletes the managed gateway data directory. Before deleting that directory, it publishes a generic operation-journal record keyed by the canonical gateway-root hash; the record is cleared only after directory deletion succeeds. Every stage is retryable; rerunning destroy resumes without asking for confirmation again, including when only the operation record survives. Registration name or endpoint drift aborts the operation, and a resumed destroy never recreates a registration that was already removed. The pinned `v0.1.4` binary cache is retained.

Initial gateway provisioning renders and hashes its deterministic config, environment, and service definition before publishing a create-only `provisioning` manifest as the first durable managed-state file. Artifact writes then become idempotent: a restart recreates missing files from the recorded plan, accepts exact matches, and refuses unexpected content without overwriting it. Once provisioning is complete, normal lifecycle states require every recorded artifact to exist and match its hash.

Sandbox creation verifies the agent base image, builds a derived image with Docker against the gateway's selected daemon, and passes the image reference plus generated policy to OpenShell. It waits for `Ready`, verifies object identity, workspace, gateway binding and ownership labels, then finalizes the local record. Inventory follows opaque continuation tokens across every page. Accepted asynchronous deletions must complete before registry or gateway state is removed.

Every sandbox command—including tasks, logs, router probes, and VM unlink cleanup—is scoped to the managed gateway and the record's workspace. Router startup is independent of the gateway. Sandbox creation grants router access through the existing generated policy; no OpenShell provider, profile, inference route, or per-sandbox router attachment is created.

The OpenShell state layout is:

```text
~/.noca/
├── installation-id
├── sandboxes.yaml
└── openshell/
    ├── .mutation.lock
    ├── v0.1.4/
    │   ├── <host-platform>/
    │   │   ├── openshell
    │   │   └── openshell-gateway
    │   └── supervisor/<docker-linux-arch>/openshell-sandbox
    └── gateway/
        ├── manifest.yaml
        ├── gateway.toml
        ├── gateway.env
        ├── data/openshell.db
        ├── tls/
        ├── jwt/
        ├── logs/
        └── service/
```

`manifest.yaml` schema 1 records the canonical database path, the full gateway-root hash, the derived service identity, and the service-definition hash. Destroying the managed gateway retains `v0.1.4/` so verified binaries can be reused.

The opt-in persistence canary uses a temporary `HOME`, requires a running Docker daemon plus a signed ECR image under the local tag `noca-agent:latest`, and waits beyond OpenShell's 300-second orphan grace period. See [live-test prerequisites](../../live_tests/README.md#gateway-persistence-canary) for the image, signature, and credential setup:

```bash
NOCA_LIVE_PERSISTENCE_CANARY=1 AWS_ENV=1 \
  go test -tags live ./cmd \
  -run TestLiveGatewayRestartPreservesSandbox -v -timeout 12m
```

It records the sandbox object and Docker container identities, stops and restarts the gateway, verifies exactly one database holder, waits 305 seconds, and confirms that the same sandbox remains `Ready`. Cleanup is restricted to the isolated temporary-home gateway.

### Model Router Clean Start

Configure a model provider available to your account. The NVIDIA example sets the API endpoint explicitly; use the endpoint for your own account. Replace model and function placeholders before running the commands; choose a vision-capable model for screenshot requests. Steps must be followed in this order:

```bash
# 1. Start the managed OpenShell v0.1.4 gateway
noca gateway start
noca gateway status  # wait until "Connected"

# 2. Configure provider and routes
#    The default sandbox/router setup in this repo uses two aliases:
#    `noca/planning` and `noca/general`.
printf 'NVIDIA API key: '
read -r -s NVIDIA_API_KEY
printf '\n'
export NVIDIA_API_KEY
noca router provider create --name nvidia-prod --type nvidia --base-url https://integrate.api.nvidia.com --from-existing
noca router route add \
  --alias noca/planning \
  --provider nvidia-prod \
  --model '<available-model-id>' \
  --timeout 120
noca router route add \
  --alias noca/general \
  --provider nvidia-prod \
  --model '<available-vision-model-id>' \
  --timeout 60

# Optional Omniparser route through the NOCA router. Parser is off by default
# in every sandbox until `sandbox create --parser` or `sandbox edit --parser`.
# The packaged sandbox config posts parser requests to
# http://host.openshell.internal:8090/v1/completions with X-Model-Id: noca/parser.
# The router then posts image-only JSON to this NVCF provider's full base URL.
export NVCF_API_KEY="<your-nvcf-api-key>"
noca router provider create \
  --name nvcf-parser \
  --type nvcf \
  --base-url 'https://api.nvcf.nvidia.com/v2/nvcf/pexec/functions/<your-function-id>' \
  --from-existing
noca router route add \
  --alias noca/parser \
  --provider nvcf-parser \
  --model omni-parser \
  --capability parser \
  --timeout 30

# 3. Start the router (separate terminal, or remove --foreground to daemonize)
#    The router listens on fixed port 8090. Sandbox policy grants access;
#    router startup does not configure OpenShell providers or inference routes.
noca router start --foreground

# 4. Create a sandbox (needs the gateway; inference also needs the router)
noca sandbox create
```

The router uses **fixed port 8090** and advertises **`http://host.openshell.internal:8090/v1`** to sandboxes. Alternate listener ports or managed `public_url` values are rejected: correct conflicting values in `~/.noca/router.yaml`. An occupied port causes an error, with no automatic alternate port and no termination of an unverified listener. Upstream provider URLs and credentials remain router configuration. The sandbox policy permits specific HTTP paths and binaries; the host alias alone does not grant access. The router binds only to `127.0.0.1:8090` and rejects wildcard or non-loopback listeners. Existing `listen: ":8090"` configurations must be changed to `listen: "127.0.0.1:8090"`. It has no inbound client authentication, so local processes can use it. Sandbox access requires a container runtime that forwards `host.openshell.internal` to the host loopback; runtimes that resolve it only to a host bridge/LAN address cannot reach this listener. Run `noca router probe <sandbox-id>` to verify connectivity. Do not expose the port through a LAN-facing proxy.

Verify inference from inside the sandbox:

```bash
# Quick probe (tests full chain: sandbox → OpenShell HTTP enforcement → router)
noca router probe <sandbox-name>

# Or manual test with multi-model routing via X-Model-Id header
openshell sandbox exec -n <sandbox-name> --no-tty --timeout 30 -- \
  curl -s --max-time 20 http://host.openshell.internal:8090/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "X-Model-Id: noca/planning" \
  -d '{"model":"noca/planning","messages":[{"role":"user","content":"What is 2+2? Answer with just the number."}],"max_tokens":10}' \
  < /dev/null
```

The router selects the alias from `X-Model-Id` when present, otherwise from the JSON `model` field. The direct sandbox-to-router path preserves the body model; the header is optional for model requests and is used for image-only parser requests. The `< /dev/null` is needed in non-interactive shells so `openshell sandbox exec` exits cleanly.

Verify parser routing from inside the sandbox:

```bash
# This tests sandbox → OpenShell HTTP enforcement → NOCA router → NVCF parser.
# The payload file avoids OpenShell's command-argument size limit.
curl -L -s -o /tmp/noca-parser-sample.png \
  https://www.conceptdraw.com/How-To-Guide/picture/Windows8Startscreen.png
python3 -c 'import base64,json; img=open("/tmp/noca-parser-sample.png","rb").read(); open("/tmp/noca-parser-payload.json","w").write(json.dumps({"image":base64.b64encode(img).decode("ascii")}))'
openshell sandbox exec -n <sandbox-name> --no-tty --timeout 60 -- \
  curl -s --max-time 45 http://host.openshell.internal:8090/v1/completions \
  -H "Content-Type: application/json" \
  -H "Accept: application/json" \
  -H "X-Model-Id: noca/parser" \
  -d @/tmp/noca-parser-payload.json \
  < /dev/null
```

## MCP servers

Use `noca mcp add`, `login`, `logout`, `check`, `list`, and `remove` to register and authenticate MCP servers
with a short capability summary. Host login, connection checks, approvals and
`noca mcp relay <sandbox>` run directly in the Go CLI. No host installation of
`noca-agent` is required. The native sandbox agent searches a local catalog and
loads matching tools through Pydantic AI's deferred loading mechanism. See
[MCP setup and discovery](../mcp-support.md) for registration, authentication,
sandbox sync and deployment instructions.

## VM Usage

```bash
# Create and provision a local Ubuntu 24.04 Multipass VM
noca vm create

# Register an existing machine or Multipass instance
noca vm add

# Link a sandbox to a VM explicitly
noca sandbox link <sandbox-name> <vm-name>

# List registered VMs
noca vm list

# Remove the sticky VM link and restore services-vm inside the sandbox config
noca sandbox unlink <sandbox-name>
```
## Architecture

[![NOCA architecture explorer: operator host, agent sandbox and target services](../architecture.svg)](https://github.com/NVIDIA/NOCA/deployments)

**[Open documentation deployments →](https://github.com/NVIDIA/NOCA/deployments)** Drill into components, trace requests, and explore Full/Lite paths, simulated failures, and proposed extensions.

Open the latest successful `github-pages` deployment, then choose **Explorer** in the documentation navbar. No local server is needed.

NOCA is a Go/Cobra CLI for operators and external automation. Callers pass command arguments and receive command output and an exit status; task read commands return formatted JSON payloads. The CLI has no separate stdin-driven task bridge or streaming stdout event protocol.

The CLI manages agent sandboxes through OpenShell and deploys desktop services to Multipass or BYOVM targets over SSH. A linked sandbox calls those services directly over HTTPS; SSH is also used for the operator's noVNC desktop tunnel. Inference calls `http://host.openshell.internal:8090/v1` through OpenShell network enforcement, then the NOCA router selects the upstream provider.

See [docs/cli-protocol-spec.md](../cli-protocol-spec.md) for the implemented task protocol, [docs/architecture.svg](../architecture.svg) for the architecture diagram, [docs/architecture.md](../architecture.md) for the CLI's component-level design, and the [agent architecture](../../agent/docs/architecture.md) for how the agent plans and runs tasks.

## Commands

| Command | Description |
| --- | --- |
| `noca version` | Print CLI version |
| `noca completion <shell>` | Generate shell completions |
| **Gateway** | |
| `noca gateway start` | Start the OpenShell gateway |
| `noca gateway status` | Show gateway status and connection info |
| `noca gateway stop` | Stop the managed gateway while preserving its registration and data |
| `noca gateway destroy [--yes]` | Delete every hosted sandbox and destroy the managed gateway |
| `noca gateway info` | Show managed gateway details |
| `noca gateway select <name>` | Restore/select the exact managed gateway registration |
| **Task (protocol-stable)** | |
| `noca task start <target> --task-id <id> [--query "..."]` | Start or resume a persisted agent task |
| `noca task status <target> --task-id <id>` | Query persisted task state |
| `noca task events <target> --task-id <id> [--after SEQ] [--limit N]` | Read persisted task events; with `--after`, return sequences strictly greater than SEQ in ascending order and the first N matches; otherwise return the latest N. Omit `--limit` for all matches. Resume from the last returned sequence, which may have gaps |
| `noca task logs <target> --task-id <id> [--limit N]` | Read persisted task log events |
| `noca task stop <target> --task-id <id>` | Stop a running task cooperatively |
| `noca task session start <target> [--session-id <id>] [--force]` | Start a Lite session |
| `noca task session status <target> [--session-id <id>] [--limit <n>]` | Show a Lite session and its recent requests |
| `noca task session terminate <target> [--status succeeded\|failed\|interrupted]` | Terminate the running Lite session |
| `noca task view <target>` | Capture a screenshot and its `state_id` through Lite mode |
| `noca task send <target> --service <svc> --method <method> --path <path> [--json '<body>'] [--param key=value]... [--timeout <seconds>]` | Execute one Lite service request |
| **Sandbox** | |
| `noca sandbox create [--name <name>] [--agent-image <repository-or-reference>] [--codex] [--parser] [--lite] [--base-tag <tag>] [--pull-policy always\|missing\|never] [--skip-image-verification]` | Create a managed sandbox, optionally selecting its name, runtime, image and refresh policy |
| `noca sandbox destroy <target>` | Tear down a sandbox pair |
| `noca sandbox edit <target> --parser` | Enable parser in the sandbox agent config |
| `noca sandbox edit <target> --no-parser` | Disable parser in the sandbox agent config without removing parser endpoint settings |
| `noca sandbox config view <target>` | Show routed models and effective compatibility settings by role |
| `noca sandbox config set <target> --file <file.toml>` | Replace the sandbox's saved compatibility overrides |
| `noca sandbox config reset <target>` | Remove saved compatibility overrides |
| `noca sandbox info <target>` | Show sandbox config and interface mode |
| `noca sandbox link <sandbox> <vm>` | Link a sandbox to a registered VM and make its tool-server host sticky |
| `noca sandbox list` | List all sandboxes with their states |
| `noca sandbox log <target>` | Interactive log viewer (TUI) |
| `noca sandbox mcp sync <target>` | Strictly synchronize local MCP policy and discovery from the host registry |
| `noca sandbox model <target>` | Reserved command; per-sandbox model alias overrides are not implemented (use `noca router route` for router-wide aliases) |
| `noca sandbox status <target>` | Detailed status of a single sandbox |
| `noca sandbox upload <target> <local-path> [destination]` | Upload files or directories through OpenShell |
| `noca sandbox skill upload <target> <skill-directory>` | Upload a skill to the native agent or Codex discovery directory |
| `noca sandbox tools <target>` | List the tools reported by the sandbox runtime (Lite: allowed service routes) |
| `noca sandbox unlink <sandbox>` | Remove a sandbox's linked VM and restore `services-vm` |
| **Router** | |
| `noca router start [--foreground]` | Start the host-local NOCA Model Router |
| `noca router stop` | Stop the router (finds process even without PID file) |
| `noca router status` | Show router health + route/provider tables |
| `noca router route add --alias ... --provider ... --model ... [--capability chat\|parser] [--timeout]` | Add a chat or parser alias route; default capability is `chat` |
| `noca router route list` | List all alias-to-model mappings |
| `noca router route remove <alias>` | Remove a model alias route |
| `noca router provider create --name ... --type nvidia\|nvcf\|openai\|anthropic\|local [--base-url] [--api-key-env] [--from-existing] [--api-key-stdin]` | Create upstream provider |
| `noca router provider update <name> [--type] [--base-url] [--api-key-env] [--api-key-stdin]` | Update an existing provider's configuration |
| `noca router provider list` | List providers with credential status |
| `noca router provider delete <name>` | Remove a provider (fails if routes reference it) |
| `noca router probe <sandbox-id>` | Repair router policy and verify sandbox-to-router access |
| **VM** | |
| `noca vm create [--service-tag <tag>]` | Create and provision a new local Multipass VM; optionally pin the NOCA services package tag |
| `noca vm add [--service-tag <tag>]` | Register an existing Multipass VM or external machine; optionally pin the NOCA services package tag |
| `noca vm list` | List registered VMs |
| `noca vm services status <name>` | Inspect active-stage process ownership, liveness, and readiness |
| `noca vm services start <name>` | Start or reconcile the active NOCA service bundle without rotating credentials |
| `noca vm services stop <name>` | Stop only processes owned by the active NOCA service bundle |
| `noca vm services restart <name>` | Safely stop and start the active service bundle without rotating credentials |
| `noca vm remove <name>` | Remove a VM from the local registry |
| `noca vm destroy <name>` | Delete a Multipass VM and remove it from the registry |
| `noca vm credentials <name>` | Print stored SSH, VNC, noVNC, and tunnel details |
| `noca vm tunnel <name> --local-port <port>` | Forward a VM noVNC desktop to `127.0.0.1:<port>` |
| `noca vm dashboard` | Start the local web dashboard for registered VM desktops |
| **Other** | |
| `noca actions` | Describe Lite service actions and request shapes |

Use `--help` on any command for detailed usage information.

### Help Shortcuts

These are the command groups we used while validating the model-router flow:

```bash
noca --help
noca gateway --help
noca sandbox --help
noca router --help
noca router provider --help
noca router route --help
noca router probe --help
noca task --help
```

### Parser Router Setup And Test Commands

Use this sequence when you want the sandbox agent to call Omniparser through the NOCA router. Omniparser is the only parser currently supported by this parser capability. Parser execution is disabled by default in packaged sandboxes; it runs only after `noca sandbox create --parser` or `noca sandbox edit <sandbox> --parser` sets `[parser].enabled = true`.

1. Start OpenShell and configure normal chat routes:

```bash
noca gateway start
noca gateway status

printf 'NVIDIA API key: '
read -r -s NVIDIA_API_KEY
printf '\n'
export NVIDIA_API_KEY
noca router provider create \
  --name nvidia-prod \
  --type nvidia \
  --base-url https://integrate.api.nvidia.com \
  --from-existing
noca router route add \
  --alias noca/general \
  --provider nvidia-prod \
  --model '<available-vision-model-id>' \
  --capability chat \
  --timeout 60
noca router route add \
  --alias noca/planning \
  --provider nvidia-prod \
  --model '<available-model-id>' \
  --capability chat \
  --timeout 120
```

2. Configure the parser provider and route:

```bash
export NVCF_API_KEY="<your-nvcf-api-key>"
noca router provider create \
  --name nvcf-parser \
  --type nvcf \
  --base-url 'https://api.nvcf.nvidia.com/v2/nvcf/pexec/functions/<your-function-id>' \
  --from-existing
noca router route add \
  --alias noca/parser \
  --provider nvcf-parser \
  --model omni-parser \
  --capability parser \
  --timeout 30
```

Provider defaults are intentionally different:

```text
nvidia endpoint: https://integrate.api.nvidia.com → NVIDIA_API_KEY
nvcf endpoint:   https://api.nvcf.nvidia.com      → NVCF_API_KEY
```

Use `NVIDIA_API_KEY` for NVIDIA-hosted chat/inference routes. Use `NVCF_API_KEY` for the Omniparser NVCF function route. Route capability defaults to `chat` when `--capability` is omitted; parser routes must be created explicitly with `--capability parser`. For parser providers, `--base-url` is the exact upstream POST target. Do not split the function URL into a provider base URL plus route endpoint; routes no longer have an endpoint field.

3. Start or restart the router:

```bash
noca router start
noca router status
noca router provider list
noca router route list
```

Expected route table shape:

```text
ALIAS            PROVIDER     MODEL          CAPABILITY  TIMEOUT
noca/general     nvidia-prod  ...            chat        60
noca/planning    nvidia-prod  ...            chat        120
noca/parser      nvcf-parser  omni-parser    parser      30
```

4. Create a parser-enabled sandbox, or enable parser on an existing one:

```bash
noca sandbox create --parser

# Or, for an existing sandbox:
noca sandbox edit <sandbox-name> --parser
noca sandbox status <sandbox-name>
noca sandbox info <sandbox-name>
```

`sandbox status`, `sandbox info`, and `sandbox list` should show parser enabled. VM link/unlink should not change parser state:

```bash
noca sandbox link <sandbox-name> <vm-name>
noca sandbox status <sandbox-name>
noca sandbox unlink <sandbox-name>
noca sandbox status <sandbox-name>
```

5. Confirm the in-sandbox parser config:

```bash
openshell sandbox exec -n <sandbox-name> --no-tty --timeout 30 -- \
  sh -lc 'awk '\''BEGIN{p=0} /^\[/{p=($0=="[parser]")} p{print}'\'' /app/config/config.toml' \
  < /dev/null
```

Expected:

```toml
[parser]
enabled = true
model = "noca/parser"
base_url = "http://host.openshell.internal:8090/v1/completions"
api_key = "dummy"
timeout = 30
```

6. Create a parser payload from a PNG file:

```bash
curl -L -o /tmp/noca-parser-sample.png \
  https://www.conceptdraw.com/How-To-Guide/picture/Windows8Startscreen.png

python3 -c 'import base64,json; img=open("/tmp/noca-parser-sample.png","rb").read(); open("/tmp/noca-parser-payload.json","w").write(json.dumps({"image":base64.b64encode(img).decode("ascii")}))'
```

7. Test parser through the host router directly:

```bash
curl -s --max-time 45 http://127.0.0.1:8090/v1/completions \
  -H "Content-Type: application/json" \
  -H "Accept: application/json" \
  -H "X-Model-Id: noca/parser" \
  -d @/tmp/noca-parser-payload.json
```

Successful parser output should include parser JSON from upstream, usually with an `omni_parser` object and `parsed_content_list`.

8. Test parser through the sandbox path:

```bash
openshell sandbox exec -n <sandbox-name> --no-tty --timeout 60 -- \
  curl -s --max-time 45 http://host.openshell.internal:8090/v1/completions \
  -H "Content-Type: application/json" \
  -H "Accept: application/json" \
  -H "X-Model-Id: noca/parser" \
  -d @/tmp/noca-parser-payload.json \
  < /dev/null
```

This exercises the production route used by the agent: sandbox → OpenShell HTTP enforcement → NOCA router → NVCF.

9. Test capability mismatch handling:

```bash
# Chat-completions should reject parser routes. Parser traffic must use the
# OpenShell-supported completions path shown above.
curl -s http://127.0.0.1:8090/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "X-Model-Id: noca/parser" \
  -d '{"model":"noca/parser","messages":[]}'
```

This should return a JSON error with code `capability_mismatch`.

10. Inspect the saved router config if anything looks off:

```bash
cat ~/.noca/router.yaml
noca router status
```

The parser provider should have `type: nvcf`, `api_key_env: NVCF_API_KEY`, and `base_url` set to the full NVCF function URL. The parser route should have `capability: parser` and should not have an `endpoint` field.

For a default input-safety preflight on chat and Responses routes, see the
[NeMo Guardrails router setup](../router-guardrails.md). Use `noca guardrail start`
to start the service and enable input checks, and `noca guardrail disable`
to turn them off. No manual `router.yaml` edit is needed.

### Current CLI Gaps

These commands appear in `--help`, and this is their current implementation status in this branch:

- `noca router probe <sandbox-id>` is wired: it repairs the owned router policy block under the sandbox policy lock, waits for activation, reconciles managed client URLs while preserving direct provider endpoints, ensures the router is running, then runs `openshell sandbox exec` with a curl probe request to `http://host.openshell.internal:8090/v1/chat/completions`
- `noca task start <target> --task-id <id> [--query "..."]` is wired for managed sandboxes: it launches the recorded agent runtime inside the sandbox, rejects conflicting active tasks on the same sandbox, and requires the sandbox to be linked to a VM first
- `noca task session start|status|terminate`, `noca task view`, and `noca task send` are wired for Lite sandboxes through the native agent's `lite-*` commands; start rejects an already-running Lite session unless `--force` is used, and terminate defaults to `succeeded`
- `noca sandbox edit --lite` intentionally fails before mutation. Lite mode must be selected when creating a replacement sandbox with `noca sandbox create --lite`.
- `noca sandbox model <target>` intentionally fails because per-sandbox model alias overrides are not implemented. Configure router-wide aliases with `noca router route add`, `noca router route list`, or `noca router route remove`.

### Sandbox Modes

By default, native agent images must pass Cosign verification with the CLI's embedded public key before sandbox creation. The build uses the verified manifest digest, even for cached images. Install Cosign first; see [Signed agent setup](../signed-agent.md) for registry access, AWS mirrors, and the private-signature transparency-log limitation. For an unsigned local development image, use `--agent-image noca-agent:dev --pull-policy never --skip-image-verification`. This records `image_verification_skipped: true` in sandbox metadata.

**Managed (default):** The NOCA Agent runs in an OpenShell-managed sandbox with policy-enforced isolation and uses the desktop services on its linked VM. Open the target desktop with `noca vm dashboard <vm>`.

```bash
noca sandbox create
```

New managed sandboxes use `noca-agent` by default and record `agent_runtime: native`. The default image is `ghcr.io/nvidia/noca:latest`. `--agent-image` selects another compatible image repository; the existing `--base-tag` selects its tag. A full tagged image or digest can be passed directly with `--agent-image`, without `--base-tag`. Custom registries use the operator's existing Docker credentials. Package creation checks that the image supports the native CLI and packaged configuration. Existing sandbox records without a runtime marker are unsupported and must be recreated. `--lite` uses the same native image; Codex uses its local runtime image.

The OpenShell sandbox image and its existing `runtime.env` set `OPENSHELL=true` for native agent command compatibility. OpenShell exec sessions filter image environment variables, so task launchers source `runtime.env` on both start and resume. Rebuild existing sandbox images to pick up this environment setting. Linking an HTTPS VM configures TLS passthrough for all three service ports (8000, 8001, 8002); the agent verifies the VM certificate using the uploaded service CA. Relink existing sandboxes to apply the updated desktop-port policy.

Native, Lite, and Codex sandboxes start with `[services].base_host = "services-vm"` inside `/app/config/config.toml`. Linking rewrites the host, service authentication and CA settings, and adds OpenShell network policy endpoints for VM ports `8000`, `8001`, and `8002`. Computer Use, Browser Use, and Terminal Use all use HTTPS. The CLI uploads the VM's public CA certificate during linking; packages or VM records without the required HTTPS transport are rejected. Unlinking removes those endpoints and restores the unlinked defaults.

Native tasks run sequentially and require tool approvals by default. Pass `--approve-tools` with `task start --query` to pre-approve all available tools for a new native task. The agent saves that policy; omit the flag when resuming. The flag is supported only for native-agent tasks and cannot change an existing task's approval policy. `task start --query` creates a new task; starting an existing task with a query fails. Omit `--query` to resume a suspended or interrupted task. Inspect pending requests with `task status`, record an approval with `task respond --request-id <id> --decision approve` (or `deny`), then resume. Input requests use `--message` instead of `--decision`. Startup succeeds only after the launched process acknowledges ownership in the persisted event log. Native task listing, status, events, logs, result, stop and context injection use the agent's public CLI. Native task destruction, plan-history commands, and tool catalog inspection on non-Lite sandboxes report that they are unsupported.

Codex sandboxes are created with `noca sandbox create --codex`. They require the locally built `noca-codex:local` image, default to pull policy `never`, embed `/app/.codex/config.toml`, configure Codex inference through the `noca/general` model alias, set `agent_runtime: codex` in `~/.noca/sandboxes.yaml`, and show `codex` in the `sandbox list` `AGENT` column. For Codex, an explicit `--agent-image` must also be `noca-codex:local`. Codex uses the same SQLite task-store lifecycle as the native runtime, with model, endpoint, and credentials read from `/app/config/config.toml`. `task logs` reads persisted events; the sandbox log viewer shows the active task or all persisted tasks when idle. Codex runs tools without approval prompts and rejects explicit `--approve-tools` flags. Plan inspection, task destruction, and Lite commands are unsupported; `sandbox tools` lists the Codex tool catalog.

Build and verify the local image from the NOCA repository root:

```bash
docker build -t noca-codex:local 3p_agents/codex
bash 3p_agents/codex/scripts/verify-image.sh
noca sandbox create --codex --name codex-local
```

See the [Codex build guide](../../3p_agents/codex/README.md) for platform options and prerequisites.

The derived build adapts process cleanup to OpenShell’s positive-PID signal policy and rejects an unexpected runner implementation. Codex images remain outside the native/Lite signing-key check.

Parser enablement is also sandbox-local state, but it is independent from VM linking. Parser is off by default. `noca sandbox create --parser` creates the sandbox with `parser_enabled: true` in `~/.noca/sandboxes.yaml` and rewrites only this value inside `/app/config/config.toml`:

```toml
[parser]
enabled = true
```

`noca sandbox edit <sandbox> --parser` sets the same value after creation. `noca sandbox edit <sandbox> --no-parser` writes `enabled = false`. The CLI intentionally preserves the rest of the `[parser]` section, including `model`, `base_url`, `api_key`, and `timeout`.

Codex rejects `--parser` at creation and parser edits after creation. Parser settings apply to native agent sandboxes.

The packaged sandbox config defaults parser to the NOCA router, but keeps it disabled:

```toml
[parser]
enabled = false
model = "noca/parser"
base_url = "http://host.openshell.internal:8090/v1/completions"
api_key = "dummy"
timeout = 30
```

That shape matters. The only supported parser is Omniparser, represented by `model = "noca/parser"` in the sandbox and `model = "omni-parser"` in the router route metadata. The NOCA agent parser client posts directly to `base_url`, sends `X-Model-Id: noca/parser`, and sends an image-only JSON body. OpenShell permits standard inference paths such as `/v1/completions`; the NOCA router then uses the `X-Model-Id` header to select the parser-capability route and forward the image-only parser request upstream.

When parser is enabled in the sandbox, the runtime flow is:

```text
NOCA agent screenshot tool
  → raw desktop screenshot from NOCA controllers
  → vision analysis through normal LLM route
  → optional parser POST http://host.openshell.internal:8090/v1/completions
       headers: X-Model-Id: noca/parser
       body:    {"image":"<base64_png>"}
  → OpenShell HTTP policy enforcement
  → NOCA router /v1/completions
  → configured parser provider base_url
       body forwarded upstream: {"image":"<base64_png>"}
  → raw parser JSON returned to the NOCA agent
```

The router does not send the route alias or model to the upstream parser. It uses the alias only to find the parser route and provider, validates that the route has `capability: parser`, injects the provider API key, and forwards only the image body.

**Managed lite:** Creates a native-agent sandbox (same image, Cosign verification, and VM linking as the default mode) marked `lite: true`, for harnesses that do their own reasoning. Each command runs the agent's matching `lite-*` command inside the sandbox through `openshell sandbox exec`. One Lite session runs at a time; `task session start --force` ends the running session as `interrupted` before starting the replacement. `task view` saves a screenshot in the sandbox and returns its `state_id` for visual input. For an accessibility action, use the `state_id` and `ref` from the same retained accessibility snapshot. `task send` accepts only the routes listed by `noca sandbox tools <sandbox>` and returns the service status, headers, and body as data, including HTTP error statuses. `task session status` shows the session with its recent requests, and `task session terminate` defaults to `succeeded`. Sessions and redacted request records are kept in `lite.sqlite3` in the agent state directory. Lite sandboxes created before Lite moved to the native agent show `noca (recreate required)` and are unsupported; recreate them.

`noca sandbox tools <sandbox>` asks the sandbox image for its current catalog. Codex sandboxes use `/app/run_with_harness.py --config /app/config/config.toml --state-dir /app/.noca_runs tools`; Lite sandboxes return the allowed route catalog from the native agent's `lite-tools` command. Full native sandboxes do not support this catalog command. The command prints a table by default and returns the raw catalog with `--output json`.

```bash
noca sandbox create --lite --name lite-demo
noca sandbox link lite-demo <registered-target>
noca task session start lite-demo
noca task view lite-demo
noca task send lite-demo --service browser --method POST --path /session/initiate --json '{}'

# Replace <browser-session-id> below with body.session_id from /session/initiate.
noca task send lite-demo --service browser --method POST --path /navigation/go_to_url \
  --json '{"session_id":"<browser-session-id>","url":"https://example.com"}'
noca task send lite-demo --service browser --method POST --path /session/cleanup \
  --json '{"session_id":"<browser-session-id>"}'
noca task session status lite-demo

# Check status_code and body for each request. Use failed or interrupted if applicable.
noca task session terminate lite-demo --status succeeded
```

**BYOVM (Bring Your Own VM):** The NOCA Agent runs in an OpenShell sandbox, but controls a VM you provide. The CLI deploys the necessary API servers to your VM via SSH.

```bash
noca vm add
noca sandbox create --name my-sandbox
noca sandbox link my-sandbox <registered-target>
```

BYOVM service packages are cached under `~/.noca/cache/services/`. Set `noca_services_version` to pin a default service package, or pass `--service-tag v0.0.6` to `noca vm add` / `noca vm create` for a one-off override. The flag accepts either `v0.0.6` or `0.0.6`; when `noca_services_version` is unset, `noca vm add` resolves the latest compatible published service release. During provisioning, the installer starts the packaged service binaries directly, and the packaged launch scripts provision or reuse the host browser runtime on the target.

### VM Service Lifecycle

Use the same lifecycle commands for the packaged Computer, Browser, and Terminal services on registered Windows, Linux, and macOS targets.

```bash
noca vm services status windows-ax
noca vm services stop windows-ax
noca vm services start windows-ax
noca vm services restart windows-ax

# The same commands accept a registered Linux VM name.
noca vm services status linux-vm
```

Lifecycle operations resolve the exact installation from the remote `active-stage.json` marker. They do not select the newest directory or a historical scheduled task. `stop` verifies that listeners on ports `8000`, `8001`, and `8002` are the expected executables beneath that active stage before terminating them. A foreign listener causes a non-mutating `conflict` failure. Repeated start and stop operations are idempotent, and `start` reconciles an owned partial bundle before launching the complete bundle.

On Windows, listener ownership is determined from `Win32_Process.ExecutablePath`. The scheduled task is a launcher rather than the service-state authority. Start registers it with a one-time trigger one minute in the future and also starts it immediately. The trigger provides one second chance if an interactive desktop becomes available by that retry time. After authenticated readiness succeeds, the pending trigger is cleared without replacing or interrupting the running task. An already-running `start` also clears it. The retry checks authenticated liveness under the VM lock and skips launching an already-live bundle. Stop unregisters the exact active-version task before terminating its owned processes, so an intentional stop cancels any pending retry.

On Linux, secure credential deployments run under a `noca-services-*.service` systemd unit. Installation and credential refresh enable automatic startup at boot; services become ready after the desktop and browser finish initializing. Failed starts retry after five seconds. Replacing a service version stops and disables the replaced units and enables the installed unit. `noca vm services stop <name>` stops services without disabling boot startup.

Start, stop, restart, service installation, and credential refresh share an OS-managed lock on the VM. Competing mutations fail with `another service operation is in progress`; `status` remains available. Restart holds the lock continuously through stop, start, and verification. Linux uses `flock`; Windows uses global named mutexes, including coordination with its scheduled launcher. The remote command owner finishes its active command before releasing the lock on input EOF; process termination releases the OS lock. Windows also prevents a new operation from overlapping a delegated launcher that outlives its original owner. All participating clients must use a CLI version with this locking protocol.

The reported aggregate states are:

- `running`: all three active-stage processes pass authenticated liveness and readiness checks.
- `degraded`: all services are live, but at least one readiness check fails.
- `partial`: only part of the owned bundle is listening or live.
- `stopped`: no service in the bundle is listening.
- `conflict`: a required port is owned by an executable outside the active stage.
- `unreachable`: the CLI could not connect to the VM over SSH.
- `error`: the VM was not contacted or inspected successfully for a non-connectivity reason, such as an unsupported platform, invalid active-stage marker, or remote inspection failure.

Computer service liveness (`/health/live`) and readiness (`/health/ready`) are reported separately. A temporarily unavailable desktop therefore appears as `degraded`, not stopped. Browser and Terminal use their authenticated `/health` endpoints.

Start, stop, and restart preserve the active stage's `service-auth-token` and `service-tls` files byte-for-byte. They do not generate, append, rotate, or redistribute credentials, so linked sandboxes retain access across a restart. Credential rotation remains a separate provisioning concern. Lifecycle control supports `windows`, `linux-x86_64`, and `linux-arm64`; other recorded service platforms return an explicit unsupported-platform error.

Lifecycle failures return a nonzero exit code. Text mode prints any available state before the error. JSON mode emits the structured status—including `state` and `error`—before returning the same nonzero exit code, so callers retain diagnostic context for SSH failures, marker failures, conflicts, and failed mutations.

### Interactive Log Viewer

The `noca sandbox log` command opens a TUI with:

- **Tab switching** between container logs and execution logs
- **Arrow key navigation** for scrolling through log history
- **Search/filter** to find specific entries
- **Auto-scroll** with toggle

### Sandbox model settings

Automatic model selection requires no extra steps. For a regular native-agent
sandbox, inspect the active settings with `noca sandbox config view <target>`.
Save an optional [model TOML](../../agent/examples/models/) for a new task and
future tasks with `noca task start <target> --task-id <id> --query "Open Settings" --model-config <file.toml>`.
You can also use `sandbox config set` before starting a task. Each file replaces
the saved overrides. The model field checks the selected route and cannot
reroute it. When the upstream changes, saved settings for the previous model
become inactive. Finish or stop active tasks before changing settings.
Global `--config` selects the host CLI YAML.

### Task Concurrency Model

For autonomous execution, NOCA currently treats each sandbox or VM target as a single-task execution lane.

- On the same sandbox or VM, the harness should queue follow-up tasks instead of launching multiple parallel agents against the same target.
- `noca task start <target> --task-id <id> [--query "..."]` is therefore a single-active-task operation today. It also performs a preflight check that the sandbox is linked to a VM. If no VM is linked, the CLI rejects the launch and tells you to run `noca sandbox link <sandbox> <vm>`.
- If a task is already running on that target, the CLI rejects the new launch instead of orphaning the older background process.
- For independent work, concurrency should come from multiple targets: the same harness process can drive separate sandboxes or VMs in parallel, with one active autonomous task per target.

### Sandbox-To-VM Linking

- `noca sandbox create` prompts for linking only in an interactive terminal. In non-interactive contexts it skips the prompt and prints the follow-up `noca sandbox link <sandbox> <vm>` command instead.
- The create-time suggestion prefers the first VM that is not referenced by any sandbox link. If no unlinked VM exists, create another VM or unlink an existing sandbox first.
- A VM may be linked to only one sandbox at a time. `noca vm list` shows the linked sandbox name in the `LINKED_SANDBOX` column as a derived view from sandbox records.
- `noca sandbox info <sandbox>` shows `linked_vm` and `linked_vm_host` when a link exists.
- `noca sandbox unlink <sandbox>` removes the registry link, removes the linked VM tool-service endpoints from the OpenShell network policy, and restores `/app/config/config.toml` back to `base_host = "services-vm"`.
- Link and unlink aim to keep the local registries and in-sandbox config in sync. If the config rewrite fails, NOCA rolls back the registry change instead of leaving partial local state behind.

### Linking Example

```bash
noca vm create
noca sandbox create

# If you skipped or declined the prompt:
noca sandbox link <sandbox-name> <vm-name>

noca sandbox info <sandbox-name>
noca task start <sandbox-name> --task-id demo-task --query "open settings"
noca sandbox unlink <sandbox-name>
```

This means task queueing, if introduced later, should be target-local: queue work inside the same sandbox or VM lane, while allowing unrelated work to proceed concurrently on different targets.

## Configuration

NOCA CLI stores local configuration in `~/.noca/`:

```text
~/.noca/
├── config.yaml          # Credentials and settings
├── credentials.json     # VM credential records or protected-store references, depending on platform
├── guardrails/          # Managed safety-service config, policy, and optional private API key
├── sandboxes.yaml       # Local sandbox registry (IDs, states, active task metadata, linked VM metadata)
├── vms.yaml             # Non-secret VM metadata and Multipass details
├── router.yaml          # Model-router routes, providers, listener, and Guardrails check state
├── router.pid           # PID file for daemonized router process
└── router.log           # Router request log (JSON lines)
```

The CLI stores active-task metadata in `sandboxes.yaml`. Persisted task state and logs are maintained by the harness inside the sandbox under the recorded `active_task_runs_dir`; no external task database is part of the CLI architecture.

On Linux, saved VM credentials use protected-store references backed by Secret Service or an explicitly configured systemd backend. Other platforms retain their platform-specific persistence. The CLI restricts `~/.noca/` to mode `0700` and credential metadata, registry, temporary, and lock files to mode `0600` on POSIX systems. See [credential storage](../credential-storage.md) for backend configuration, runtime delivery, and recovery.

For the VM subsystem, `noca vm create` and BYOVM `noca vm add` deploy NOCA services from the packaged service archives cached under `~/.noca/cache/services/`. Set `noca_services_version` to pin a default package version, or pass `--service-tag v0.0.6` on either command to override it for one invocation. When unset or set to `latest`, the CLI resolves the newest compatible published GitHub service release that contains both the target archive and its signed manifest. Prereleases are eligible; pin a version for reproducible deployments.

Service packages require an Ed25519-signed `<archive-name>.manifest.json` sidecar. The CLI embeds the trusted [service signing public key](../../security/service-package-signing-public.pub); it does not download a trust key with the archive. The CLI verifies the signature, archive SHA-256 and size, requested filename, version, platform, architecture, and media type before adding a package to the cache. It also checks the signed build metadata. The installer verifies the cached archive again before uploading or executing it. Verification uses Go's standard library; Python, OpenSSL, and Cosign are not required for service packages.

GitHub Releases and S3 must both contain the archive and its manifest. Missing or invalid signatures stop deployment; unsigned releases are not supported. Cache entries without valid manifests are removed and downloaded again as signed pairs. No flag disables verification. This check covers new package installations, not an attestation of binaries already installed in a VM or a previously provisioned `noca-vm-base`; reprovision those targets from a signed package to establish that baseline.

Controller packages come from [NVIDIA/NOCA GitHub Releases](https://github.com/NVIDIA/NOCA/releases). Releases can use `services-v<version>` or CLI `v<version>` tags; assets are named `noca-controllers-<platform>-v<version>.tar.gz` (Linux/macOS) or `.zip` (Windows), plus the matching `.manifest.json`. Both `--service-tag 0.0.66-dev-v29` and `--service-tag v0.0.66-dev-v29` try `services-v0.0.66-dev-v29` first, then `v0.0.66-dev-v29` if the first tag returns HTTP 404. Explicit versions with valid cached pairs skip GitHub entirely.

Public requests start anonymously. A GitHub `401`, `403`, or `404` triggers one retry with `GH_TOKEN`, then `GITHUB_TOKEN`, or the active `gh auth` credential. For private releases, run `gh auth login --hostname github.com` or supply a token through the environment. GitHub CLI lookup uses known installation paths, not the inherited `PATH`. Tokens are sent only to HTTPS `api.github.com` or `github.com` on the default HTTPS port and are removed on redirects to other destinations. Asset API downloads use `Accept: application/octet-stream`. Any advertised GitHub SHA-256 digest is checked in addition to the mandatory signed-manifest verification.

The default release API is `https://api.github.com/repos/NVIDIA/NOCA/releases`. Override it with `service_release_api_url` in the config file or `SERVICE_RELEASE_API_URL` in the environment. GitHub credentials are not forwarded to a custom API host. Sandbox registry authentication is configured separately.

The native agent image comes from the GitHub Container Registry (`ghcr.io`); the optional Codex image uses the locally built `noca-codex:local` tag with a default pull policy of `never`. If `NOCA_REGISTRY_USERNAME` and `NOCA_REGISTRY_TOKEN` are set, `noca sandbox create` logs Docker into `ghcr.io` with them through a temporary `DOCKER_CONFIG` when a pull is required; otherwise it uses the operator's existing Docker credentials (for example after `docker login ghcr.io`). While the package is private, set `NOCA_REGISTRY_USERNAME` to your GitHub username and `NOCA_REGISTRY_TOKEN` to a token with `read:packages`, or log Docker in yourself, for example with `gh auth token | docker login ghcr.io -u <github-user> --password-stdin` (the `gh` login needs the `read:packages` scope: `gh auth refresh -s read:packages`). The configured credentials are sent only to `ghcr.io`; custom registries selected with `--agent-image` always use the operator's Docker credentials. By default `noca sandbox create` uses `ghcr.io/nvidia/noca:latest`; pass `--base-tag v0.0.1` to use `ghcr.io/nvidia/noca:v0.0.1` instead. An omitted `--pull-policy` refreshes `:latest` from the registry on every creation and reuses a locally cached versioned tag or digest. Set `--pull-policy always` to force a refresh, `--pull-policy missing` to pull only on a cache miss, or `--pull-policy never` to require the selected image to exist locally without pulling it. Configured registry tokens are passed to Docker on stdin and are not written to the normal Docker config; pulled image layers remain in the local Docker daemon cache.

For a deterministic deployment or rollback, create a replacement sandbox with a previously validated version tag, for example `--base-tag v0.0.1 --pull-policy missing`. Use `--pull-policy never` only after verifying that exact image is already cached. Existing sandboxes are not rewritten when defaults change; switching an agent image requires creating a replacement sandbox. Rebuild `noca-codex:local` and create a replacement sandbox to use updated Codex contents.

On AWS EC2, set `AWS_ENV=1`. For default `noca sandbox create`, AWS mode skips registry login and image pulling, and uses the pre-pulled local image `noca-agent:latest`, including for `--lite`. Codex mode uses `noca-codex:local` too. An explicit `--agent-image` uses the selected registry and normal pull policy. For `noca vm create` and `noca vm add`, it downloads the pinned services archive and its `.manifest.json` sidecar from the S3 location you configure with `aws s3 cp`, using the EC2 instance profile instead of GitHub credentials. The AWS CLI must be installed and the instance role must allow `s3:GetObject` on both files. Copy the original signed manifest to S3 without changing it or renaming the archive. AWS S3 mode requires an explicit services version because the bucket has no latest-version index, and it has no default bucket: set `NOCA_SERVICE_PACKAGE_S3_BASE_URI` (or `service_package_s3_base_uri` in the config file) to an `s3://` URI; the existing `SERVICE_PACKAGE_S3_BASE_URI` and config-file setting remain supported. `AWS_ENV=0`, an unset variable, and all other values select GitHub for VM packages. Sandbox registry behavior is unchanged.

Example `~/.noca/config.yaml`:

```yaml
noca_services_version: "<optional-service-package-version>"
service_release_api_url: https://api.github.com/repos/NVIDIA/NOCA/releases
service_package_s3_base_uri: s3://<your-bucket>/<prefix>
```

Equivalent environment override:

```bash
export NOCA_SERVICES_VERSION=<optional-service-package-version>
export SERVICE_RELEASE_API_URL=https://api.github.com/repos/NVIDIA/NOCA/releases
# AWS EC2 only:
export AWS_ENV=1
export NOCA_SERVICE_PACKAGE_S3_BASE_URI=s3://<your-bucket>/<prefix>
```

For a package you have uploaded to that location:

```bash
AWS_ENV=1 noca vm create --service-tag <version>
```

CLI archives and checksums are published by the GitHub Actions release workflow; see [Release packaging](#release-packaging).

`noca vm create` uses a reusable stopped Multipass instance named `noca-vm-base`. If that base exists and is stopped, the CLI clones it with `multipass clone noca-vm-base --name <generated-name>` and starts the clone. If the base does not exist, the CLI launches and fully provisions `noca-vm-base`, deploys the NOCA services package under the persistent `/opt/noca/services/<version>` directory, stops the completed base, then clones and starts the generated user-facing VM. The base is never added to the NOCA VM registry. A base in any state other than stopped is rejected so it cannot be cloned inconsistently. Successful creation reports separate `[PERF]` measurements for base creation, the `multipass clone` operation, and starting the cloned VM; a reused base reports a base-creation duration of `0s`.

Every clone receives newly generated SSH, VNC, and service-auth credentials before it is saved. Because the Linux service processes stop with the base, the CLI restarts them and verifies their authenticated health on the final clone. An incomplete newly launched base is removed if provisioning fails. Once the base has been successfully provisioned and stopped, it is preserved if the final clone or start operation fails so a later `vm create` can retry without reprovisioning.

The generated VM is saved with its SSH/VNC credentials, and the CLI starts a detached localhost noVNC tunnel. The printed `View desktop` URL uses `127.0.0.1:<port>/vnc.html` so macOS hosts do not need direct browser routing to the Multipass guest IP.

Use `noca vm credentials <name>` to inspect the saved access details. For Multipass VMs, the `NOVNC_TUNNEL` row shows the command that restarts the tunnel if the helper process exits:

```bash
noca vm credentials <vm-name>
noca vm tunnel <vm-name> --local-port <port>
```

`noca vm tunnel` uses the stored SSH password to forward local noVNC traffic to port `6080` inside the VM. The command stays in the foreground when run manually; `vm create` starts it detached after selecting a free localhost port.

`noca vm add` has interactive and non-interactive modes. With no `vm add` flags, it prompts for the VM kind (`multipass` or `byovm`), display name, SSH host/IP, port, username, password, and, for Multipass entries, the instance name to resolve.

If you pass any `vm add` flag, the command switches to non-interactive mode and never prompts. In that mode, provide `--name`, `--user`, and `--password-stdin`; provide `--host` for BYOVM targets or `--instance` for Multipass targets. `--kind` defaults to `byovm`, `--port` defaults to `22`, and `--os` defaults to `ubuntu-24.04`.

BYOVM example:

```bash
printf 'secret\n' | noca vm add \
  --kind byovm \
  --name test-nonin \
  --host 192.0.2.10 \
  --user ubuntu \
  --password-stdin
```

Multipass example:

```bash
printf 'secret\n' | noca vm add \
  --kind multipass \
  --name local-existing \
  --instance existing-vm \
  --user ubuntu \
  --password-stdin
```

`--password-stdin` is the documented password path for non-interactive `vm add` because the password does not appear in argv, process listings, or wrapper command strings. For safer automation, pipe the value from a secret manager instead of typing the secret directly into shell history.

After `noca vm create` or `noca vm add`, the CLI prints a ready-to-copy `noca sandbox link <sandbox-name> <vm-name>` hint. That link controls the sticky `services.base_host` rewrite inside the sandbox.

A VM can be linked to only one sandbox at a time. If it is already in use, unlink the current sandbox before reusing that VM. This prevents 2 harnesses from acting on a machine at the same time.

For dashboard-capable VMs, NOCA provisions a per-VM VNC password and stores it in `~/.noca/credentials.json`. The raw VNC service listens on the VM network interface. Multipass noVNC browser access is intended to go through the localhost tunnel; BYOVM noVNC access may use the VM-hosted URL directly when the network permits it.
## Requirements

- Docker Engine, Docker Desktop, or Colima with a reachable absolute Unix `DOCKER_HOST`
- Network access to the pinned NVIDIA OpenShell `v0.1.4` release when no exact local installation is reusable
- Network access to sandbox environments
- SSH access to target VMs (BYOVM mode only)

## Development

### Build from source

```bash
git clone https://github.com/NVIDIA/NOCA.git
cd NOCA
go build -o noca .
```

### Run tests

Use Go `1.26.12` to match CI.

```bash
go test ./...
go run golang.org/x/vuln/cmd/govulncheck@v1.8.0 ./...
```

### Agent development

The Python agent lives in [`agent/`](../../agent/). Use Python 3.12 and uv 0.12.7 in
its separate environment:

```bash
cd agent
uv sync --locked --extra test
uv run --frozen --extra test noca-agent --help
uv run --frozen --extra test python -m unittest discover -s tests -v
uv build --wheel
```

From the repository root, build its container with
`docker build -f agent/Dockerfile -t noca-agent:dev agent`.
See the [agent README](../../agent/README.md) for installation and a first run, and the [agent documentation](../../agent/docs/README.md) for configuration, architecture and feature guides.

### Services development

The target services live in [`controllers/`](../../controllers/) with their own Python
requirements, locked test environment, tests, and native build scripts. Run
commands from that directory. See the [controllers README](../../controllers/README.md) and
[controller development guide](../../controllers/docs/development.md) for source setup,
contract checks, GitHub CI, and signed package release requirements.

### CI

[GitHub Actions CI](../../.github/workflows/ci.yml) runs on pushes to `main`, pull requests, and manual dispatch. It uses Go `1.26.12` for tests, vet, build, vulnerability checks, lint, and a cognitive-complexity limit of 15. The Node.js 22 documentation job runs a clean install, audit, and Fern configuration, MDX, and strict link checks; it does not deploy the site.

[Agent CI](../../.github/workflows/ci-agent.yml) checks agent changes independently.
It runs source and installed-wheel tests, plus native Linux AMD64 and ARM64
container checks. The workflow builds test images without publishing them.

Run the Go checks locally:

```bash
go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.11.3
go install github.com/uudashr/gocognit/cmd/gocognit@v1.2.1
export PATH="$(go env GOPATH)/bin:$PATH"
golangci-lint run
gocognit -test -over 15 $(git ls-files --cached --others --exclude-standard '*.go')
go test ./...
go vet ./...
go build ./...
go run golang.org/x/vuln/cmd/govulncheck@v1.8.0 ./...
```

For statement coverage:

```bash
mkdir -p test-results
go test -covermode=atomic -coverprofile=test-results/coverage.out ./...
go tool cover -func=test-results/coverage.out
```

Run the Fern docs checks in `hosted_docs` with Node.js 22 or newer: `npm ci`, `npm run audit:ci`, and `npm run build`. These validate dependencies, configuration, MDX, and links without publishing.

To preview locally, install pnpm on your PATH, run `npm start` in `hosted_docs`, and open `http://localhost:3000/noca`. Press Ctrl+C to stop the server. See [the Fern setup guide](../../hosted_docs/README.md) for shared NVIDIA theme access and hosting.

### Release packaging

Publishing a GitHub Release with a stable `vX.Y.Z` or development `vX.Y.Z-dev-vN` tag starts the [release workflow](../../.github/workflows/release.yml). A tag push alone does not start it. Self-hosted Linux runners build Linux archives for x86-64 and ARM64. A self-hosted macOS ARM64 runner builds both macOS archives and checks that the ARM64 CLI starts. The publishing job runs on Ubuntu and uploads four `noca_<version>_<os>_<arch>.tar.gz` archives and `checksums.txt`. Each archive includes legal notices, dependency inventories, and third-party licenses. Intermediate artifacts are retained for seven days.

The workflow also publishes `install.sh`, `install-agent-skill.sh`, and `noca-cli.tar.gz`, with checksums for every asset. The installers use GitHub release downloads. `NOCA_INSTALL_VERSION` and `NOCA_AGENT_SKILL_VERSION` accept a CLI version with or without a leading `v`; pin these when the repository's latest release is a service or agent release. `NOCA_INSTALL_BASE_URL` and `NOCA_AGENT_SKILL_BASE_URL` select a repository-style base URL whose release paths match GitHub. Private releases require an authenticated download outside these public installer scripts. Documentation uses Fern validation, preview, staging, and production workflows. See [the hosted-docs guide](../../hosted_docs/README.md#fern-automation) for Fern credentials, triggers, and production environment setup.

The release workflow also builds controller packages for Linux AMD64, Linux ARM64,
Windows AMD64, and macOS ARM64. Controller-only releases use `services-v<version>`.
Publication waits for all required builds, signs and verifies the four controller
manifests, and uploads the archive/manifest pairs plus `controller-checksums.txt`.
Configure `SERVICE_PACKAGE_SIGNING_KEY` as a repository Actions secret with the
existing Ed25519 private PEM key that matches the checked-in public key.

CLI releases also build and test native Linux AMD64 and ARM64 agent images,
then publish a signed multi-platform image as `ghcr.io/nvidia/noca:<release-tag>`.
The latest stable GitHub Release also updates `latest`; development tags and
GitHub prereleases do not. CLI asset publication waits for signed image publication.
The release includes `agent-image.json` with the image and platform digests.
Configure `COSIGN_PRIVATE_KEY` and `COSIGN_PASSWORD` using the existing key that
matches `security/cosign.pub`. GHCR uses the workflow's `GITHUB_TOKEN` with package
write access. See [image publication setup](../../agent/docs/container-publishing.md#github-release-publication).

For an unsigned review build, run [Build controller packages](../../.github/workflows/build-controllers.yml)
with `all`, `linux-amd64`, `linux-arm64`, `windows`, or `macos-arm64`:

```sh
gh workflow run build-controllers.yml --ref main -f platform=all
```

For an on-demand PR build before merge, add the `build-controllers` label to a PR
from a branch in this repository. The
[PR build workflow](../../.github/workflows/build-controllers-pr.yml) builds all four
platforms against the PR merge commit and rebuilds on new commits while the label
is present. It uploads unsigned review packages without using release signing
secrets. See [build workflow details](../../controllers/docs/development.md#ci-workflows).

The macOS job uses the self-hosted ARM64 runner. Build archives and security
evidence are retained as workflow artifacts for seven days. See the
[controller build and release details](../../controllers/docs/development.md#archives-and-publication).

## Local machine services

Register the current machine without SSH on macOS, Linux, or Windows:

```bash
noca vm add local --name local --service-tag <tag>
noca vm services status local
noca vm services stop local
noca vm services start local
noca vm services restart local
noca vm test local
noca sandbox link <sandbox> local
```

`--name` defaults to `local`. The CLI automatically detects the IPv4 address
selected by the host network route. If routing is unavailable, it uses a sole
active non-loopback IPv4 address; ambiguous or missing addresses require
`--host`. Use that override for VPNs, multiple networks, or an address specifically
reachable from your sandbox. Detection cannot guarantee sandbox reachability.
`--host` only sets the advertised service address. Local registration uses the
same package cache/download, TLS/auth provisioning, VM registry, and lifecycle
commands as remote targets. It executes installation and lifecycle commands
directly, with no SSH server, username, or password required. One local entry is
allowed per registry because the services share ports 8000–8002. Concurrent local
registrations are rejected until the first finishes. `vm test local` exits
unsuccessfully unless all services are running and ready; a `degraded` state
(for example, missing macOS permissions) fails this health check. Stop any
independently launched services first. Omit `--service-tag` to use configured
version selection, including the usual `latest` lookup.

Linux uses the existing host setup and `/opt/noca/services` package layout;
non-root desktop users need sudo authorization (`sudo -v` before installation,
or suitable passwordless sudo). Windows uses the existing Windows package and
scheduled-task launcher with its normal desktop-session requirements. Windows
ARM64 uses the existing x64 package through Windows emulation; native ARM64
Windows binaries are not introduced by this change.

### macOS packages and permissions

Mac targets use native `macos-arm64` or `macos-x86_64` packages. ARM64/aarch64
names describe the same CPU family, but Linux packages cannot run on macOS.
Build native Mac artifacts with the services repo's `scripts/build_executables.sh`
and `scripts/package_macos.sh`. The controller build workflow runs these checks
on the native macOS ARM64 runner before the release workflow signs the package manifest.
For an unpublished build, copy
`noca-controllers-macos-arm64-v0.0.0-dev-macos.tar.gz` into
`~/.noca/cache/services/` and use `--service-tag v0.0.0-dev-macos`.
An explicit cached tag avoids remote version lookup, but the cache must also contain its valid signed `.manifest.json` sidecar. Unsigned local builds are not accepted.

Services install under `~/.noca/services/<version>` and run as the logged-in
desktop user's `launchd` jobs in `gui/<uid>`, without login/boot persistence.
Chrome/Chromium and an unlocked Aqua session are required. The CLI prints a
permission notice: grant **Screen Recording** and **Accessibility** in System
Settings → Privacy & Security to the installed `computer-interaction-service`,
then run `noca vm services restart <name>`. Rebuilding or moving the executable
may require new grants. Live HTTPS with unavailable desktop access is reported
as `degraded`, allowing browser/terminal work and permission correction.

Remote Macs also support the existing BYOVM command with `--kind byovm`, SSH
credentials and Remote Login enabled for the desktop user. Both local and remote
Mac lifecycle operations share the same lock and ownership checks. After a
forced kill, inspect `~/.noca/services/.lifecycle-lock` before removing a
confirmed stale directory and retrying.

## Tech Stack

- **Go** with [Cobra](https://github.com/spf13/cobra) for CLI framework
- **[Bubbletea](https://github.com/charmbracelet/bubbletea)** for interactive TUI components
- **[NVIDIA OpenShell](https://github.com/NVIDIA/OpenShell)** for sandbox management
- **stdio-attached subprocess** for bridge communication (no WebSocket)
- **GitHub Actions** for CI and cross-platform release builds

## License

Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.

NVIDIA-authored project code is licensed under the Apache License 2.0; see [LICENSE](../../LICENSE). Third-party components retain their own license terms.

| Source or collection | Component | License terms | License and notice files |
| --- | --- | --- | --- |
| [`agent/`](../../agent/) | NOCA Python agent source | Apache-2.0 for NVIDIA-authored code; dependencies retain their own terms | [`agent/LICENSE`](../../agent/LICENSE), [`agent/NOTICE`](../../agent/NOTICE), and [agent dependency scope](../../THIRD_PARTY_NOTICES.md#agent-source) |
| [`controllers/`](../../controllers/) | NOCA computer, browser, and terminal controller source | Apache-2.0 for NVIDIA-authored code; dependencies retain their own terms | [`controllers/LICENSE`](../../controllers/LICENSE), [`controllers/NOTICE`](../../controllers/NOTICE), and [service notice scope](../../controllers/THIRD_PARTY_NOTICES.md) |
| [`internal/vmdashboard/assets/vendor/novnc/`](../../internal/vmdashboard/assets/vendor/novnc) | noVNC 1.6.0 and incorporated DES code | MPL-2.0, BSD-2-Clause, and BSD-3-Clause | [`LICENSE.txt`](../../internal/vmdashboard/assets/vendor/novnc/LICENSE.txt), [`LICENSE.MPL-2.0`](../../internal/vmdashboard/assets/vendor/novnc/docs/LICENSE.MPL-2.0), [`LICENSE.BSD-2-Clause`](../../internal/vmdashboard/assets/vendor/novnc/docs/LICENSE.BSD-2-Clause), [`LICENSE.BSD-3-Clause`](../../internal/vmdashboard/assets/vendor/novnc/docs/LICENSE.BSD-3-Clause), and retained copies under [`third_party/licenses/vendor/noVNC/`](../../third_party/licenses/vendor/noVNC) |
| [`internal/vmdashboard/assets/vendor/novnc/lib/vendor/pako/`](../../internal/vmdashboard/assets/vendor/novnc/lib/vendor/pako) | pako | MIT | [`internal/vmdashboard/assets/vendor/novnc/lib/vendor/pako/LICENSE`](../../internal/vmdashboard/assets/vendor/novnc/lib/vendor/pako/LICENSE) and retained copy [`third_party/licenses/vendor/noVNC/LICENSE.pako-MIT`](../../third_party/licenses/vendor/noVNC/LICENSE.pako-MIT) |
| Generated noVNC bundle | Babel helpers | MIT | [`internal/vmdashboard/assets/vendor/novnc/licenses/babel/LICENSE`](../../internal/vmdashboard/assets/vendor/novnc/licenses/babel/LICENSE) and retained copy [`third_party/licenses/vendor/babel/LICENSE`](../../third_party/licenses/vendor/babel/LICENSE) |
| Generated noVNC bundle | regenerator-runtime | MIT | [`internal/vmdashboard/assets/vendor/novnc/licenses/regenerator-runtime/LICENSE`](../../internal/vmdashboard/assets/vendor/novnc/licenses/regenerator-runtime/LICENSE) and retained copy [`third_party/licenses/vendor/regenerator-runtime/LICENSE`](../../third_party/licenses/vendor/regenerator-runtime/LICENSE) |
| [`third_party/licenses/go-stdlib/go1.26.12/`](../../third_party/licenses/go-stdlib/go1.26.12) | Go 1.26.12 runtime and standard library | BSD-3-Clause and additional permissive notices | [`LICENSE`](../../third_party/licenses/go-stdlib/go1.26.12/LICENSE), [`PATENTS`](../../third_party/licenses/go-stdlib/go1.26.12/PATENTS), and [`THIRD_PARTY_NOTICES`](../../third_party/licenses/go-stdlib/go1.26.12/THIRD_PARTY_NOTICES) |
| [`third_party/licenses/go/`](../../third_party/licenses/go) | Versioned Go modules listed in [`THIRD_PARTY_DEPENDENCIES.csv`](../../THIRD_PARTY_DEPENDENCIES.csv) | Per component: MIT, BSD-2-Clause, BSD-3-Clause, or Apache-2.0 | Retained `LICENSE`, `LICENSE.txt`, `NOTICE`, `PATENTS`, and license-declaration `README.md` files in the versioned module directories |
| [`third_party/licenses/npm/`](../../third_party/licenses/npm) | `eval`, `format`, `khroma`, `require-like`, minimatch, and its matcher and brace-expansion dependencies | MIT and BlueOak-1.0.0, per component | Retained upstream license files or README declarations in each versioned package directory |
| [Shared package licenses](../../third_party/licenses/README.md) | Python, Rust, native, and Ubuntu package notices used by the controllers and agent image | Per-component terms, including GPL/LGPL, runtime exceptions, and Microsoft runtime terms | [Combined summary](../../third_party/licenses/SUMMARY.csv), retained notices grouped by package/version, and source provenance |
| [Artifact inventories](../../third_party/inventories/README.md) | Inspected controller archives and Ubuntu 24.04 agent image additions | Component and platform scope is recorded for each artifact | Archive/image identities, original source and member paths, source-delivery records, and open review items |

See [THIRD_PARTY_NOTICES.md](../../THIRD_PARTY_NOTICES.md) for attribution and distribution scope, [third_party/licenses/README.md](../../third_party/licenses/README.md) for the retained-license index, and [THIRD_PARTY_NPM_DEPENDENCIES.csv](../../THIRD_PARTY_NPM_DEPENDENCIES.csv) for the complete documentation dependency inventory. Public-release preparation is tracked in [OPEN_SOURCE_CHECKLIST.md](../../OPEN_SOURCE_CHECKLIST.md).

### Upload files and skills

```bash
noca sandbox upload my-sandbox ./input.csv /app/workspace/input.csv
noca sandbox upload my-sandbox ./documents
noca sandbox skill upload my-sandbox ./skills/report-review
```

File uploads use OpenShell's working-directory default when no destination is given.
Use a trailing slash when specifying a destination directory for a file.
Directory uploads preserve the source basename. Uploads reject existing destination
files, directories, and symlinks before transfer; choose a new destination to avoid collisions. Use `--no-git-ignore` to
include ignored files. Transfers target the agent sandbox, not the linked desktop VM.

Skill uploads require a directory containing `SKILL.md` with YAML `name` and
`description`; the name must match the directory. Scripts, references, assets, and
ignored files are included. Symlinks and special files are rejected for skill bundles.
The name `noca-runtime` is reserved for the built-in Codex skill and cannot be uploaded.
Codex skills go to the writable `/app/.codex-home/skills/<name>` directory. Start a new Codex task to load uploaded skills.
Native skills go to the installed `noca_agent.skill_library.SKILLS_DIR`, discovered
inside the sandbox, or the package-adjacent `skills/` folder when no loader exists.
New CLI-built native images preserve bundled skills and link that
adjacent directory to writable `/app/skills`; only this directory is made writable,
not the installed Python package. Older sandboxes without a writable adjacent skills directory must be recreated
using the updated CLI. Images without a skill loader can receive skill bundles in
the adjacent directory, but cannot discover or use them until the agent supports skills.

Native skills also validate optional `kind` (`planning` or `execution`) and `profiles`
(`computer_use`, `browser_use`, `terminal_use`). Start a new native task after uploading:
running processes cache their skill catalog. Start a new Codex task to load its uploaded skills. Lite sandboxes support file uploads
but not skill uploads. Both commands support global `--output json`.

See [OpenShell file transfers](https://docs.nvidia.com/openshell/how-it-works/sandboxes/overview#transfer-files)
and [Codex skill discovery](https://learn.chatgpt.com/docs/build-skills).

For agent-controlled file and folder transfers between a native sandbox and its
linked VM, linking starts the relay automatically; follow the
[VM transfer guide](../vm-transfer.md). SSH credentials stay on the CLI host;
replacing an existing destination requires explicit approval.

## External materials

NOTICE AND DISCLAIMER: This software automatically retrieves, accesses or interacts with external materials.  Those retrieved materials are not distributed with this software and are governed solely by separate terms, conditions and licenses.  You are solely responsible for finding, reviewing and complying with all applicable terms, conditions, and licenses, and for verifying the security, integrity and suitability of any retrieved materials for your specific use case. This software is provided "AS IS", without warranty of any kind. The author makes no representations or warranties regarding any retrieved materials, and assumes no liability for any losses, damages, liabilities or legal consequences from your use or inability to use this software or any retrieved materials. Use this software and the retrieved materials at your own risk.

Automatic NVIDIA retrievals include [OpenShell releases](https://github.com/NVIDIA/OpenShell/releases),
[NOCA agent images](https://github.com/NVIDIA/NOCA/pkgs/container/noca),
and [NOCA services release archives](https://github.com/NVIDIA/NOCA/releases).
The agent image build uses `nvcr.io/nvidia/base/ubuntu:24.04` from NVIDIA's registry.
Configured model providers, MCP servers, and remote services retain their own
terms. See [agent container publishing evidence](../../agent/docs/container-publishing.md)
for the image's base, source delivery, and attribution locations.
