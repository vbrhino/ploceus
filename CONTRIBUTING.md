# Contributing

Bugs and ideas are welcome as an [issue](https://github.com/vbrhino/ploceus/issues). For anything larger than a fix, open one before you write code.

## Build and test

```bash
./local/up.sh        # local cluster; run it again to roll out your change
go test ./...
./test/e2e.sh        # about two minutes, in namespaces of its own
./test/speed.sh      # deploy and wake within their limits; on a quiet machine
go test ./internal/api -update   # writes docs/api.md, after a change of the API
```

A pull request runs the same checks.

## What we look for

- **A test that fails without your change.** Behaviour in the cluster gets a check in `test/e2e.sh`: a mocked `kubectl` hides mistakes.
- **No new permission without a reason.** Say in the pull request what the controller or a developer may do extra, and why.
- **Never two versions, never lost data.** When in doubt the code leaves an environment alone.
- **Few words.** Comments say what isn't obvious.

## Where things are

[Architecture](docs/architecture.md) says which file does what, and the rules the code follows. [Review guidelines](docs/review.md) say what a reviewer looks for, a person or an AI.

By contributing you agree that your work falls under the [Apache License 2.0](LICENSE).
