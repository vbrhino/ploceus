# Ploceus

[![test](https://github.com/vbrhino/ploceus/actions/workflows/test.yaml/badge.svg?branch=main)](https://github.com/vbrhino/ploceus/actions/workflows/test.yaml)
[![CodeQL](https://github.com/vbrhino/ploceus/actions/workflows/codeql.yaml/badge.svg?branch=main)](https://github.com/vbrhino/ploceus/actions/workflows/codeql.yaml)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/vbrhino/ploceus/badge)](https://scorecard.dev/viewer/?uri=github.com/vbrhino/ploceus)
[![License](https://img.shields.io/github/license/vbrhino/ploceus)](LICENSE)

**Development environments on Kubernetes that don't bring your cluster down.**

Every developer gets environments of their own, with only the infra each repository asks for. They sleep when idle, and wake through a queue that only starts what a node has room for.

**[Try the demo in your browser](https://vbrhino.github.io/ploceus/demo/)** · [Guide](docs/guide.md) · [How it works](docs/how-it-works.md) · [Roadmap](ROADMAP.md)

[![The Ploceus UI](site/ui.png)](https://vbrhino.github.io/ploceus/demo/)

> **Early.** It runs against a local cluster only. There is no login yet, and commands can still change.

## What it does

- **Deploys a repository** and its infra, from a web catalog or the command line
- **Wakes a few workloads at a time**, by measured memory, and says why you wait
- **Runs a service on your laptop** in place of the one in the cluster, with its real traffic
- **Cleans up** what nobody uses, after a warning of three days
- **Asks few permissions**: no agent on the nodes, and the controller can't read pods or secrets

![Ploceus on your machine deploys, sleeps and wakes your environment in the cluster. Traffic for one service comes to your machine, the other services are on localhost.](site/how-it-works.svg)

## Try it

You need Docker with about 4 GB of memory, Go, `kubectl`, `helm`, `jq` and `openssl`.

```bash
git clone https://github.com/vbrhino/ploceus && cd ploceus
./local/up.sh                                  # a local cluster in Docker
./ploceus env create demo --owner me
./ploceus deploy local/demo/demo-api -n demo
./ploceus ui                                   # http://127.0.0.1:18090
./local/down.sh                                # removes the cluster and everything in it
```

The [guide](docs/guide.md) shows how to add your own repository.

## Compared to other tools

| Kind of tool | Good at | Ploceus |
|---|---|---|
| Commercial environment platforms | More complete today: previews per pull request, file sync, single sign-on | Open source and self-hosted, with a wake queue that respects node load |
| Telepresence, mirrord, Gefyra | Connecting a laptop to a cluster, with more ways to route traffic | Also creates, fills, sleeps and cleans up the environments |
| Tilt, Skaffold, DevSpace | A fast build and deploy loop for one developer | Also a catalog, infra on demand and protection of a shared cluster |

Based on their public documentation. Corrections are welcome.

## More

[Contributing](CONTRIBUTING.md) · [Security](SECURITY.md) · [Apache License 2.0](LICENSE)
