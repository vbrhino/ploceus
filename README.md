# Ploceus

[![Last test run](https://img.shields.io/github/actions/workflow/status/vbrhino/ploceus/test.yaml?branch=main&label=last%20test%20run)](https://github.com/vbrhino/ploceus/actions/workflows/test.yaml?query=branch%3Amain)
[![Coverage](https://img.shields.io/endpoint?url=https%3A%2F%2Fvbrhino.github.io%2Fploceus%2Fcoverage.json)](CONTRIBUTING.md#build-and-test)
[![Stable release](https://img.shields.io/badge/stable%20release-N%2FA-lightgrey)](ROADMAP.md)
[![CodeQL](https://img.shields.io/github/actions/workflow/status/vbrhino/ploceus/codeql.yaml?branch=main&label=CodeQL)](https://github.com/vbrhino/ploceus/actions/workflows/codeql.yaml)
[![License](https://img.shields.io/github/license/vbrhino/ploceus)](LICENSE)

<p align="center"><img src="internal/ui/static/icon.svg" alt="The Ploceus logo: a woven nest" width="220"></p>

### Development environments on Kubernetes that don't bring your cluster down

Your services no longer fit on one laptop, so the team moves to a shared cluster. Then everyone wakes their environment at nine, and the nodes fall over.

Ploceus gives every developer their own environment, and lets them wake only as fast as the cluster can take.

**[Try it in your browser](https://vbrhino.github.io/ploceus/demo/)** · [Guide](docs/guide.md) · [How it works](docs/how-it-works.md) · [Roadmap](ROADMAP.md)

[![The Ploceus UI](site/ui.png)](https://vbrhino.github.io/ploceus/demo/)

## What you get

| You get | How |
|:---|:---|
| **One command to deploy** | Your repository and only the infra it asks for. Or one click in the catalog. |
| **A cluster that stays up** | Idle environments sleep. They wake through a queue that looks at what the nodes really use, and tells you why you wait. |
| **Your laptop in the loop** | Run one service locally in place of the one in the cluster. It gets the real traffic, and the rest stays where it is. |
| **Builds and tests in the environment** | `ploceus exec` sends your working copy, uncommitted files included, and runs a command there with its log, exit code and the reports you name. |
| **Ready for coding agents** | An [MCP server](docs/guide.md#coding-agents) to deploy, follow and cancel, run builds and tests, ask why something doesn't run, read logs, sleep and wake. |
| **No forgotten environments** | What nobody uses is deleted, after a warning of three days. |
| **Little to approve** | Self-hosted, no agent on the nodes, no database, and a controller that can't read pods or secrets. |

![Ploceus on your machine deploys, sleeps and wakes your environment in the cluster. Traffic for one service comes to your machine, the other services are on localhost.](site/how-it-works.svg)

## Why not something else?

There are good tools for parts of this. Ploceus brings the parts together, and **all of it is open source**, also what runs in your cluster.

| Alternative | Good at | What Ploceus does differently |
|:---|:---|:---|
| **Okteto** | The closest and most complete: previews per pull request, file sync, single sign-on | Okteto's platform needs a licence, only its command line is open source. Ploceus is open source as a whole. |
| **Qovery, Northflank, Bunnyshell** | Commercial platforms that also deploy to production | Free to run yourself, and made for development only |
| **Telepresence, mirrord, Gefyra** | Connecting your laptop to an environment that exists | Also creates the environment, fills it and cleans it up |
| **Tilt, Skaffold, DevSpace** | A fast build and deploy loop for one developer | Also protects the cluster that the whole team shares |

**Choose something else** when you need previews per pull request: they are [not planned](ROADMAP.md#not-planned). Or when you need file sync today, which is on the [roadmap](ROADMAP.md), or single sign-on that is proven with your provider: OpenID Connect is tried only with a stand-in.

## Try it

> **Early.** Ploceus is made for a local cluster; the command line also works with [one elsewhere](docs/guide.md#a-cluster-elsewhere), for part of the commands. Signing in is tried with GitHub itself, and with OpenID Connect only with a stand-in. Commands can still change.

You need Docker with about 4 GB of memory, Go, `kubectl`, `helm`, `jq` and `openssl`.

```bash
git clone https://github.com/vbrhino/ploceus && cd ploceus
./local/up.sh                                  # a local cluster in Docker; sign-in is off until you set it
./ploceus env create demo --owner me
./ploceus deploy local/demo/demo-api -n demo
./ploceus ui                                   # http://127.0.0.1:18090
./local/down.sh                                # removes the cluster and everything in it
```

Next: [add your own repository](docs/guide.md#describe-a-repository). For the server's own page, set up [sign-in with a GitHub App](docs/guide.md#a-github-app-of-your-own).

---

[Contributing](CONTRIBUTING.md) · [Security](SECURITY.md) · [Apache License 2.0](LICENSE)
