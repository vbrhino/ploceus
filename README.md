# Ploceus

[![Last test run](https://img.shields.io/github/actions/workflow/status/vbrhino/ploceus/test.yaml?branch=main&label=last%20test%20run)](https://github.com/vbrhino/ploceus/actions/workflows/test.yaml?query=branch%3Amain)
[![Coverage](https://img.shields.io/endpoint?url=https%3A%2F%2Fvbrhino.github.io%2Fploceus%2Fcoverage.json)](CONTRIBUTING.md#build-and-test)
[![Stable release](https://img.shields.io/badge/stable%20release-N%2FA-lightgrey)](ROADMAP.md)
[![CodeQL](https://img.shields.io/github/actions/workflow/status/vbrhino/ploceus/codeql.yaml?branch=main&label=CodeQL)](https://github.com/vbrhino/ploceus/actions/workflows/codeql.yaml)
[![License](https://img.shields.io/github/license/vbrhino/ploceus)](LICENSE)

<p align="center"><img src="ui/icon.svg" alt="The Ploceus logo: a woven nest" width="220"></p>

### Development environments on Kubernetes that don't bring your cluster down

Your services no longer fit on one laptop, so the team moves to a shared cluster. Then everyone wakes their environment at nine, and the nodes fall over.

Ploceus gives every developer their own environment, and lets them wake only as fast as the cluster can take.

**[Try it in your browser](https://vbrhino.github.io/ploceus/demo/)** · [Guide](docs/guide.md) · [How it works](docs/how-it-works.md) · [Roadmap](ROADMAP.md)

[![The Ploceus UI](site/ui.png)](https://vbrhino.github.io/ploceus/demo/)

## What you get

| | |
|---|---|
| **One command to deploy** | Your repository and only the infra it asks for. Or one click in the catalog. |
| **A cluster that stays up** | Idle environments sleep. They wake through a queue that looks at what the nodes really use, and tells you why you wait. |
| **Your laptop in the loop** | Run one service locally in place of the one in the cluster. It gets the real traffic, and the rest stays where it is. |
| **No forgotten environments** | What nobody uses is deleted, after a warning of three days. |
| **Little to approve** | Self-hosted, no agent on the nodes, no database, and a controller that can't read pods or secrets. |

![Ploceus on your machine deploys, sleeps and wakes your environment in the cluster. Traffic for one service comes to your machine, the other services are on localhost.](site/how-it-works.svg)

## Compared to Okteto

Okteto comes closest, and does more today. The difference: Ploceus is open source as a whole, including everything that runs in your cluster.

| | Okteto | Ploceus |
|---|---|---|
| **Command line** | Open source, Apache 2.0 | Open source, Apache 2.0 |
| **Platform in the cluster**: UI, builds, sleep, cleanup | Licence key; free up to 5 users, then per seat | Open source, Apache 2.0, no limit on users |
| **On the nodes** | A daemonset, which can be turned off | Nothing |
| **Working on a service** | In the cluster, your files are synced to it | On your laptop, with the real traffic |
| **Waking up** | Also by opening the address | Through a queue that waits until a node has room |
| **Sleep and cleanup** | Yes, set by an admin | Yes, set by an admin |
| **Single sign-on, file sync, tests, previews per pull request** | Yes | [Not yet](ROADMAP.md) |
| **Maturity** | Used in production | Early, local clusters only |

**Other tools** solve a part of it. Telepresence, mirrord and Gefyra connect your laptop to an environment that already exists. Tilt, Skaffold and DevSpace give one developer a fast build loop.

<sub>From the public documentation in December 2026. Corrections are welcome. Okteto is a trademark of its owner; Ploceus is not affiliated with it.</sub>

## Try it

> **Early.** Ploceus runs against a local cluster only. There is no login yet, and commands can still change.

You need Docker with about 4 GB of memory, Go, `kubectl`, `helm`, `jq` and `openssl`.

```bash
git clone https://github.com/vbrhino/ploceus && cd ploceus
./local/up.sh                                  # a local cluster in Docker
./ploceus env create demo --owner me
./ploceus deploy local/demo/demo-api -n demo
./ploceus ui                                   # http://127.0.0.1:18090
./local/down.sh                                # removes the cluster and everything in it
```

Next: [add your own repository](docs/guide.md#describe-a-repository).

---

[Contributing](CONTRIBUTING.md) · [Security](SECURITY.md) · [Apache License 2.0](LICENSE)
