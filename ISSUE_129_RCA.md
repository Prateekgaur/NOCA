# Issue #129 — `noca gateway start` silently changes the user's default OpenShell gateway

## Bug

`noca gateway start` runs `openshell gateway select` on its own managed gateway as a side effect of registration. That call rewrites the user's active gateway in their standalone OpenShell CLI on every start (including when the gateway was already running).

If the user already had another gateway selected with their own OpenShell CLI, plain `openshell` commands then route to NOCA's gateway. After `noca gateway stop`, those commands fail with `Unknown gateway 'noca-<suffix>'`.

The command output never mentions that the user's active gateway was changed, and there is no documented way to undo it from inside `noca`.

## Root Cause

In `cmd/gateway_managed.go`, `ensureRegistration` is the single helper used by both `startManagedGateway` (the `gateway start` path) and `selectManagedGateway` (the `gateway select` path). Its tail was:

```go
m.RegistrationCreated = true
if err := saveGatewayManifest(*m); err != nil {
    return err
}
_, err = rt.Run(ctx, "gateway", "select", m.Name)
return err
```

That last line is unconditional. Every successful registration — including the one triggered by `noca gateway start` — ends with `openshell gateway select <managed-name>`, which mutates the user's active OpenShell registration.

`docs/cli-protocol-spec.md` already states that status, info, stop and sandbox operations bind to the managed manifest rather than the user's active registration. The `gateway select` call is therefore not needed for `gateway start` to work; it was only being run because both code paths shared the same helper.

## Fix

1. Remove the `gateway select` invocation from `ensureRegistration`. It is no longer the right place for it — the helper is shared by start and select, and only the explicit select command should mutate the user's active registration.
2. Move the `gateway select` call into `selectManagedGateway`, immediately after `ensureRegistration` returns. The explicit `noca gateway select <name>` path still changes the active gateway, exactly as before.
3. Update the two existing start-path tests that asserted `gateway select` was issued during start, and add a regression assertion that `gateway start` never issues `gateway select`.

## Why This Is Safe

- `noca gateway start` continues to register the managed gateway with OpenShell on first run (`gateway add ... --local --name ...`), so subsequent `noca` commands still find it.
- `noca gateway status`, `info`, `stop`, `destroy`, and sandbox operations already pass `--gateway <name> --gateway-endpoint <endpoint>` explicitly (see `readGatewayStatus`, `runGatewayStop`, `prepareGatewayDestroy`, `listAllLiveSandboxes`). They do not depend on the active registration.
- The user's separate OpenShell CLI is left exactly as they configured it. If they want NOCA's gateway to be their active one, they can run `noca gateway select noca-<suffix>` (or `openshell gateway select noca-<suffix>`) themselves.

## Files Changed

- `cmd/gateway_managed.go` — removed `gateway select` from `ensureRegistration`; added it to `selectManagedGateway`.
- `cmd/gateway_current_test.go` — updated `TestGatewayStartIgnoresExternalRegistrationsAndCreatesManagedGateway` and `TestGatewayStartReusesOnlyManagedManifest` to reflect the new behavior and to assert that `gateway start` never issues `gateway select`.

## Reproduction (Before Fix)

1. With another OpenShell gateway registered: `openshell gateway select <other>`
2. `noca gateway start`
3. `cat ~/.config/openshell/active_gateway` now shows `noca-<suffix>`
4. `noca gateway stop`, then `openshell sandbox list` fails with `Unknown gateway`

## Verification (After Fix)

1. With another OpenShell gateway registered: `openshell gateway select <other>`
2. `noca gateway start` — succeeds; `~/.config/openshell/active_gateway` is unchanged
3. `noca gateway status` — still reports the managed gateway (uses `--gateway`/`--gateway-endpoint` binding)
4. `noca gateway stop` — still stops the managed gateway (uses `--gateway`/`--gateway-endpoint` binding)
5. `noca gateway select noca-<suffix>` — explicitly changes the active gateway, as documented

## Impact Analysis

- Behavior change: `noca gateway start` no longer mutates the user's active OpenShell registration. This is the documented fix.
- No new dependencies, no schema changes, no CLI flag changes, no manifest format changes.
- All other `noca gateway` subcommands (`status`, `info`, `stop`, `destroy`, `select`, sandbox operations) already use the manifest binding and are unaffected.
- The `gateway select` subcommand behavior is preserved — it still issues `openshell gateway select <managed-name>`.
