# Architecture

For who changes the code. [How it works](how-it-works.md) explains the behaviour.

## One program, several roles

`ploceus` is one binary. The first argument decides its role:

| Runs | Role | Files |
|---|---|---|
| On your machine | command line | `main.go`, `env.go`, `deploy.go`, `push.go`, `destroy.go`, `sleep.go` |
| | web UI, MCP server | `ui.go`, `ui/`, `mcp.go` |
| | connection to the cluster | `connect.go`, `spring.go`, `replace.go`, with the helper processes `guard.go` and `reaper.go` |
| In the cluster | waker | `wake.go`, `measure.go`, `lease.go` |
| | janitor | `expire.go`, `policy.go` |
| | webhook | `webhook.go` |
| | relay, one per replaced service | `relay.go` |

Read from a repository: `manifest.go`, `catalog.go`. The infra chart: `infra.go`, `shared.go`. Which infra a service waits for: `needs.go`. When is it ready: `ready.go`.

Shared by all of these: `internal/config` (settings), `internal/kube` (calling `kubectl`, what it reads, annotation keys, the state in ConfigMaps).

## Rules

1. **State lives in the cluster**, as annotations on the workload or in a ConfigMap of the environment. No database, and nothing on a laptop that somebody else needs.
2. **Everything can be repeated.** A command that was interrupted is run again and finishes the work.
3. **Read, decide, write.** A decision is a function without side effects: `planWake`, `planLeases`, `lifetime.next`, `mutate`. It gets the time as an argument, so a test can cover every case.
4. **Never overwrite somebody else's change.** A write carries the `resourceVersion` that the decision was based on. On a conflict, read and decide again.
5. **When in doubt, do nothing.** What can't be read never leads to sleeping or deleting.
6. **An order that someone can see halfway is part of the design.** The waker may look between any two writes.
7. **Kubernetes through `kubectl`.** It brings its own login and version rules, and every call can be repeated by hand.
8. **The least permissions.** They are in [platform/](../platform), and a test guards them.
9. **Few dependencies.** The standard library first. A new module needs a reason in the pull request.

## Tests

| | Proves |
|---|---|
| Unit tests | the decisions, with time and cluster as input |
| `test/e2e.sh` | the behaviour in a real cluster, one group per subject |
| `site/test.mjs` | the demo knows everything the UI asks |
