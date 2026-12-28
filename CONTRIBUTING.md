# Contributing

Bugs and ideas are welcome as an [issue](https://github.com/vbrhino/ploceus/issues). For anything larger than a fix, open one before you write code.

## Build and test

```bash
./local/up.sh        # local cluster; run it again to roll out your change
PLOCEUS_STAND_IN=1 ./local/up.sh   # for test/e2e.sh: sign-in through a stand-in that checks nobody
go test ./...
./test/e2e.sh        # over twenty minutes, in namespaces of its own
./test/e2e.sh apps   # one part of it; --parts lists them
./test/speed.sh      # deploy and wake within their limits; on a quiet machine
./test/load.sh       # fifty environments wake at once; a few minutes, by hand
go test ./internal/api -update   # writes docs/api.md, after a change of the API
```

A pull request runs the same checks, except `test/load.sh`. The end-to-end ones run on the oldest and newest supported Kubernetes, every part in a job with a cluster of its own, so they take about a quarter of an hour. `test/upgrade.sh` comes on top: an upgrade from the version before. That script is for CI; it refuses when there is a local cluster.

`test/e2e.sh` signs in through the stand-in and replaces the sign-in of the cluster, so it runs only on a cluster that has the stand-in. A run of `local/up.sh` without `PLOCEUS_STAND_IN=1` removes it: give the variable at every run on a cluster for tests.

A commit of `main` that passed all of it in its pull request into `main` isn't checked again in a cluster; the run names the one that proved it.

A new group of checks is a row in the table of `test/e2e.sh`, with its part and its number of checks. A new part also goes into the matrix of `.github/workflows/test.yaml`.

The versions and digests of k3s in `.github/workflows/test.yaml` are raised by hand. The oldest one goes up when Kubernetes, External Secrets or our code needs it.

## What we look for

- **A test that fails without your change.** Behaviour in the cluster gets a check in `test/e2e.sh`: a mocked `kubectl` hides mistakes.
- **No new permission without a reason.** Say in the pull request what the controller or a developer may do extra, and why.
- **Never two versions, never lost data.** When in doubt the code leaves an environment alone.
- **Few words.** Comments say what isn't obvious.

## Release

`.github/workflows/release.yaml` builds on every pull request and on `main`. It publishes only while releases are switched on.

Once, in the settings of the repository, in this order:

1. Environments: new environment `release`, with a required reviewer (*Prevent self-review* off if you approve your own tags), deployment limited to tags `v*`. A run creates a missing environment **without** protection, so this comes first.
2. Rules: a tag ruleset on `v*`: only admins create, nobody updates or deletes. Advised.
3. Variables of Actions: `RELEASES` = `on`. Without it a tag is built and nothing is published.
4. After the first run: check that the package `ploceus` is public. A public package can't be made private again.

Each release:

1. Bump the Go version in the workflow and BuildKit in `.github/release.sh` and `platform/chart/templates/builder.yaml` if there is a patch.
2. On a commit of `main`: `git tag -a <tag> -m <tag> && git push origin <tag>`. A tag is `v0.x.y` or `v1.x.y`, with an optional `-suffix` for a candidate. Once it is pushed, the binaries can be downloaded from the run for a day, also without approval.
3. Read the run, then approve it. The image and the attestations are public from here, the attestations for good.
4. Check the draft release, then publish it.

## Where things are

[Architecture](docs/architecture.md) says which file does what, and the rules the code follows. [Review guidelines](docs/review.md) say what a reviewer looks for, a person or an AI.

By contributing you agree that your work falls under the [Apache License 2.0](LICENSE).
