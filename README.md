# Ploceus

[![test](https://github.com/vbrhino/ploceus/actions/workflows/test.yaml/badge.svg)](https://github.com/vbrhino/ploceus/actions/workflows/test.yaml)

**Development environments on Kubernetes that don't bring your cluster down.**

Teams build against more services than fit on one laptop. Shared Kubernetes environments solve that, until everyone wakes theirs in the morning and the nodes are overloaded.

Ploceus gives every developer environments of their own. Each repository says which infra it needs, and Ploceus deploys that with the code. Idle environments sleep, and wake through a queue that only starts what a node has room for. One service can run on your laptop in place of the one in the cluster, with its real traffic. It is open source and self-hosted, with no agent on the nodes.

> **Early.** It runs against a local cluster only and refuses any other API server. There is no login or multi-user UI yet. Commands and the manifest can still change. The [roadmap](ROADMAP.md) says what comes next.

**[Click through the demo](https://vbrhino.github.io/ploceus/demo/)**: the real UI with made-up data, in your browser.

[![The Ploceus UI](site/ui.png)](https://vbrhino.github.io/ploceus/demo/)

## What it does

- **Deploy a repository** from the command line or a web catalog: infra first, then build in the cluster, then your own deploy commands. It reports "Done" only when the application really runs, and names the cause when it doesn't.
- **Infra on demand.** A repository lists what it needs; only that is installed, in the latest or a pinned version. Parts that environments can use together run once for everyone.
- **Sleep and wake.** Idle environments sleep. Waking goes through one queue for the whole cluster: infra first, a few at a time, and only while a node has room by measured use. You see why you wait.
- **Measured memory.** Ploceus remembers how much memory each workload really used. The queue counts with that, and a container without a memory request gets one at its next start. A request you wrote yourself is never changed.
- **No silent deletion.** An environment that isn't used for a long time is deleted, but only after a warning of three days. `ploceus env extend` or any other use calls it off.
- **Work on your own machine.** Every service of an environment on `localhost`, and your service running locally with the variables it has in the cluster.
- **Small permissions.** No agent on the nodes. A developer's credentials reach their own namespace and the shared infra, nothing else. The controller can't read pods or secrets.

## Try it

You need Docker with about 4 GB of memory, Go, `kubectl`, `helm`, `jq` and `openssl`.

```bash
git clone https://github.com/vbrhino/ploceus && cd ploceus
./local/up.sh                                  # a local cluster in Docker, with a registry
./ploceus env create demo --owner me
./ploceus deploy local/demo/demo-api -n demo
./ploceus deploy local/demo/demo-web -n demo
./ploceus status -n demo                       # shows the addresses
./ploceus ui                                   # http://127.0.0.1:18090
./local/down.sh                                # removes the cluster and everything in it
```

## ploceus.yaml

```yaml
name: shop
infra:
  needs: [postgres, redis]     # components of your infra chart
build:
  service: {context: .}
deploy:
  - name: Set the image
    command: cd k8s && kustomize edit set image service=${PLOCEUS_BUILD_SERVICE_IMAGE}
  - name: Apply
    command: kubectl apply -k k8s
```

Ingress hosts get a name by themselves: `http://<name>-<namespace>.<domain>`. The infra chart is a normal Helm chart in which every component can be switched on by itself; [demo-infra](local/infra/demo-infra) is an example.

## Every day

| Goal | Command |
|---|---|
| Deploy the last commit | `ploceus push -n demo` |
| Do that for every new commit | `ploceus push --watch` |
| All services on localhost | `ploceus connect -n demo` |
| Run a service here, against the environment | `ploceus run demo-api -n demo -- <command>` |
| The same, in place of the one in the cluster | `ploceus run demo-api --replace -n demo -- <command>` |
| The same from an IDE | `ploceus run demo-api -n demo --env-file .env` |
| Sleep, wake | `ploceus sleep -n demo`, `ploceus wake -n demo` |

With `--replace`, traffic for the service comes to your machine and the service stops in the cluster, so messages aren't handled twice. It comes back when your command ends. When your machine disappears, the cluster takes it back after about a minute; when it wakes up again, both can run for a fraction of a second. The command must listen on the same port, or use `--port 8080:9090`.

`run` translates addresses in the variables and in the Spring configuration of the repository to `localhost`. On Java 18 and later, services are also found by their own name.

## Settings

`~/.config/ploceus/config.yaml`, or the file in `PLOCEUS_CONFIG`:

```yaml
catalogs: [~/work/catalog.yaml]                # files that list the repositories
infraChart: oci://registry.example/infra/chart
secretStore: vault                             # ClusterSecretStore for the variables
variables: {API_TOKEN: api-token}              # variable: key in that store
```

## Compared to other tools

| Kind of tool | Good at | Ploceus |
|---|---|---|
| Commercial environment platforms | More complete today: previews per pull request, file sync, single sign-on | Open source and self-hosted, with a wake queue that respects node load |
| Telepresence, mirrord, Gefyra | Connecting a laptop to a cluster, with more ways to route traffic | Also creates, fills, sleeps and cleans up the environments |
| Tilt, Skaffold, DevSpace | A fast build and deploy loop for one developer | Also a catalog, infra on demand and protection of a shared cluster |

Based on their public documentation. Corrections are welcome.

## How it works

![On your machine, ploceus deploys, sleeps and wakes your environment in the cluster. Traffic for one service comes to your machine through a relay, the other services are on localhost, and your last commit is built in the cluster. Infra starts first, then the services. Shared infra runs once for everyone.](site/how-it-works.svg)

All state is in the cluster, on the objects themselves. There is no database.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md), and [SECURITY.md](SECURITY.md) for vulnerabilities. The name comes from a genus of weaver birds, which build their nests together.

## License

[Apache License 2.0](LICENSE)
