# How it works

![Your machine on the left and the cluster on the right, with the traffic between them](../site/how-it-works.svg)

All state is in the cluster, on the objects themselves. There is no database, and no agent on the nodes.

## The last deploy

What runs of a repository is in the ConfigMap `ploceus-repos`: commit, manifest and what was applied. `destroy` and `wake` go by it, and only a deploy whose commands succeeded changes it. How the last deploy ended is in `ploceus-deploys`.

What a repository applied and its record doesn't name is in `ploceus-leftovers`, one list per repository, written while the commands run. A name that the commands applied and took away again is on the list and off the record. `destroy` removes what is on the record or the list. It reads the live objects, and keeps a volume, what another repository has on its record or list, what is part of the release `infra`, and a Service that points at shared infra. When a record, a list or an object can't be read, it removes nothing. A list holds 32 KiB of names at most.

The time per step of the last five deploys that succeeded is in `ploceus-times`, one entry per repository; `destroy` removes it. A deploy whose entry was taken over or removed keeps none.

A deploy renews its entry every 30 seconds, by the clock of the cluster. After two minutes without that it no longer counts as running.

A deploy begins only when no other one of the repository runs, and that write carries the `resourceVersion` that was read. One that finds its entry taken over, because its machine slept, or removed by `destroy`, stops after its step; it also looks right before its deploy commands and, when they succeeded, before it writes its record. When the entry can't be read at that last look, the deploy goes on. `destroy` removes the entry, unless another deploy started since `destroy` began.

## A deploy in the cluster

The server starts a Job in `ploceus-builds`. Its containers run after another, and each has only its own keys:

| Container | Does | Has |
|---|---|---|
| `fetch` | gets one commit | the key of the repository |
| `tools` | copies `buildctl` from the image of the builder | nothing |
| `build` | infra and images | the certificate of the builder, the token of the environment |
| `deploy` | the commands of the repository | the token of the environment |

`destroy` has only the last one.

Nothing of a deploy depends on a browser or on the server: the pods run it, and the server reads what is on the Job each time it is asked. The log is that of the containers, after one another. How it ended is in the entry in `ploceus-deploys`, which has the last word.

A cancel is noted on the Job. One that waits is deleted. One that runs is sent `SIGTERM` in the running container, again every five seconds, also in a container that starts after the cancel; the program stops after its step. The server deletes a Job whose step doesn't end. A page cancels the Job it was shown, by its UID as well as its name: a later Job that got the name of one that is gone is left alone.

| | |
|---|---|
| Rights | a ServiceAccount `env-<environment>-<start of its UID>` that is admin in that namespace and nowhere else |
| One at a time | the entry in `ploceus-deploys`, which the server claims before it makes the Job of a deploy. A removal claims none: it compares the deploy on record with the one it was asked for right before it deletes. Underneath, the name of the Job: the same for a repository in an environment, with a number |
| Queue | every Job is made suspended. The server releases the oldest while fewer than four run |
| Who looks after it | the server, every five seconds, from what is on the Jobs: it renews the entry until `build` takes it up, writes the end that a Job couldn't, keeps three ended Jobs of a repository (Kubernetes removes each after a week), and removes the Jobs and accounts of environments that are gone, and every Job of a closed one, its log included. A restart forgets nothing |

## Builds

For every entry under `build`, `ploceus-repos` keeps what the last image was made from, its digest and when. A deploy of the same source within 24 hours takes that image. Right before the deploy commands, a container without the variables of the environment asks the registry for the digest; any answer other than "found" builds, except a refused login or a certificate that isn't trusted, which fail the deploy. Only the digest comes from the record: registry and name come from the command line. The registry is asked over TLS and its certificate checked before the login is sent; plain http is only for a registry without a login.

Only the environment that built an image reuses it. Who can write its record can deploy anything there already. A record that environments share would let one developer put an image into the environment of another. Another environment builds again, mostly from the builder's cache.

## The wake queue

A team that wakes everything at once overloads the nodes. So waking is a request, and the **waker** decides when a workload starts. Each of its calls to the cluster ends after 30 seconds, and a later round decides from what it reads. The waker goes by this:

- Infra first, then the services that use it, then [runs](#runs-in-the-queue). A service waits only for the infra that its own repository asks for, or for all infra when that isn't clear.
- At most four starts at a time in the whole cluster (`PLOCEUS_WAKE_SLOTS`). One that takes longer than ten minutes gives up its place, one whose start time can't be read or lies ten minutes or more ahead has none, and a Deployment whose pods the [quota refuses](guide.md#limit-on-memory) holds none once no pod of it that was made is still starting. A StatefulSet says that only in events, which the waker can't read, so it keeps its place for the ten minutes.
- Only when the nodes have room: a place for every pod, each on the node with the most room, below 80% CPU and below 85% memory with the new pods and the starts in progress included. A workload without such places keeps nothing reserved.
- Only when the nodes can [carry its disks](#disks).
- A pod counts as Kubernetes counts it: its containers and sidecars together, or an init container with the sidecars before it, whichever is larger. An init container that isn't a sidecar counts with its request only.
- The first in line that waits for room is overtaken in turns. While it has asked less than 10 minutes ago, whatever fits starts. Then for 10 minutes nobody overtakes it, so that what comes free is for it; then 10 minutes of overtaking again, and so on. A time of asking that can't be read, or lies ahead, counts as now.
- What has no places even on empty nodes (85% of what each can allocate) says so and what to do, and is no part of the line: it holds up nobody. It is looked at again each round, as nodes come and go.

The door of the sleeping services is the Ingress `door` in `ploceus-system`. `ploceus-door-hosts` says which hosts sleep and their state; `ploceus-door-asks` carries what a visitor asked, an environment and a time. A host comes into the ConfigMap before the Ingress names it, and leaves the Ingress before the ConfigMap, so the door never names a host it doesn't know. The Ingress has Traefik's priority `1000000`, so it answers before the Ingress of a service that is still starting. The door writes an ask; the waker takes its key away before it wakes anything, so a slow or failed wake can't repeat it. An ask whose time can't be read, or that is more than a minute from now, either way, is taken away without a wake, and the waker's log says why. While the record of use of an environment can't be read, no door is made for it, and one that is already there may stay. The waker works from the environments and workloads that its last round read, and looks anew at the Ingresses, Services and the two ConfigMaps only on a full pass: the first one, one after a full pass that failed or wrote, one whose snapshot changed in what the plan reads (after a clean pass without a door, only while something sleeps, waits or starts), and on a turn 30 seconds after the last full pass while something sleeps or a door stands. Between those, a pass reads only `ploceus-door-asks`; with nothing asleep and no door it reads nothing. An ask is looked at again after its key is taken: a namespace that is closed, going, isn't an environment, or can't be read by then is not woken.

A queued workload whose annotation `ploceus.dev/replicas` is no number of pods can't start: it says so and is no part of the line.

Without measurements nothing tells whether a node has room: then one workload starts at a time.

A StatefulSet counts a pod that is still stopping as ready. So one that was just put to sleep is released only when its old pod has stopped, or after ten minutes in the queue.

What waits says why, in the UI and in `ploceus status`.

The waker notes on every workload, in the annotation `ploceus.dev/wakes`, how long it waited and how long its start took, the last five times. It writes this in the patches that start the workload and end the start.

### Disks

A driver of storage can name how many volumes a node carries. A pod whose volume finds no place waits for ever, so the waker counts that too:

- A node carries the limit of its `CSINode` for the driver of the storage class of the environments, less the volumes of that driver that are attached to it. A node without a `CSINode`, or whose `CSINode` names no limit for that driver, counts by memory alone.
- A pod brings one volume for each claim template of its StatefulSet and each ephemeral volume of its pod template. A claim that the pod template names is shared by the replicas, and counts once on each node. A run brings one, the volume of its repository.
- When the pods would have no place even with every disk free, such as one pod with more volumes than any node carries, the workload goes by memory alone, and Kubernetes says why its pods wait.
- It counts whether there is room now, so a workload waits for a disk like it waits for memory, in the same line, and asks for [another node](#a-full-cluster) by its memory. What fits no node goes by memory alone.
- A volume stays attached for up to a minute after its workload fell asleep. One of a start can count twice, attached and reserved, until the start ends, at most ten minutes. Others wait a little longer.
- The waker reads this only while something with a disk is queued or starting. When it can't, it goes by memory alone and logs why once.

### A full cluster

A node autoscaler acts on a pod that can't be scheduled, and goes by requests. The queue goes by measured use, so it releases nothing that would make an autoscaler act. With `wake.maxNodes` the waker therefore asks with a placeholder, the Deployment `node-request` in `ploceus-system`, which the chart ships without replicas.

- It asks after the first in line has waited a minute for room. Only what started before it began to wait holds that up, and no longer than ten minutes: what overtakes it doesn't.
- The pod may not go to any node that exists, by their hostname labels, so only a new node can take it.
- It requests one pod of the first workload that waits for room, plus 1 GiB for what a fresh node already uses, divided by the 85% that the queue fills. Only when nobody waits for room it asks for the first that fits nowhere. When its pods fit a node one at a time, it asks only if the places on the empty nodes that are there, and on as many of the largest size as `wake.maxNodes` still allows, are enough for all of them. For a pod that no node can give, a larger node can help; whether there is one decides the autoscaler.
- One request at a time, and it doesn't change while it stands. The waker takes it back when nothing that is queued needs a node any more, when a new node is measured, or when the cluster has `wake.maxNodes` nodes, ready or not, before it starts anything. A request for what fits nowhere makes way as soon as somebody who fits waits, and theirs is asked for in the next round.
- When a node joined that has no place for a pod of a workload that fits nowhere, or after which the empty nodes and those still allowed have too few places for all its pods, the waker asks no more for that workload, even once that node is removed, nor, when one of its pods is larger than any node gives, for a pod that large. That ends when the workload changes (the memory of a pod, the number of pods, or it is made again) or leaves the queue, or when a node is larger than any was. A restart of the waker forgets this too, so it can ask for one node more.

Its limits:

- Without a measurement it asks for no node; a request that stands stays while something is queued.
- A node that uses more than 1 GiB when it is new can be too small; then the waker asks for the next one.
- The scheduler picks the node of a workload by requests, so it can still land on an old node.
- Every node takes a minute of waiting, the time the autoscaler needs and the first measurement; several can take longer than the 15 minutes that `wake` waits.
- An autoscaler that removes an empty node soon can take the first of several before the last one came.
- For a workload that fits no kind of node, the request stays until somebody who fits waits; for one whose volume is bound where no node can come, until it no longer waits.

### Runs in the queue

A [run](api.md#run) that is made suspended waits in the same line: the same order of environments, slots, room, turns and request for a node. It asked at the time in the annotation `ploceus.dev/wake-requested`, or else when its Job was made. It waits for no infra, so it also starts in an environment that sleeps. The runs of one environment start after its workloads, in the order in which they asked.

- The waker reads the Jobs once a round. When it can't, the workloads still wake, and one that waits for room can still get [another node](#a-full-cluster) asked for. A request that stands isn't taken back then because nobody seems to need it: a run may. A new node that is measured, or `wake.maxNodes`, still ends it.
- It releases a run by one patch, which ends the suspension. What the run asks of a node is what its Job says: a container without a memory request counts as 512 MiB.
- A released run takes a slot and its memory until its pod is ready or it is over, at most ten minutes. Once the waker sees the pod ready it takes `ploceus.dev/waking` off, so a run whose command ended while its pod goes on holds nothing. One whose command ended before the waker saw that holds them for the rest of the ten minutes.
- One with no active pod 30 seconds after the release holds neither, as the quota refuses its pod; it counts again when the pod comes within the ten minutes.
- Why it waits is on the Job, in `ploceus.dev/wake-message`.

## Measured memory

Requests are often missing or wrong. The waker looks every minute at what each container uses and remembers the highest value on the workload.

- The queue counts with the owner's request or the measured value, whichever is higher.
- A container without a request gets one at its next start; a sidecar doesn't.
- A request that you wrote is never changed.

`PLOCEUS_MEASURED_REQUESTS=off` on the waker stops the filling in.

## Sleeping and deleting

The **janitor** runs every ten minutes. It puts idle environments to sleep, which sets replicas to zero and keeps the volumes. Deletion takes two steps: it writes down a date, and deletes only when that date passes without any use. `never`, for sleeping or for deleting, is no period that can pass: with it nothing is announced or deleted. Before it sleeps, announces or deletes, it looks for a [run](api.md#run) there: a Job with the label `ploceus.dev/run` that hasn't ended and was made less than 24 hours ago. One that goes on is written down as a use; when the Jobs can't be read, nothing is slept, announced or deleted there. Each of its calls ends after 30 seconds, so a read without an answer stops and deletes nothing in that environment, the others are still handled, and its Job ends after half an hour at the latest.

The last use and the date are in the ConfigMap `ploceus-activity`, which people in the environment can write. A record that is missing, unreadable or `immutable`, a last use more than an hour ahead of the clock, and one of more than an hour before the environment was made, lead to no deletion. The page and `ploceus env list` judge by the same function as the janitor and say that such an environment can't expire. A clock that is off by up to an hour counts as use. The server judges by its own clock; a laptop asks that of the cluster when something looks ahead by its own.

To delete, the janitor reads the policy, the Namespace and the record again, decides again, and then:

1. Claims the record with one patch on the `resourceVersion` that it read: the key `deleting`, with the time.
2. Deletes the namespace only with the `uid` and `resourceVersion` that it read before the claim. A change of the Namespace since then, or another one of the same name, leaves it.

Whoever uses an environment writes the record and reads the answer to that write. The API server puts the write and the claim in one order: either the answer holds the claim, and the use is told that the environment is being deleted, or the claim is made on a `resourceVersion` that is gone and fails. A claim counts for an hour, on either side of the clock of the cluster. An older one, one further ahead or one that can't be read keeps nobody out: the next use takes it away. A use of an environment that is being deleted and has no record any more, by the janitor or by hand, is told the same.

When the deletion fails the janitor gives the record back: it takes the claim and the announcement off and leaves the last use, so the next round decides anew and announces before it deletes. Without an answer from the API server, or when the janitor stops in between, the claim stays for the next round, which gives it back before it decides anything. Nothing is ever deleted on a claim that a round finds. A claim of the last two minutes is left as it is, as another run of the janitor can still be deleting on it. Where the janitor never deletes, the page says so and not "Being deleted"; on a record that is `immutable`, "Extend" makes it anew once those two minutes are over.

The list of environments reads the namespaces, the policy, the times of the values and all `ploceus-activity` ConfigMaps, one call each, and the volumes of each environment with an announced deletion. Age, last use and the date on which an unused one is deleted come from those, so fifty environments cost no more calls than one. The date is that of the janitor's decision, taken step by step from now.

When this happens is a policy in the ConfigMap `ploceus-policy`, which a cluster admin writes with `ploceus policy set`, and the server for a global admin, on the `resourceVersion` that it read. `ploceus restore` writes it too, and makes it when it isn't there. The server can't make it: the chart does, without data, which is the default.

The times that the values of the chart give are in the ConfigMap `ploceus-defaults`, which only the chart writes. Each wins over the one in `ploceus-policy`, before anything is read of that one. The same object holds the [standard limits of the teams](guide.md#standard-limits), which the server reads beside the people, and the [organisations of the catalog](#the-catalog-of-the-organisations). Without the object the values give nothing. A name in it that this version doesn't know is passed over. The server and `ploceus policy set` write only the other times, with the same merge patch.

When the janitor can't read one of the two, it does nothing. It reads both and the activity again right before it deletes.

## The catalog of the organisations

A loop of the server looks every 15 seconds which organisation is due, among those of `ploceus-defaults` (`catalog-organisations`) and those that teams chose (the entry `catalog` of `team-<name>`), each once:

| Turn | |
|---|---|
| First | one that was never asked, of the values before those of teams |
| Then | the one whose last read or try is longest ago |
| After a new one of a team | a due one of the values, so that new choices can't keep the default from being read |

A list stands for 10 minutes, or 90 seconds for each question of the last full round when that is longer. Where teams chose others, a list of the values stands as long as half of the limit allows. A list takes the place of the one before only when all its pages came. One that nobody names any more is forgotten.

What a team gets is worked out at each question: the entries of `ploceus-catalog` that name it, and its choice or the default. Names are judged among those, so the same name can be two repositories for two teams. A deploy takes the entry that the team of the environment gets; the page sends the address it showed, and the server refuses another one.

| Limit | Value |
|---|---|
| Questions to GitHub | at most 40 in any hour |
| `x-ratelimit-remaining` of 20 or less, a 403 or a 429 | nothing is asked until `x-ratelimit-reset` or `retry-after`, at least a minute, at most an hour |
| Another failure | that organisation again after 5 minutes; 404 is an answer: an empty list |
| Pages | 10 of 100 repositories, each at most 8 MiB and 20 seconds; no redirect is followed |

The lists and the count of questions are in memory only, so a restart forgets both; what GitHub says it has left is what holds then. No request waits for GitHub. Only the address `https://github.com/<organisation>/<name>` is ever made, never one of the answer.

## The limits of the server

| Limit | Value |
|---|---|
| Connections on port 8080 | 512 at once; the next one waits |
| Reading a request, body included | 15 seconds; 5 for its headers |
| A connection without a request | closed after 60 seconds |
| Headers | 64 KiB |
| Writing an answer | none: making an environment takes minutes |
| Sign-ins at the provider | four at once; one that finds no turn waits up to 5 seconds, then gets 503 |
| Changes in progress of one person that the audit log records | 20; one more gets 429 |

Port 8081 answers `/healthz` for the readiness probe and nothing else, so that the server stays ready when port 8080 is full. Both listen only once the policies of the API server are seen to refuse, and either one that fails ends the server.

Without usable settings the server doesn't know its address. Whatever the host and the sender, `GET /` then gets a fixed page that says sign-in is off, with 503, `GET /style.css` and `GET /icon.svg` get the files that it uses, and everything else gets 503 and one line: neither the page nor the API is reached.

The server answers at the address of its settings. When that is a loopback one, everybody who reaches it shares one place and `X-Forwarded-For` isn't read. When it has a name for a host, only that host and port are answered, a sender is the last value of `X-Forwarded-For`, which Traefik writes (for IPv6 its /64), and one in `network.pods` or `network.inside`, or that can't be told, gets 403.

On the local cluster the address is open while [local/address.yaml](../local/address.yaml) is applied: an Ingress in `ploceus-system` for the one host to the Service `server`, and a NetworkPolicy that lets the pods of Traefik reach port 8080. `local/up.sh` applies it when nothing is in the way and removes it when something is: the setting, then the policy, then the Ingress when opening; the reverse when closing. The stand-in's `login.address` is the named one while open and the loopback one while closed.

The chart opens nothing unless `page.open`, which renders the same two objects from [page.yaml](../platform/chart/templates/page.yaml): for the host of `login.address`, on `websecure` with the certificate of `page.tls`, and for the ingress controller of `ingress`.

## The audit log

The server writes an entry before a change and writes it again with the outcome, and without the first write nothing changes. Each call that writes or tidies the log ends after 30 seconds: a first write without an answer counts as none, though its entry can stand there on `asked`. One person has at most 20 such changes in progress: one more gets no entry and changes nothing, so that what one person asks at once can't move the ring on. The entries are keys in a ring of sixteen ConfigMaps in `ploceus-system`, 500 in each, or fewer when they pass 768 KiB, and the next one is emptied when the current one is full. A choice of repositories stands in its entry as a whole, up to 32 KiB, and so do the repositories that a clean-up deploys again, unless it was refused. A ConfigMap whose newest entry is older than 90 days is emptied too. Each entry also goes to the output of the server.

The page reads the ring in one call for everybody who asks at that moment. The server lets each entry through by the right of who asks, then filters and cuts, so an answer never tells how many entries it leaves out for want of a right.

## Signing in

The page asks the server to start. The server makes a key, gives it to the page, and gives the address of the provider with a `state` and a PKCE challenge that both follow from the key. So it keeps nothing: the code that the provider sends back counts only together with the key of the tab that started, and a link that somebody else made signs nobody in. The provider sends the code to the address of the settings, whatever the request says.

With an OpenID Connect provider (the setting `issuer`) the server first reads its discovery document, whose `issuer` must be the setting as written, and keeps it for 5 minutes. The address it gives the page also has a `nonce` that follows from the key. The server exchanges the code at the token endpoint and reads who signed in from the ID token in the answer: `iss` is the setting, `aud` the client ID and nothing else, it hasn't expired (one minute of difference between clocks counts), and the `nonce` is that of this sign-in. Its signature isn't checked: the token comes straight from the provider over TLS. A person is the issuer and the `sub`. Without a global admin of that issuer the sign-in still runs, writes nothing, and answers with the `people add` command.

With GitHub the server exchanges the code, asks it for the number and the name of the account, and drops the token of GitHub. A person is the provider and that number; the name is only shown. Somebody unknown is written down as waiting, at most 50 at a time.

```
first sign-in ──► waiting ──► approved          (an admin, or "ploceus people add")
not on the list ──────────► approved          (a global admin by name, or "ploceus people add")
                  may ask who they are,
                  pick a team and sign out
```

| From | To | How |
|---|---|---|
| not on the list | approved | a global admin, by name |
| waiting | approved, refused | a global admin, or an admin of the team asked for |
| waiting | blocked | a global admin |
| waiting | gone | 14 days after asking |
| refused | approved, blocked | a global admin |
| refused | gone, may ask again | 14 days after the decision |
| approved | blocked | a global admin |
| blocked | approved | a global admin. Never by itself |

Gone counts from the moment it is read, by the clock, so nothing has to run for it. The object is removed by a later first sign-in, at most 20 at a time and only as it was read. A request whose time can't be read is gone; a refusal whose date can't be read stays.

Everything that is written about people goes through one lock, `changing` in `internal/people`, as the server is one process. Each call of the server about the people, and each call of a change for the page, ends after 30 seconds, so one that hangs doesn't keep the lock; a change whose write ended so is answered with 504 and stays `asked` in the audit log. Not so for the write of a binding: no other one is written under that lock after it, the answer names what is left, and the loop writes it. Each holder asks Kubernetes several things, so it is a queue with rules:

- A person, by their key, has one place: they hold the lock or are queued for it, and two more wait outside for at most 5 seconds. Over that the server answers 429 and has changed nothing; the audit log has what was asked of a route that it records, and that it failed. A laptop asks for one key at a time, so two terminals and a page stay under it.
- What takes something away (a block, a refusal, the removal of a global admin, a drop or a demotion in a team, taking a share back) is queued ahead of the rest and has a place of its own, so it waits for the holder and for others that take something away. After four of them one of the rest goes.
- The wait ends with the request. From the first write on a change finishes, and a first sign-in from when its request is in the audit log. What follows a change, such as the bindings and the clean-up after a block, is never refused. It takes the person's place too, next in line, so however many requests of theirs keep coming, they never have two turns in a row in one part of the queue while somebody else waits there.
- The loops of the server are queued with the rest, and never refused.
- What is kept of the people refuses first, without the lock: a sign-out of a session that is gone, and a key for who may not have one.

A decision is made on what is read right before the write: who decides still has the right, about the team that is written, and a global admin is left, as nobody blocks themselves. A block removes the entry in `admins` first, then writes state and sessions in one patch.

The global admins are the entries of the ConfigMap `admins`, which count for who is approved and of the provider that signs in. The first is named by who installs: with `ploceus people add --admin`, or by the setting `login.admin`, which the server looks at every 5 seconds with the settings as mounted and the people as kept. Only while no global admin of the provider counts, nothing of the people is passed over, every environment of a person has that person on the list and `admins` isn't missing beside others who are approved, does it take the lock, and decide on what is read there as `people add --admin` does, with `installation` as who decided; a blocked or refused account is left as it is. After that they appoint and remove each other on the page. A removal is one write of that object with the version that was read, refused when no other one counts, so of two who remove each other one stays.

`ploceus restore` writes beside the server, so only `resourceVersion` keeps the two apart. It plans once for what it shows; on a conflict it plans again and keeps only what that first plan gave. It reads and plans everything before the first write. It writes `admins`, then the teams, then the people, the blocked first, then `ploceus-policy`, then `ploceus-catalog`, which gives source and comes last, one write for each object. The last two carry the version of the first look, and on a conflict aren't tried again. The object of a person turns on their roles and their right at once. Who is approved and gets more has their object written after the teams too, on the version that was read, with nothing changed in it: so a block meanwhile ends that write. Who was let in by the first plan and is blocked or refused by the second loses what this run wrote for them; who was to get more and is blocked by then gets back what the first plan saw. That is written also when the second plan refuses the rest. Patches go to `kubectl` on stdin, as an argument has a limit. After each write of the people it asks `Directory.Closes` of every environment, and refuses before the first one when an owner that the file doesn't block would be cleaned up.

A team is a ConfigMap `team-<name>` with an entry for each person, by their key, so "one admin remains" is one write. A role counts only for who is approved. A block of who isn't approved takes their entries away, so that no unblock makes them count. What somebody who waits asks for is a field of their ConfigMap; an approval is for the team that the admin saw, compared with that field. It writes the entry of the team first, then takes the entries in other teams away, then writes the person: stopped in between, they still wait, and approving again finishes it.

Letting somebody in by name is two requests of a global admin. The first only reads: the server asks the provider of the settings, at its API and without a token or secret, for the number of a name, and gives up after 10 seconds or when who asked hangs up. An OpenID provider has no such question. The second names the number and the name that were shown, never a provider, and decides as `ploceus people add` does, by the same function, with the admin as who decided: the team first, then the entries in other teams of who wasn't approved, then the person.

An environment that the server makes has the labels of its person and its team on the Namespace, which the server makes with `kubectl create`, so of two at once one gets it. Making it again never writes the Namespace. Making one that exists applies the rest, for the same key and team only. The Namespace is made, and a team is removed, under the lock of the changes of people, each on what was just read, so no environment lands in a team that has gone. Waiting for variables comes after the lock is let go. A team stays while any namespace has its label.

The limits of a team are the entry `limits` of its ConfigMap, which one function checks where it is written and where it is read, and the entry `no-limit`, the names of the limits it has none of on purpose. The standard of the values of the chart is in the ConfigMap `ploceus-defaults`, under `team-environments`, `team-memory-gi`, `team-sleep-after` and `team-delete-after`. Every read of the people asks for it beside their list, so each user of a limit gets what holds, merged in one place. That read never fails for it, and never takes no answer for no standard. The server counts the namespaces with the label of the team, asked anew, under that same lock: right before it makes the Namespace of a new environment, and before it gives one to another team. So of two who take the last place, the second counts the first. A limit that can't be read, or a list that fails, gives nothing new and takes nothing away.

The limits on time are asked where times are written, and nowhere else: when the server makes an environment, and for `times` and `persist`. Those two run under the same lock, on the Namespace and the people as just read, record a use first, as `extend` does, and patch the Namespace with its `resourceVersion`. The times are the annotations `ploceus.dev/sleep-after` and `ploceus.dev/delete-after` that the janitor reads, which nobody in the environment can write. So the janitor knows no limit, and a lower one stops and deletes nothing.

The limit on memory is `limits.memory` in the ResourceQuota `ceiling` of each environment, which the template of an environment never names, so an apply leaves it. The server writes it when it makes or opens an environment. A loop brings it to the rest: every 15 seconds it takes the people from what it keeps of them, lists the namespaces and the quotas of that name once, and writes where they differ, at most ten at a time, with the `resourceVersion` and without the lock. One that fails ranks after those that didn't. It marks what it wrote with the annotation `ploceus.dev/memory`, and takes a limit off only where mark and value still match. A value without the mark that is less than the limit stays.

A person in the state `blocked` or `refused`, or in one that means nothing, gets no session. Who waits or is approved gets a session: random, and kept as its SHA-256 hash in the ConfigMap of the person in `ploceus-people`. The server reads that list at most every two seconds, and after a change of its own it reads again: an answer to a question from before the change is thrown away.

A command line signs in through a page that is signed in. A session has a purpose: that of a page, a code, or a terminal. Only a page makes a code, only a terminal gets a key.

```
 ploceus login                    the page, signed in                   server
 secret, listens on 127.0.0.1
 challenge = base32(sha256(secret))
 shows its first 8 ──opens──► #/terminal/<challenge>/<port>/<machine>
                              person types them ── POST /api/terminal ──► a code: one minute, tied to the challenge
 ◄── http://127.0.0.1:<port>/?code=…
 POST /api/terminal/session {code, secret} ───────────────────────────► the code becomes a session of 12 hours
 ◄── session, address and authority of the cluster
 kubectl ─► ploceus credentials ─► the kept key, or POST /api/key ────► a token of person-<key>, one hour
```

The command reaches the server at the address that it was given or kept, else at that of the local cluster, or with `--addr` by a port-forward, and keeps which in `login.json`: a session is never sent the other way. The kubeconfig is made from what the server says of the cluster.

The code goes to this machine only, and is useless without the secret, which never leaves the command. Anybody can send a code, so a wrong one is refused from what is kept of the people, without a lock or a write. A key is a token of the ServiceAccount `person-<key>` in `ploceus-people`, made under the lock of the changes of people and on what was just read. A block, and the logout of a terminal, remove that account right before they write the person, in the same lock: its tokens end with it, and stopped in between, the person is still in and the same is done again. `ploceus credentials` keeps the key and asks for a new one five minutes before it ends, one program at a time. It gives it only for the cluster of the sign-in that the key is of: `kubectl` says in `KUBERNETES_EXEC_INFO` what address and certificate it talks to, and typed by hand, or with a kubeconfig that doesn't have `kubectl` say it, `login_key.yaml` in the folder counts instead. So a `kubectl` that runs on while somebody signs in at another cluster gets no key of that one.

A command takes the file `<namespace>.yaml` when there is one, else `login_key.yaml` with that namespace. A deploy without a file asks the server, `GET /api/me`, whether who signed in is a global admin, and writes a kubeconfig with the key and the address for the toolbox into a folder of its own. The container gets the folder, as a file that is mounted alone stays the old one. While it runs, the deploy replaces the file once the key has less than five minutes left, and a new key comes together with who it is of, from one reading of the sign-in; a sign-in at another cluster gives it none. `kubectl` reads the file at each call, so the next command has the new key.

The bindings are written right after a change of a role, a team or a share, by the request that made it. A loop in the server repairs them: every five seconds it lists the namespaces and the bindings of that name once, takes the people from what it keeps of them, and writes where they differ, at most ten at a time under the lock of the changes of people, on what was just read. What takes a right away goes first. In doubt about the people as a whole it writes and deletes nothing; a person or a team that can't be read gets what `May` says. A clean-up removes the binding and it is written again after opening. A loss that couldn't be written fails no change: the answer names the environment. Once a minute the loop removes the accounts of who isn't approved.

## A service on your laptop

`run --replace` puts a small **relay** where the service was, and starts your command only after the old pods are gone. Your machine then renews a lease every ten seconds. Without a renewal for 60 seconds, the waker brings the original back; before that, after 45 seconds, your machine stops its own copy. A program that your IDE started is not Ploceus's to stop, so without a command it closes the connection to the environment instead.

## Between environments

The NetworkPolicy `ploceus-environment` lets the pods of an environment in from the same environment and from the ingress controller: the pods of `ingress` of the chart, by default Traefik of k3s. So another environment reaches it only through an address. `connect` and `run --replace` go through a port-forward, which the policy doesn't apply to. Shared infra has no such policy: every environment reaches it. The server has that setting in `PLOCEUS_INGRESS`; `ploceus env create` reads it from the ConfigMap `server-deploys`, and makes no environment when it can't. Making an environment again brings the current one.

The addresses where a cloud answers its machines are [closed](guide.md#closed-for-other-environments) for everything that people run, and with `network.machine` in the chart so is the way around the ingress controller by way of the machine the cluster runs on. Policies only add up, so no rule that lets out holds them: the NetworkPolicy `ploceus-machine` of every environment, one of that name in `ploceus-shared` from the chart, and `buildkit-machine` for the builder, whose address the `RUN` steps go out with, all have the same `spec`. It lets out to every pod, as some network engines don't count pods as addresses; to IPv4 without those addresses; to IPv6 without them, only without `network.machine`; and with `network.dns` to those addresses on port 53. `builds` in `ploceus-builds` leaves out the IPv4 addresses and lets out nothing over IPv6, and `builds-machine` adds the other ports of the machine. The list is in `internal/machine` and in the chart, and a test holds them equal. The server writes `ploceus-machine` when it makes or opens an environment, and a loop brings it to the rest: every 15 seconds it lists the namespaces and the policies of that name once, and writes where one is missing or differs, replacing the whole `spec`. It logs every write. An environment that is being deleted is left alone.

## Permissions

The page of the server needs no rights of a person in Kubernetes: the server has them, and decides by itself what a signed-in person may. Each row of its [API](api.md) names a right, and one table ([may.go](../internal/people/may.go)) says who has it, from the roles in teams and the labels of the environment. The keys in the annotation `ploceus.dev/shared-with` of its namespace may change it too, while they have a role in its team. Only the server writes that annotation, with the `resourceVersion` that it read, under the lock of the changes of people: an account inside the namespace, admin there included, can read its Namespace and not write it. The right is asked before a change, and again after it waited its turn. [The guide](guide.md#who-may-do-what) has the table.

[Kubernetes says the same](guide.md#in-kubernetes) about who may change an environment: in every open one, the RoleBinding `ploceus-people` gives the ClusterRole `admin` to the accounts `person-<key>` of exactly those people. `Directory.Changers` asks `May` for every account, so there is one table.

An environment with a person has no account `developer`: the template leaves it out by the label of the Namespace. Where an older version made it, the repair lists the bindings of that name over all namespaces and removes the account, then the binding, each by its UID. It goes by the Namespace alone, so it also works while there is no global admin.

| Who | May |
|---|---|
| Developer | manage their own namespaces, use the shared infra. In an environment with a person [less](guide.md#what-cant-be-made-in-an-environment-with-a-person) |
| Waker, janitor | scale workloads and keep notes on them, among them the placeholder that asks for a node, read the load of nodes, list storage classes, CSI nodes and volume attachments to count the [disks](#disks) of each node, list Ingresses and Services to know which hosts sleep, delete expired environments. Both may list and patch Jobs: the waker releases runs, the janitor sees whether one goes on. RBAC can't narrow that by label, so the patch reaches every Job of the cluster. In `ploceus-system` the janitor reads the policy and the times of the values, makes, changes and deletes the Ingress `door`, and patches the ConfigMaps `ploceus-door-hosts` and `ploceus-door-asks`. They can't read pods or secrets |
| Door | get the ConfigMap `ploceus-door-hosts`; get and patch `ploceus-door-asks`; nothing else, and no Ingress. It can't list Secrets or ConfigMaps. The page wakes no environment by itself: it writes the one ask that the waker carries out |
| Copies of the backup | list the people and teams in `ploceus-people`, hashes of sessions included; list every namespace and the record of repositories of the environments; read the namespace `ploceus-people`, the catalog, the policy, the times of the values and the record of the shared infra; get and patch its note `ploceus-copies`. Like every account connect to the shared infra. No secrets |
| Webhook | fill in Ingress hosts and the storage class of volumes, add `NET_RAW` to what the containers of a new pod drop, and refuse a NetworkPolicy that lets out to a closed address |
| Server | read and write the people and the teams in `ploceus-people`; make, list and remove the accounts of people there, and keys of an hour for them; list, make, change and delete the binding `ploceus-people` of environments; list the bindings `developer`; list the policies `ploceus-machine` of environments; list, make, keep and delete environments; in an environment, read workloads, pods, logs, events, Ingresses, volumes and the notes of Ploceus, change and delete workloads, delete pods, bindings and accounts to clean it up, apply what an environment is made of, keep the record of its deploys, and make its deploy account admin there. No secrets. A policy of the API server keeps it to environments. In `ploceus-probe`, which runs nothing: ask for a token of `default`, remove the binding `ploceus-server` and the NetworkPolicy `ploceus-machine` there and make ExternalSecrets, Services and Ingresses, to see that the policies refuse; in `ploceus-probe-closed`, which holds nothing either, make ConfigMaps, to the same end; in `ploceus-probe-pods`, where a quota lets no pod be made, make pods, to the same end. In `ploceus-builds`: make and remove Jobs and the accounts they run as, and read their pods. In `ploceus-system`: read and patch the policy, read the times of the values, read the catalog, read the note of the copies `ploceus-copies` and write nothing there, and read and write the sixteen ConfigMaps of the audit log |
| Job of a deploy | admin in its one environment, and like every account connect to the shared infra |
| Job of the shared infra | `admin` in `ploceus-shared`, nothing elsewhere |
| Signed-in person | like every account connect to the shared infra, and `admin` in the environments that they may change. They can't read the people |

Policies of the API server limit what rights can't say. Two keep the server to environments, and let it change the person of one only while it is closed. One keeps it, in `ploceus-people`, to accounts named `person-` and 20 hexadecimal digits, and to keys of at most an hour. A binding named `ploceus-people` gives `admin` to accounts `person-<key>` of `ploceus-people` and nothing else. In a namespace with the label `ploceus.dev/person` the server writes no binding `developer` and names no account `developer`. Three match every namespace with the label `ploceus.dev/person`: only the kubelet gets tokens there, bindings are for accounts of the same namespace, and ExternalSecrets name only the store and keys of the settings, which the chart writes into the policy. An update that leaves the `spec` of such an object as it is always passes, so External Secrets can take its finalizer off. The server answers only after each policy refused a request; for those three it asks in `ploceus-probe`, a namespace with that label in which nothing runs. Without External Secrets and without a `secretStore` in the settings, the policy for External Secrets is passed over.

The seventh, `ploceus-closed`, matches every namespace with the label `ploceus.dev/closed`, whatever its value, and every object in it that is made or changed, subresources too. It refuses who doesn't have the same right in the whole cluster: controllers, the scheduler, External Secrets, the janitor, the waker and cluster admins go on, and so do the kubelets. The server writes there only what a clean-up and opening take and the binding `ploceus-people`, each named in the policy, whatever its rights. Deleting is not refused, and neither is `exec` or a port-forward. The server asks for this one in `ploceus-probe-closed`.

The eighth, `ploceus-services`, holds in every namespace with the label `ploceus.dev/env`, with or without a person, and for everybody: a Service that is made or changed [reaches no further than its environment](guide.md#how-far-a-service-reaches). An update that gives it no other type and no new address in `externalIPs` passes, so a controller can take its finalizer off an older one. Where it holds is said by two bindings, one for the environments and one for `ploceus-probe`, where the server asks for it: with the label of an environment, that namespace would be one.

The ninth, `ploceus-ingresses`, holds where that one does and in `ploceus-shared`, with three bindings of its own: an Ingress that is made or changed there [names only hosts of its environment](guide.md#which-hosts-an-ingress-takes). One label that ends on `-<environment>.<domain>`, compared as text; the domain is written into the policy by the chart. That two environments never share such an ending is not for the policy: no environment is made whose name ends another one after a dash. An update that leaves the `spec` and the annotations of Traefik as they were passes. The server asks for this one in `ploceus-probe`: rights are checked before policies, so it may make Ingresses there, in a namespace that runs nothing.

The tenth, `ploceus-pods`, holds in every namespace with the label `ploceus.dev/env` and in `ploceus-shared`: a new pod, and a debug container that is added to one, [drops `NET_RAW`](guide.md#what-a-pod-may-not-do) or `ALL`, and adds neither. The webhook writes that drop first, for every container, init container and new debug container; the policy refuses what didn't pass it. Debug containers that are there are left alone, as the API server refuses any change of one. As the webhook fails closed, no pod of an environment is made while it is away; what runs goes on. The server asks for this one in `ploceus-probe-pods`, a namespace with Pod Security `baseline`, as `restricted` would refuse the pod first. Its quota of no pods is asked after the policy, so nothing can run there.

The eleventh, `ploceus-machine`, holds where `ploceus-pods` does, and in `ploceus-probe`: the NetworkPolicy of that name is changed or deleted only by who has that right in the whole cluster, and changed by the server, which puts it back. It goes by the object, as a deletion of all policies at once names none. The server asks for it in `ploceus-probe`, which has such a policy.

The webhook judges every NetworkPolicy that is made or changed in an environment or in `ploceus-shared`, after everything that changes an object: a rule of `egress` that lets out to a [closed address](guide.md#closed-for-other-environments) is refused, whoever asks and whatever `policyTypes` says. The policies of the server pass because they leave the list out. An update that leaves the `spec` as it was passes, so a finalizer can come off an older one. What it can't read it refuses, and while it is away no such policy is made or changed. It is Go and not CEL, whose functions for addresses are newer than the oldest supported Kubernetes.

`ploceus server check` reads, with the key of a cluster admin, whether these policies are there and deny, and what an address of the server can't live with: [what it names](guide.md#what-is-in-the-way-of-an-address). It says the rules of `ploceus-ingresses`, `ploceus-services` and `ploceus-pods` once more, in `internal/address`: a change of one of them goes there too.

The webhook writes no host on an Ingress that is being deleted: after a change of the domain that would change its `spec`, which the policy would then judge as a whole, and its finalizer could never be taken off.

A clean-up is the label `ploceus.dev/closed` with a value that the server writes and takes further, every five seconds: `cleaning`, then `settling`, then `clean`. Each step can be repeated, so a restart or a failed call changes nothing. The order:

| | |
|---|---|
| 1 | the label `cleaning`, with when and by whom. From here the API server refuses whatever is made there |
| 2 | the server checks that it does, and notes the account `default`, the repositories that ran and the chart of the infra. The activity record is made anew |
| 3 | its Jobs in `ploceus-builds`, then workloads, leaving what they own, then pods, then ExternalSecrets, PushSecrets, bindings and accounts. Each object by its UID |
| 4 | nothing is left: the records are deleted and made anew, and the label says `settling`. The volumes of runs, which `ploceus-repos` owns, go with it |
| 5 | 15 seconds later, as the API server keeps a token for 10, everything is read once more: `clean`, or `cleaning` again |
| 6 | opening reads it all once more, makes the environment from its template while it is still closed, and takes the label off last |
| 7 | of a Redeploy: a Job for each noted repository, one after the other |

A Redeploy notes what to deploy again on the Namespace as `ploceus.dev/redeploy`, a line of name, ref and address each, in the write of step 1; the address is that of the catalog, as looked up like that of a deploy. The note outlives opening. It isn't in the backup: it is work in progress. Only a request of a person starts its deploys, no loop: opening with `deploy`. For each line the server reads the Namespace and the people again, starts the Job outside the lock, after an entry `deploy` of the audit log, and takes the line off by `resourceVersion`. It stops when the environment is closed again, the note is gone or who asked lost the right. A refusal takes the line off too; any other failure leaves it. Stopped between the Job and the write, a line is tried again, which the record of the running deploy refuses, and once that deploy succeeded the record of what was deployed; so does a deploy by hand since the clean-up. Every clean-up replaces the note or takes it away, and a request without a list takes it away also while one runs; giving, a takeover and opening without `deploy` take it away.

The same loop starts one by itself, with `-` as who asked: for an open environment with a person and a team whose owner is `blocked`, or `approved` and without an entry in the team and no global admin. Whatever is in doubt closes nothing. The loop asks what is kept of the people, and only for what that names it reads again under the lock of the changes of people, with the `resourceVersion` of the Namespace, and writes. A block and a removal from a team call the same function right after their write. A pass deletes at most 200 objects of one environment.

Giving an environment to somebody is two writes on its Namespace, under one lock of the changes of people: first the clean-up starts, as above, unless it runs or is done; then one write on what the first one gave sets the labels of person, team and owner and takes the annotation of sharing away. The policy lets the server change the person of a closed environment only, so it is never open and of the new person with what was left in it. Stopped in between, it is closed and of who had it, and giving it again writes what is left. When the clean-up had begun before, the activity record is written before the second write, so that no announced deletion stands; a clean-up that starts renews it by itself. A conflict with the loop reads and decides again. Before anything is written, the server reads the team, the person and its own binding.

A list that can't be read never counts as empty. The binding `ploceus-server` stays only when it gives the role of the template to the server and nobody else; another one is named, not deleted, and the environment doesn't get clean. The next deploy of infra removes the history of its Helm release before it asks Helm anything.

The exact rules are in [platform/chart/templates/](../platform/chart/templates) and [env.yaml.tmpl](../internal/lifetime/env.yaml.tmpl). [SECURITY.md](../SECURITY.md) lists what to know before you use it.
