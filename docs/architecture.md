# Architecture

For who changes the code. [How it works](how-it-works.md) explains the behaviour.

## One program, several roles

`ploceus` is one binary. The first argument decides its role:

| Runs | Role | Files |
|---|---|---|
| On your machine | command line | `cmd/ploceus`, `internal/deploy` (deploy, destroy), `internal/lifetime` |
| | checkouts | `internal/checkout`: the catalog and the branch it proposes, deploying a ref, push, the deploys the web UI starts |
| | web UI, MCP server | `internal/ui` (its page in `static/`; `off.html` is what the server shows while sign-in is off), `internal/mcp` |
| | API | `internal/api`: every path of [the API](api.md) and what it does; MCP describes its tools with it. The API and MCP read an environment with `internal/view` |
| | runs | `internal/runs`: what an environment has of runs, the Jobs with the label `ploceus.dev/run`, how each stands, stopping one, the limits of a run (memory, cpu, timeout) and the check of the patterns of its reports; `internal/view`, `ploceus status` and `ploceus exec list` show them, and the janitor counts one that goes on as use |
| | the start of a run, with the key of the person: the Job of it, made suspended, and the wait until its pod takes the source | `internal/offload` (`job.go`, `start.go`, `await.go`) |
| | sending the working copy to that pod over `kubectl exec`, taken up again where the line broke, and then starting the run; following its log until its end, and waiting until its pod no longer runs the command; finding a run by its id and waiting until its pod holds its log, for `exec follow`; how a run ended, as a code, a line and a state; whether the environment sleeps, and waking it when asked | `internal/offload` (`send.go`, `follow.go`, `outcome.go`) |
| | unpacking the tar.gz of a run into an empty folder: local regular files only, within the limits of bytes, files, entries and folders made; one name rule shared with packing | `internal/offload` (`unpack.go`) |
| | connection to the cluster | `internal/laptop` (connect, run, replace), with its helper processes guard and reaper |
| | signing in to the server, and the keys that `kubectl` asks for (login, logout, credentials) | `internal/laptop` |
| | people: who may use this installation, named by `ploceus people` or approved after asking, kept with their sessions, and their teams | `internal/people` |
| | what people decided as one plain file, for cluster admins: written (`backup`, only reads) and put back (`restore`) | `internal/backup`; what a restore writes of people and teams: `internal/people`; it writes times with `internal/lifetime` and entries with `internal/catalog`, and reads environments and the shared infra with `internal/kube` and `internal/deploy`, which it only names |
| | where the ingress controller is, the setting of the chart: read, checked, and the entry of the policy of an environment that lets it in | `internal/ingresscontroller`, read by `internal/lifetime`, `internal/address`, `internal/readiness` and `internal/server` |
| | what is in the way of an address of the server, only read, for cluster admins (`server check`) | `internal/address` |
| | what is in the way of an installation with given values of the chart, only read and no Secret, for cluster admins (`cluster check`) | `internal/readiness`, which asks `internal/address` about the ingress controller |
| | which Secrets of an installation are missing or unfit, and what waits for each, and the certificates of the webhook and the builder made with `--make`, only ever created; never a value read, for cluster admins (`server secrets`) | `internal/secrets` |
| | signing in: the settings and the provider | `internal/login`; a stand-in for tests on the local cluster: `local/login`, which nothing else imports. Sign-in there is off until `local/sign-in.sh github`; only `PLOCEUS_STAND_IN=1 local/up.sh` and `local/sign-in.sh stand-in` install the stand-in; what the scripts ask the cluster about sign-in and `network.machine` is in `local/cluster.sh` |
| In the cluster | server | `internal/server`: the web UI and its API. On the local cluster `local/address.yaml` opens its address and `local/up.sh` closes it when something is in the way; while closed, `internal/laptop` opens it by `ui --cluster`. The chart opens nothing unless `page.open` (`platform/chart/templates/page.yaml`). Its catalog of repositories, from `ploceus-catalog` and from the public repositories of the organisations of the values and of those that teams chose: `internal/catalog` |
| | the [first global admin](guide.md#global-admins) that the values name, written by the server while there is none | `internal/server`, decided by `people.Directory.First` |
| | waker | `internal/wake` (queue of workloads and runs, measured memory, asking for a node), `internal/lease` (who runs a replaced service) |
| | audit log of the server | `internal/audit` |
| | janitor | `internal/lifetime` (environments, policy, sleeping, deleting) |
| | copies of the [backup](guide.md#copies-by-themselves) on a volume, by a pod of their own that writes nothing in the cluster but its note | `internal/backup` (`copies.go`), `cmd/ploceus/backup.go` |
| | clean-up of an environment, in the server | `internal/clean` |
| | the limit on memory of a team, in the quota of every environment, written by the server and repaired | `internal/limits` |
| | the policy of every environment that closes the addresses where a cloud answers its machines and the way to the page by the machine of the cluster, written by the server and repaired | `internal/machine` |
| | the same rights in Kubernetes: the binding of the people of every environment, written by the server and repaired | `internal/rights` |
| | what uses the cluster, for global admins: nodes, and use of CPU, memory and volumes by environment, build and group, only read | `internal/usage` |
| | webhook: what it fills in, and which NetworkPolicy it refuses, by `internal/machine` | `internal/webhook` |
| | fetch, the first container of a pod that builds: one commit of one repository | `internal/fetch` |
| | a working copy in chunks, between a folder here and one there: the manifest, which chunks are missing, a batch of them, building the folder; and what the JUnit XML reports in a folder say about the tests that ran there | `internal/offload` |
| | packing the reports of a run into `reports.tar.gz` after its command ended, with the size and sha256 of what is written: patterns, regular files only, within limits; a stop leaves no reports | `internal/offload` (`collect.go`, `runner.go`) |
| | the folder of each run on a machine that started or followed it, with its log and reports, which older ones go, what its reports say of failed tests, and writing the object that `--json` gives of a run | `cmd/ploceus/results.go` |
| | that object, which `cmd/ploceus` writes and the MCP server reads | `internal/offload` (`report.go`) |
| | fetching the reports of a run after its end and whole log: the archive beside the folder, asked again from the byte that came, checked by size and sha256, and unpacked through `os.Root` into a new folder beside it, which gets its name when it is whole; a failure leaves no folder and no archive | `internal/offload` (`fetch.go`) |
| | the containers of the pod of a run (`offload prepare`, `offload run`, `offload io` and what `kubectl exec` asks there, including `offload reports --from` in the range of `end.json`), hidden commands that only that pod calls | `internal/offload` (`runner.go`, `io.go`) |
| | job, the containers that build and deploy, and what the server does with their Jobs | `internal/jobs` |
| | relay, one per replaced service | `internal/relay` (both ends of its protocol) |

`io`, the container of a run that holds its pod, takes `SIGTERM` itself: it ends at once before the run starts, and otherwise when the run is over and `done` is there or it has been over for ten seconds, so what the command writes after TERM still reaches the log.

The start of a run reads `runs` from the ConfigMap `ploceus-relay` as a whole number: 1 runs commands, 2 also brings their reports back. A run without report patterns needs 1, one with patterns needs 2; what isn't a number counts as too old.

In `internal/deploy`: what is read from a repository (manifest), the infra chart (infra, shared infra), when a deploy is ready, how the last deploy ended, where its time went, and whether a source was built before. Which infra a service waits for: `internal/wake`.

`ploceus compare` and its MCP tool read and compare two environments with `internal/compare`, which only reads and lets no value of a variable out.

`ploceus explain` and its MCP tool say why something doesn't run with `internal/explain`, which only reads and knows nothing of MCP or of a terminal: it gives the causes in the order of the chain, each with what to do, in the words that the caller gives it, and reads as many logs as the caller asks for. `internal/mcp` keeps its own answer, its mark for text that others wrote and its limits of 3 logs and 12 KB; the command line shows every problem, each crash with the telling lines of its log.

The MCP tools `exec` and `exec_follow` run `ploceus exec --json` and `ploceus exec follow --json` as processes of their own (`internal/mcp/exec.go`), in a session of their own and with no pipe to the server, so that a run outlives it; a deploy is a process that ends with it.

A deploy is two halves, prepare (infra and builds) and apply (deploy commands, record, wait), with `Prepared` between them; it holds no values of variables. A laptop calls them after another. `PrepareJob` and `ApplyJob` are the same halves in a pod, where they share the entry in `ploceus-deploys` that carries the name of their Job; the server claims it, and `internal/jobs` looks after it until the pod does.

The shared infra is installed by a Job of its own, which is of no environment: it has no entry in `ploceus-deploys` and no labels of one. It runs `deploy.SharedJob`, the code of `ploceus shared install` with the key of the pod, and waits its turn like every Job. Only global admins see it.

What runs a deploy is behind `Tools`:

| | Laptop: `docker.go` | Pod: `inpod.go` |
|---|---|---|
| Commands | in a container of the toolbox image, never with a variable of the environment in the `docker` command | the programs themselves, with an environment made from nothing |
| Builds | `docker buildx` | `buildctl`: `PLOCEUS_BUILDCTL`, certificate in `PLOCEUS_BUILDER_CERTS` |
| Is an image still in the registry | a container of its own asks, right before the deploy commands | looked up before building |
| Login of the registry (`login.go`), never for the commands of a repository | `.state/registry.json`, for `docker buildx`, Helm and the question above | a Secret, mounted where no command of a repository runs: `build`, and a removal |
| Authority of the registry (`registry.go`), public | `PLOCEUS_REGISTRY_CA`, else `.state/registry-ca.pem` | `registry.ca` of the chart, in the ConfigMap `ploceus-config` |
| Files of the repository | any path | through `os.Root`: nothing outside the source |
| Output | all of it | cut after 5 MiB; lines that name a step go on |

Shared by all of these: `internal/config` (settings), `internal/kube` (calling `kubectl`, what it reads, annotation keys, the state in ConfigMaps), `internal/lease` (the plan of both sides of a replaced service), `internal/stop` (a command was asked to stop). Shared by tests: `internal/kubetest` (a fake `kubectl` that keeps state — namespaces, ConfigMaps, Jobs and their pods, events — and answers `logs`, `exec` and port-forward; and `EndsWithin`, which ends a helper process that lost its test).

## Rules

1. **State lives in the cluster**, as annotations on the workload or in a ConfigMap of the environment. No database, and nothing on a laptop that somebody else needs.
2. **Everything can be repeated.** A command that was interrupted is run again and finishes the work.
3. **Read, decide, write.** A decision is a function without side effects: `planWake`, `planLeases`, `runs.decide`, `lifetime.next`, `lifetime.wouldDelete`, `clean.plan`, `rights.decide`, `limits.decide`, `machine.plan`, `machine.Refuse`, `readiness.outside`, `readiness.storage`, `mutate`, `usage.divide`, `backup.surplus`, `people.Directory.First`. It gets the time as an argument, so a test can cover every case.
4. **Never overwrite somebody else's change.** A write carries the `resourceVersion` that the decision was based on. On a conflict, read and decide again.
5. **When in doubt, do nothing.** What can't be read never leads to sleeping or deleting. One exception: a request for access whose time can't be read counts as gone, or a broken one would fill the list for ever.
6. **An order that someone can see halfway is part of the design.** The waker may look between any two writes.
7. **Kubernetes through `kubectl`.** It brings its own login and version rules, and every call can be repeated by hand. A call of the waker, the janitor, the pod of the copies, a loop of the server or its audit log, one about the people, one of a change for the page, one of the start of a run, one of the look at its pod while its source is sent, one of the reads of a follow and one of `cluster check` ends after 30 s (`kube.RunLimit`); a wait that names its own time gets a little more. A question of a send gets 30 s and what its bytes need at 20 KB/s; a question of a follow for the end gets 30 s, and its done gets 30 s too. The fetch of the reports of a run has no request limit: its context ends a call when no byte came for 5 minutes (`quietLimit`), and it asks again from the byte that came, also after a call that ends with 0 before the whole archive, waiting as a send does, until nothing came for 5 minutes, `alive` says that its pod is gone, or the pod refuses with its own code (`offload.Refused`), as for an archive that is missing. The `kubectl` of the questions of a send, of the log, the end and the done of a follow, of the fetch of the reports, and of the reads of a follow has a process group of its own, so a Ctrl-C in a terminal reaches Ploceus and not `kubectl`; its context still ends it. After its done, a follow looks every 500 ms, for at most 15 s in all, until `runs.Open` no longer counts the run as unfinished; each call gets what is left of that time. The other reads for the page end with their request; what [uses the cluster](guide.md#what-uses-the-cluster) after 15 s at the latest. An end at the limit is no answer of the API server, and a write can have arrived.
8. **The least permissions.** They are in [platform/chart/templates/](../platform/chart/templates) and, for an environment, in [env.yaml.tmpl](../internal/lifetime/env.yaml.tmpl). A test guards them. A file there that gives rights is plain YAML, with expressions inside quotes or a text block only and no `if` or loop, so that the tests read it without Helm.
9. **Few dependencies.** The standard library first. A new module needs a reason in the pull request.
10. **The API is one table.** A new path or action is a row in `Routes`, and [api.md](api.md) is written from it.
11. **Who may what is one table, `people.May`.** `allowed`, in `internal/api`, asks it for every row, with the right that the row names; a row without a right is refused. A list is filtered for who asks after it is kept, so what is kept is the same for everybody. No other place decides: what Kubernetes gives is `people.Directory.Changers`, which asks `May` for every account. Which team gets a repository of the catalog is `catalog.Entry.Allows`; which repositories of organisations a team gets is `catalog.Organisations.With`, by the choice of the team or else the values. Who may choose is `RightCatalog`, about the team alone. A repository of an organisation has no key, not to list it and not to fetch it, so GitHub itself refuses what turned private: that keeps private source in. A decision about a person or a team asks once more where it is written, `people.Decide`, `people.LetIn` and `people.ChangeTeam`: whoever takes it can have lost that right meanwhile. `people.PutBack` is for cluster admins alone, so it asks `May` of nobody. Sharing asks `May` again under that lock, on the environment as just read. Which team somebody makes an environment in is `people.Directory.MayMake`, asked again under the lock that makes it. Whether that team has room for one more is no right: `room`, in `internal/api`, asks it under the same lock, for a new environment and for one that is given to the team. Nor is what its limits on time allow: `mayKeep` and `mayTime`, there too, ask it under that lock, on the environment and the people as just read, when somebody keeps one or sets its times. The janitor never asks. Who gets that far is the `Who` of a row in `Routes`, checked by the one way in: a row without one is for approved people only.
12. **The API runs without a laptop.** A deploy is followed and cancelled through `api.Runner`, which is the Jobs on the server and the machine of a person elsewhere. What needs that machine is in `internal/laptop` and `internal/checkout`, the latter behind `api.Laptop`, and only `cmd/ploceus` and `internal/mcp` import them; `internal/offload` imports `internal/checkout` too, for the working copy that a run gets. A test keeps `internal/api`, `internal/ui` and `internal/server` free of both.
13. **An environment is its namespace with its UID, not its name.** An account or a Job of one that is gone never counts for one with its name.
14. **A key of a repository is a file in one container.** The server never reads it, and the container that mounts it ends before anything of the repository runs.
15. **One lock for the people, and one way to it.** It holds in one process: beside the server, a command of a cluster admin is kept right by `resourceVersion` alone. `people.Change` and `people.Hold` take it, each told who it is for: `people.For` a person who has written nothing yet, `people.Begun` one who has, `people.Itself` a loop of the server. Only the first can be refused, so a request never passes itself off as the others, and what takes something away adds `First`. A test reads the code for another way to the lock. [How it works](how-it-works.md) says who waits for whom.

16. **What Ploceus keeps outlives an upgrade.** A new setting is a new field with a default, and an absent one means what was so before the field. A field never changes its meaning or name. A field that this version doesn't know breaks no reading and stays at a change; when it is about who may do what, the safe side counts and the page says why. Flat and readable with `kubectl get -o yaml`, no JSON in new JSON. One object, one owner; what can be derived isn't kept. A file that a person writes may stay strict about typing errors. What is kept anew about what people decided goes into the [backup](guide.md#back-up-and-put-back) too. What a person made and nothing makes again by itself — an object of the people, the policy, the catalog, the volume of the copies — has the label `ploceus.dev/keep` (`kube.BackupLabel`), which no code of Ploceus reads: a backup program of your own picks what it takes by that one label, so a new object of that kind gets the label where it is made.
17. **One folder, one cluster.** The folder of the credentials takes a cluster on this machine only, or the one of its record, `cluster.json` (`internal/kube/choice.go`): address and certificate authority both, and then no other, on this machine or not. Only `open`, in `internal/kube`, decides whether a file of the folder is used. A record is made by `ploceus cluster use`, from a file and a context that are both named, or by `ploceus login` with the typed address of a server that isn't on this machine; each only when the folder holds no key of another cluster (`kube.FitsFiles`). Nothing that a variable of the environment says does, and no kept or default address. A record that can't be read is an error, never none. A command that needs what only the local installation has asks `kube.OnlyHere` first, in its package, so that MCP gets it too. The page of a laptop, which has no login, asks at every request. `ploceus cluster forget` removes `admin.yaml` and the `admin.yaml.<digits>` copies that an interrupted write leaves before it removes the record; when it refuses, it removes none of them.

## Tests

| | Proves |
|---|---|
| Unit tests | the decisions, with time and cluster as input; the fetch of the reports of a run: a cut line, also a quiet one, taken up from the byte that came, a path through a link naming one folder, a hostile end or archive leaving no folder and no archive, an existing folder untouched, the archive gone after success, failure or a context that ends, the pod gone ending the retries, the reports before `done`, and no `done` when they can still come |
| Process tests | `ploceus exec` in a process of its own against the fake cluster: a signal to its group stops the run, ends with its code, leaves no child and deletes its pod; `offload io` in a process of its own: TERM keeps it through the rest of the log and the end until `done`; `offload run` in a process of its own: a failed command and one over its time bring their reports, and a stop while they are packed leaves none and still writes the end in time |
| `test/e2e.sh` | the behaviour in a real cluster, one group per subject, in parts that each run on a cluster of their own |
| `test/upgrade.sh` | an upgrade from the version before is noticed by no environment |
| `test/speed.sh` | an unchanged deploy and a wake stay within a limit |
| `test/load.sh` | fifty environments that wake at once all get awake, within the slots of the waker, but for one that fits no node, which says so; run by hand |
| `site/test.mjs` | the demo knows everything the UI asks |
| `platform/chart_test.go` | the settings of the chart arrive, wrong ones are refused, an upgrade keeps what people made, and the local scripts install with it |
| `test/e2e_test.go` | every group of the end-to-end checks is in a part that GitHub runs, and `main` passes over only what was proven |
| `test/release_test.go` | a release has every platform and its attestations, and only an approved tag on `main` publishes, when switched on |
