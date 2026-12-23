# Contributing

Bugs and ideas are welcome as an [issue](https://github.com/vbrhino/ploceus/issues). For anything larger than a fix, open one before you write code.

## Build and test

```bash
./local/up.sh        # local cluster; run it again to roll out your change
go test ./...
./test/e2e.sh        # about two minutes, in namespaces of its own
```

A pull request runs the same checks.

## What we look for

- **A test that fails without your change.** Behaviour in the cluster gets a check in `test/e2e.sh`: a mocked `kubectl` hides mistakes.
- **No new permission without a reason.** Say in the pull request what the controller or a developer may do extra, and why.
- **Never two versions, never lost data.** When in doubt the code leaves an environment alone.
- **Few words.** Comments say what isn't obvious.

## Where things are

| | |
|---|---|
| `deploy.go`, `infra.go`, `ready.go` | deploying a repository and the infra it needs |
| `wake.go`, `measure.go` | the wake queue and measured memory |
| `expire.go`, `sleep.go` | sleeping and deleting |
| `connect.go`, `push.go`, `spring.go` | working on your own machine |
| `replace.go`, `lease.go`, `guard.go`, `relay.go` | a local service in place of the one in the cluster |
| `ui.go`, `ui/` | the web UI, without a build step |
| `platform/` | what runs in the cluster, and its permissions |

By contributing you agree that your work falls under the [Apache License 2.0](LICENSE).
