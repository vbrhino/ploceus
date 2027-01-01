# The API

The web UI asks it: on your machine on `127.0.0.1` only, and at the server at its [address](guide.md#the-address-of-the-server), or through `ploceus ui --cluster` while that is closed; the code is [internal/api](../internal/api).
A POST carries the header `X-Ploceus: 1` and a JSON body whose `action` picks the row; a field that the row does not list is refused.
An error is its reason as plain text: 400 for a request that is refused, 403 without the header, for another host, for an environment that the server in the cluster may not look into, or for what the row's right doesn't give who asks, 404 for a job, a repository to deploy or, on the server, a person or an environment that is not there or that who asks may not see, or, for a global admin, a team that is not there, or for the log of what has no pod, 409 for what is blocked or busy, or what the server can't do and somebody does on their own machine, 429 when too many requests of one person wait to be written down, so that nothing was done and asking again in a moment is the way, or when one person has 20 changes in progress, or when too many sign-ins or requests of one place came in, 501 when the server can't tell a command line where the cluster is, so that waiting doesn't help and its code stays good, 503 when too many sign in at once, or when the server in the cluster can't write its audit log, so that it changes nothing, or when it doesn't know the repositories of the [organisations](guide.md#repositories-of-organisations) yet, 504 when the cluster didn't answer a change in time, so that the change may have arrived, and 502 for everything else.
That last one is a failed cluster or tool, but also some mistakes of who asks, such as a malformed namespace when an environment or its logs are read.
On the server, every change of a row marked `changes` is in the [audit log](guide.md#one-address-for-a-team).
On the server, the marks of a row name who has the right that it takes, as [the table in the guide](guide.md#who-may-do-what) calls them: the first of its columns that has it, and `each` for whoever is approved, about what they may see. `may.go` in [internal/people](../internal/people) decides it. On your own machine, rows take none.

<!-- generated from internal/api: don't edit below -->

| Path | Action | Input | Answer | Marks | What |
|---|---|---|---|---|---|
| `GET /api/place` |  |  | [Place](#place) | anybody | Where this runs, and what works there |
| `POST /api/login` |  |  | [SignIn](#signin) | anybody | Start a sign-in: the address of the provider, and a key that the browser keeps |
| `POST /api/session` |  | body `code`, `state`, `key` | [Session](#session) | anybody | End a sign-in with what the provider gave: the token of a session |
| `POST /api/signout` |  |  | [Ended](#ended) | signed in | End the session |
| `POST /api/terminal` |  | body `challenge` | [Code](#code) | each | Say yes to a command line, on the page: a code that is good for a minute |
| `POST /api/terminal/session` |  | body `code`, `secret` | [Terminal](#terminal) | anybody | Trade a code and the secret of its command for a session of 12 hours |
| `POST /api/key` |  |  | [Key](#key) | each | A key for Kubernetes that lasts an hour, for the session of a command line |
| `GET /api/me` |  |  | [Me](#me) | signed in | Who is signed in |
| `POST /api/me` |  | body `team` | empty object | signed in | Pick the team that you ask for, while you wait |
| `GET /api/people` |  |  | list of [Applicant](#applicant) | team admin | Who waits to be let in, the longest first; a team admin gets who waits for their teams |
| `GET /api/people/decided` |  |  | list of [Applicant](#applicant) | team admin | Who doesn't wait: approved, refused and blocked, by name; a team admin gets who has a role in their teams |
| `GET /api/people/account` |  | query `name` | [Account](#account) | global admin | Which account a name is at the provider, before it is let in; nothing is looked up at an OpenID provider |
| `POST /api/people` | `add` | body `number`, `login`, `team` (may be left out) | [Added](#added) | changes, global admin | Let in by its number an account that need not have signed in, with a role in a team when one is named |
| `POST /api/people/{key}` | `approve` | path `key`; body `login`, `team` (may be left out) | empty object | changes, team admin | Let in who waits or was refused; a team admin only who waits for their team |
| `POST /api/people/{key}` | `refuse` | path `key`; body `login` | empty object | changes, team admin | Refuse who waits; they can ask again after 14 days; a team admin only who waits for their team |
| `POST /api/people/{key}` | `block` | path `key`; body `login`, `confirm` | [Reach](#reach) | changes, global admin | End the sessions of a person and let them in no more; confirm repeats their name |
| `POST /api/people/{key}` | `unblock` | path `key`; body `login` | empty object | changes, global admin | Let in who was blocked |
| `POST /api/people/{key}` | `appoint` | path `key`; body `login`, `confirm` | empty object | changes, global admin | Make somebody who is approved a global admin; confirm repeats their name |
| `POST /api/people/{key}` | `dismiss` | path `key`; body `login`, `confirm` | [Reach](#reach) | changes, global admin | Take the right of a global admin away, one always remains; confirm repeats their name |
| `GET /api/audit` |  | query `environment`, `person`, `since` | [AuditLog](#auditlog) | team admin | The audit log of the server, newest first: who asked for which change; a team admin gets what is of their teams. A filter that is empty lets everything through |
| `GET /api/teams` |  |  | list of [Team](#team) | each | The teams that you are in, with who is in them; a global admin gets every team |
| `POST /api/teams/{team}` | `make` | path `team`; body `person`, `login` | [Reach](#reach) | changes, global admin | Make a team, with its first admin |
| `POST /api/teams/{team}` | `admin` | path `team`; body `person`, `login` | [Reach](#reach) | changes, team admin | Make somebody an admin of a team; a team admin only who is in it |
| `POST /api/teams/{team}` | `member` | path `team`; body `person`, `login` | [Reach](#reach) | changes, team admin | Make somebody a member of a team; a team admin only who is in it |
| `POST /api/teams/{team}` | `drop` | path `team`; body `person`, `login` | [Reach](#reach) | changes, team admin | Take somebody out of a team; a team admin only who is in it |
| `POST /api/teams/{team}` | `remove` | path `team` | empty object | changes, global admin | Remove a team that has no environments |
| `POST /api/teams/{team}` | `catalog` | path `team`; body `repositories` (array), `shown` (array) (may be left out) | empty object | changes, team admin | Choose the organisations and repositories of a team, in place of those of the values of the chart; an empty list takes the choice away. 409 when the own choice isn't what the list showed |
| `POST /api/teams/{team}` | `limit` | path `team`; body `environments` (integer) (may be left out), `memoryGi` (integer) (may be left out), `sleepAfter` (may be left out), `deleteAfter` (may be left out), `noLimit` (array) (may be left out), `shown` (object) (may be left out) | empty object | changes, global admin | Set the limits of a team, all of them at once: what is left out follows the standard of the values of the chart, and has no limit where there is none; noLimit takes one off whatever the standard. 409 when what holds isn't what the list showed |
| `GET /api/policy` |  |  | [PolicyValues](#policyvalues) | global admin | The policy: when an environment without times of its own sleeps and is deleted |
| `GET /api/policy/deletions` |  | query `sleepAfter`, `deleteAfter`, `warning` | [PolicyDeletions](#policydeletions) | global admin | The environments that would be deleted within 72 hours if these three values were the policy from now on |
| `POST /api/policy` | `set` | body `sleepAfter`, `deleteAfter`, `warning`, `shown` (object) | empty object | changes, global admin | Set the policy, all three values. 409 when it isn't the one that was shown, and on another value for a managed time |
| `GET /api/copies` |  |  | [CopiesSaid](#copiessaid) | global admin | How the copies of the backup stand: one sentence, or empty when all is well |
| `GET /api/shared` |  |  | [SharedInfra](#sharedinfra) | global admin | The shared infra: the version that is installed, and its components |
| `POST /api/shared` | `install` | body `version` (may be left out) | [Started](#started) | changes, global admin | Install or upgrade the shared infra in a Job, one at a time; the chart and its values are those of the settings. Answers with the job |
| `POST /api/shared` | `cancel` | body `job`, `uid` (may be left out) | [sharedCancelled](#sharedcancelled) | changes, global admin | Stop the install of the shared infra: before Helm nothing changes, while Helm works it finishes |
| `GET /api/cluster` |  |  | [ClusterUse](#clusteruse) | global admin | What uses the cluster: its nodes, and the CPU, memory and volumes of environments, builds and the rest |
| `GET /api/catalog` |  |  | list of [Item](#item) | each | Repositories that can be deployed |
| `GET /api/catalog/organisations` |  |  | list of [Organisation](#organisation) | each | The organisations whose public repositories are in the catalog, and when they were read |
| `GET /api/environments` |  |  | list of [Listed](#listed) | each | The environments that you may see |
| `GET /api/environments/{ns}` |  | path `ns` | [Environment](#environment) | member | What runs in an environment |
| `GET /api/environments/{ns}/logs/{name}` |  | path `ns`, `name` | [Output](#output) | member | Last log lines of a workload; of a run, by its id or the name of its Job, those of its command alone |
| `GET /api/environments/{ns}/yaml/{kind}/{name}` |  | path `ns`, `kind`, `name` | [Output](#output) | member | YAML of a workload or a volume, never of a secret |
| `GET /api/environments/{ns}/deploylog/{repo}` |  | path `ns`, `repo` | [Output](#output) | member | Output of the last deploy of a repository: that of this machine, on the server that of the Job of its last deploy, empty when that ran elsewhere |
| `POST /api/environments/{ns}` | `create` | path `ns`; body `owner` (may be left out), `team` (may be left out) | [Output](#output) | changes, member | Create the environment; on the server in a team, on your own machine for an owner |
| `POST /api/environments/{ns}` | `persist` | path `ns` | [Output](#output) | changes, team admin | Never sleep or delete it |
| `POST /api/environments/{ns}` | `unpersist` | path `ns` | [Output](#output) | changes, team admin | Let it sleep and be deleted again |
| `POST /api/environments/{ns}` | `times` | path `ns`; body `sleepAfter` (may be left out), `deleteAfter` (may be left out), `shown` (object) (may be left out) | [Output](#output) | changes, team admin | Say when it sleeps and is deleted, both at once: what is left out goes as the policy says. 409 above the limit of its team, for who isn't a global admin, and when its own times aren't those in shown |
| `POST /api/environments/{ns}` | `extend` | path `ns` | [Output](#output) | changes, shared with them | Call off an announced deletion |
| `POST /api/environments/{ns}` | `sleep` | path `ns` | [Output](#output) | changes, shared with them | Stop everything; volumes stay |
| `POST /api/environments/{ns}` | `wake` | path `ns`; body `repo` (may be left out) | [Output](#output) | changes, shared with them | Queue what sleeps to start |
| `POST /api/environments/{ns}` | `restart` | path `ns`; body `workload` | [Output](#output) | changes, shared with them | Restart a workload |
| `POST /api/environments/{ns}` | `deploy` | path `ns`; body `repo`, `ref` (may be left out), `repository` (may be left out) | [Started](#started) | changes, shared with them | Deploy a repository; without ref the working copy, on the server the branch of the catalog. Answers with the job |
| `POST /api/environments/{ns}` | `destroy` | path `ns`; body `repo`, `confirm` | [Started](#started) | changes, shared with them | Remove a repository and the infra only it needed; confirm repeats its name. Answers with the job |
| `POST /api/environments/{ns}` | `cancel` | path `ns`; body `job`, `uid` (may be left out) | empty object | changes, shared with them | Stop a deploy or a removal that runs, after the step it is in, or one that waits |
| `POST /api/environments/{ns}` | `stop` | path `ns`; body `run` | [Output](#output) | changes, shared with them | Stop a run: one that waits is removed, one that runs loses its pod and stays in the list. Answers with what it did |
| `POST /api/environments/{ns}` | `delete` | path `ns`; body `confirm` | [Output](#output) | changes, owner | Delete the environment; confirm repeats its name |
| `POST /api/environments/{ns}` | `clean` | path `ns`; body `confirm`, `deploy` (array) (may be left out) | [Cleaned](#cleaned) | changes, owner | Stop everything in it and end all its keys, so that it can be opened anew; volumes stay, except those of runs. confirm repeats its name. deploy notes what to deploy again: 409 or 503 when one can't be, and nothing stops |
| `POST /api/environments/{ns}` | `give` | path `ns`; body `confirm`, `person`, `login`, `team` | [Output](#output) | changes, global admin | Clean up an environment and give it to a person and a team of theirs; volumes stay, except those of runs. confirm repeats its name |
| `POST /api/environments/{ns}` | `open` | path `ns`; body `deploy` (boolean) (may be left out) | [Opened](#opened) | changes, owner | Open an environment that is clean; a team admin takes over one whose owner left. With deploy it then starts what the clean-up noted |
| `POST /api/environments/{ns}` | `share` | path `ns`; body `person`, `login` | empty object | changes, owner | Let somebody of its team change the environment |
| `POST /api/environments/{ns}` | `unshare` | path `ns`; body `person`, `login` (may be left out) | [Unshared](#unshared) | changes, owner | Take that back; the answer says what goes on |
| `GET /api/jobs` |  |  | list of [Job](#job) | each | Deploys and removals that go on, and the last ones that ended: those started here, on the server those of the environments that you may see, and for a global admin the installs of the shared infra |
| `GET /api/jobs/{id}` |  | path `id`; query `from` (integer) | [JobLog](#joblog) | each | Output of one job from a position on |

### Place

| Field | Type | |
|---|---|---|
| `cluster` | boolean | the server in the cluster |
| `deploys` | boolean | deploys can be started here |
| `signIn` | string | may be left out; where signing in goes, when that is github.com; one of github |

### SignIn

| Field | Type | |
|---|---|---|
| `url` | string |  |
| `key` | string |  |

### Session

| Field | Type | |
|---|---|---|
| `session` | string |  |

### Ended

| Field | Type | |
|---|---|---|
| `left` | list of string | may be left out; what the logout didn't reach |

### Code

| Field | Type | |
|---|---|---|
| `code` | string |  |

### Terminal

| Field | Type | |
|---|---|---|
| `session` | string |  |
| `login` | string |  |
| `seconds` | integer | how long the session lasts |
| `cluster` | string | the address of the API server, as a laptop reaches it |
| `authority` | string | the certificate of the authority of the API server, PEM |
| `scheme` | string | may be left out; http or https, what the server puts before the hosts of the addresses that it shows; absent from a server of before |
| `port` | string | may be left out; what the server puts after those hosts, such as :8443; absent when it shows no port |

### Key

| Field | Type | |
|---|---|---|
| `key` | string |  |
| `seconds` | integer | how long it lasts |

### Me

| Field | Type | |
|---|---|---|
| `login` | string | empty on your own machine |
| `state` | string | may be left out; of who isn't approved, such as waiting; who is waiting may only ask this, pick a team and sign out |
| `since` | string | may be left out; when they asked to be let in |
| `team` | string | may be left out; of who is waiting, the team that they ask for |
| `teams` | list of string | may be left out; of who is waiting and of a global admin every team, of who is approved those they are in; nothing for anybody else |
| `admin` | boolean | may be left out; a global admin |
| `adminOf` | list of string | may be left out; of who is approved, the teams that they are an admin of |

### Applicant

| Field | Type | |
|---|---|---|
| `key` | string |  |
| `name` | string | at the provider; it can be chosen to look like that of somebody else |
| `number` | string | of the account at the provider; it never changes |
| `state` | string |  |
| `since` | string | when they asked; of who doesn't wait, when it was decided |
| `admin` | boolean | may be left out; a global admin |
| `profile` | string | may be left out; their page at GitHub |
| `team` | string | may be left out; the team that they asked for; an approval is for this one |
| `you` | boolean | may be left out; who asks |

### Account

| Field | Type | |
|---|---|---|
| `key` | string |  |
| `name` | string | at the provider; it can be chosen to look like that of somebody else |
| `number` | string | of the account at the provider; it never changes |
| `made` | string | may be left out; when the account was made |
| `profile` | string | may be left out; their page at GitHub |
| `state` | string | may be left out; of who is on the list already |

### Added

| Field | Type | |
|---|---|---|
| `result` | string | let in, in already, or renamed: in already, and only the name changed |
| `role` | string | may be left out; theirs in the team that was named |

### Reach

| Field | Type | |
|---|---|---|
| `left` | list of string | may be left out; what it doesn't reach |
| `teams` | list of string | may be left out; which teams have no admin now |
| `closed` | list of string | may be left out; their own environments, which are being cleaned up |
| `could` | list of string | may be left out; environments of others that they could change, where they may have left something that goes on |
| `moreClosed` | integer | may be left out; closed ones that aren't named |
| `moreCould` | integer | may be left out; others that aren't named |
| `notClosed` | list of string | may be left out; their own environments, which run on as their owner or team can't be told for sure |
| `moreNotClosed` | integer | may be left out; such ones that aren't named |

### AuditLog

| Field | Type | |
|---|---|---|
| `entries` | list of [AuditEntry](#auditentry) | newest first, at most 500 |
| `more` | boolean | may be left out; there are others that fit; a person or an environment narrows them |
| `unreadable` | integer | may be left out; for global admins: how many entries of the log can't be read |

### Team

| Field | Type | |
|---|---|---|
| `name` | string |  |
| `environments` | integer | may be left out; how many it has, those being deleted too |
| `limits` | [Limits](#limits) | may be left out; what holds for it; left out: no limit |
| `standard` | [Limits](#limits) | may be left out; what the values of the chart give a team that decides nothing itself; left out: nothing |
| `members` | list of [Teammate](#teammate) | those who are approved, and for who decides about the team those who are blocked, by name |
| `repositories` | list of string | may be left out; the organisations, and repositories as organisation/name, that the team chose; left out: none of its own |
| `standardRepositories` | list of string | may be left out; the organisations of the values of the chart, which a team without a choice follows; left out: none, or they can't be read |
| `repositoriesProblem` | string | may be left out; why the team gets nothing from any organisation: its choice can't be read |

### PolicyValues

| Field | Type | |
|---|---|---|
| `sleepAfter` | string | may be left out; without use before an environment sleeps |
| `deleteAfter` | string | may be left out; asleep before one is deleted |
| `warning` | string | may be left out; how long before the end the deletion is announced, at most deleteAfter |
| `unreadable` | string | may be left out; why it can't be read; only the values of managed times that can be read are given then |
| `managed` | list of string | may be left out; the times that the values of the chart give; only an upgrade changes those |

### PolicyDeletions

| Field | Type | |
|---|---|---|
| `deletions` | list of [Deletion](#deletion) | soonest first |
| `unknown` | integer | may be left out; of how many environments it can't be told |

### CopiesSaid

| Field | Type | |
|---|---|---|
| `trouble` | string | one sentence, or empty when all is well |

### SharedInfra

| Field | Type | |
|---|---|---|
| `version` | string | may be left out; left out: nothing is installed |
| `components` | list of string | what runs of it |

### Started

| Field | Type | |
|---|---|---|
| `id` | string |  |

### sharedCancelled

| Field | Type | |
|---|---|---|

### ClusterUse

| Field | Type | |
|---|---|---|
| `at` | string | when it was read |
| `metrics` | string | absent: the cluster has none; failed: a question about them got no answer or was refused; one of ok, absent, failed |
| `problems` | list of string | what is missing |
| `total` | [ClusterTotal](#clustertotal) | may be left out; left out when the nodes can't be read |
| `nodes` | list of [ClusterNode](#clusternode) | may be left out; left out when the nodes can't be read |
| `groups` | list of [ClusterGroup](#clustergroup) | environments, builds, the named groups of the values of the chart, other |
| `dashboard` | string | may be left out; the link of the values of the chart |

### Item

| Field | Type | |
|---|---|---|
| `name` | string |  |
| `description` | string |  |
| `owner` | string |  |
| `repository` | string |  |
| `needs` | list of string |  |
| `version` | string |  |
| `branch` | string | may be left out; the branch to deploy when nobody names one: that of the catalog of the server, else what the checkout has as its own |
| `blocker` | string |  |
| `teams` | list of string | may be left out; on the server: the teams that may deploy it, or all; who is no global admin gets all and their own |

### Organisation

| Field | Type | |
|---|---|---|
| `name` | string |  |
| `repositories` | integer | how many the last list had |
| `readAt` | string | may be left out; when that list was read |
| `problem` | string | may be left out |
| `nextAt` | string | may be left out; when it is asked again |
| `teams` | list of string | may be left out; for a global admin: the teams that chose it, or repositories of it |

### Listed

| Field | Type | |
|---|---|---|
| `name` | string |  |
| `owner` | string |  |
| `created` | string | may be left out |
| `lastUse` | string | may be left out; left out when it can't be told |
| `goes` | string | may be left out; when it is deleted if nobody uses it from now on, announced or not; left out when that can't be told or never happens |
| `sleepAfter` | string |  |
| `deleteAfter` | string |  |
| `persistent` | boolean |  |
| `deleteAt` | string | only when announced |
| `volumes` | integer | counted only when announced |
| `later` | boolean | may be left out; the announced date is later than the policy gives |
| `cantExpire` | string | may be left out; why it is never deleted by itself, although nobody decided that |
| `noExtend` | boolean | may be left out; extending doesn't end that |
| `deleting` | boolean | may be left out; the janitor is deleting it |
| `closed` | boolean | nobody in it makes or changes anything until it is open again |
| `cleanup` | string | may be left out; of a clean-up: cleaning, settling or clean |
| `left` | string | may be left out; what a clean-up can't take away, once it took long |
| `cleaned` | list of string | may be left out; the repositories that ran before the clean-up, to deploy again |
| `redeploy` | list of string | may be left out; the repositories that are still to deploy again, also once it is open |
| `cleanedBy` | string | may be left out; of a clean-up: who asked for it; a hyphen: nobody, its owner left |
| `team` | string | may be left out; on the server |
| `may` | list of string | may be left out; on the server: of change, own and times what who asks may; empty: they may only look |
| `aboveLimit` | string | may be left out; on the server: why it has more time or memory than the limit of its team allows |
| `noKeep` | boolean | may be left out; on the server: who asks may decide whether it is kept, and the limit of its team doesn't let them keep it |
| `times` | [Times](#times) | may be left out; on the server, for who may set them: its own times and those of the policy |
| `shared` | list of [Sharer](#sharer) | may be left out; with whom it is shared, for who may delete it |
| `person` | string | may be left out; the key of its owner, for who may delete it |
| `memoryGi` | number | may be left out; on the server, where its team has a limit on memory: the memory limits of its containers together, rounded up; left out when that isn't known |
| `ownerLeft` | boolean | may be left out; of a clean one: its owner left, also when who asks can't open it |
| `takesOver` | string | may be left out; of a clean one: whose it becomes when it is opened, as its owner left |
| `notOpen` | string | may be left out; of a clean one: why who asks can't open it |

### Environment

| Field | Type | |
|---|---|---|
| `closed` | boolean | nobody in it makes or changes anything until it is open again |
| `last` | string |  |
| `infra` | [Applied](#applied) |  |
| `workloads` | list of [Workload](#workload) |  |
| `runs` | list of [Run](#run) | what somebody ran there: Jobs with the label ploceus.dev/run; newest first, and at most five of those that ended |
| `repos` | map of [Repo](#repo) |  |
| `deploys` | map of [Deploy](#deploy) |  |
| `times` | map of list of [Took](#took) | of the last deploys of every repo |

### Output

| Field | Type | |
|---|---|---|
| `output` | string |  |

### Cleaned

| Field | Type | |
|---|---|---|
| `output` | string |  |
| `noted` | boolean | may be left out; the list of this request is what is deployed again |

### Opened

| Field | Type | |
|---|---|---|
| `output` | string |  |
| `notDeployed` | list of string | may be left out; what was noted and isn't deployed, each with why |

### Unshared

| Field | Type | |
|---|---|---|
| `left` | list of string | what taking it back doesn't reach |
| `could` | list of string | may be left out; the environment, when they could change it and no longer may |

### Job

| Field | Type | |
|---|---|---|
| `id` | string |  |
| `uid` | string | may be left out; of this Job, on the server; send it back with a cancel |
| `repo` | string |  |
| `ns` | string |  |
| `kind` | string | one of deploy, destroy |
| `running` | boolean |  |
| `failed` | boolean |  |
| `started` | string | only of a deploy |
| `began` | boolean | the deploy got far enough for the environment to remember it |
| `by` | string | may be left out; who started it, on the server |
| `waiting` | string | may be left out; why it hasn't started |
| `cancelled` | boolean | may be left out; somebody cancelled it; while running it stops after its step |
| `cancelledBy` | string | may be left out; on the server |
| `reason` | string | may be left out; why a removal failed, on the server |

### JobLog

| Field | Type | |
|---|---|---|
| `running` | boolean |  |
| `failed` | boolean |  |
| `next` | integer | give this as from |
| `text` | string |  |

### AuditEntry

| Field | Type | |
|---|---|---|
| `at` | string |  |
| `who` | string |  |
| `checked` | boolean | false: nobody checked the name |
| `action` | string |  |
| `env` | string | may be left out |
| `team` | string | may be left out |
| `what` | string | may be left out |
| `detail` | string | may be left out |
| `outcome` | string | asked, done, refused or failed |

### Limits

| Field | Type | |
|---|---|---|
| `environments` | integer | may be left out; the most environments that the team can have |
| `memoryGi` | integer | may be left out; the most memory, in Gi, that the limits of all containers of one environment of the team come to |
| `sleepAfter` | string | may be left out; the longest that an environment of the team is without use before it sleeps |
| `deleteAfter` | string | may be left out; the longest that one sleeps before it is deleted |
| `unreadable` | boolean | may be left out; a limit of the team or of the values of the chart can't be read: nothing new |
| `why` | string | may be left out; with unreadable, when the fault is in the values of the chart: what to do |
| `fromValues` | list of string | may be left out; the names of the limits that the values of the chart give |
| `noLimit` | list of string | may be left out; the names of the limits that the team has none of on purpose: environments, memoryGi and sleepAfter, which stands for both times |

### Teammate

| Field | Type | |
|---|---|---|
| `key` | string |  |
| `name` | string |  |
| `role` | string | one of member, admin |
| `blocked` | boolean | may be left out |

### Deletion

| Field | Type | |
|---|---|---|
| `name` | string |  |
| `at` | string |  |
| `anyway` | boolean | by then the present policy deletes it too |

### ClusterTotal

| Field | Type | |
|---|---|---|
| `capacity` | [ClusterAmount](#clusteramount) | what pods can get of all nodes |
| `used` | [ClusterAmount](#clusteramount) | may be left out; the use of the measured nodes |
| `usedOf` | [ClusterAmount](#clusteramount) | may be left out; what pods can get of the measured nodes |
| `unmeasured` | integer | how many nodes have no measurement |

### ClusterNode

| Field | Type | |
|---|---|---|
| `name` | string |  |
| `ready` | boolean |  |
| `cordoned` | boolean |  |
| `pressure` | list of string | of disk, memory and pid, those it is short of |
| `cpuMilli` | integer |  |
| `memoryBytes` | integer |  |
| `used` | [ClusterAmount](#clusteramount) | may be left out; left out when not measured |

### ClusterGroup

| Field | Type | |
|---|---|---|
| `kind` | string | environments, builds, group or other; later ones may be added |
| `name` | string | may be left out; of a group |
| `pods` | integer | may be left out; left out when the use of pods isn't known |
| `used` | [ClusterAmount](#clusteramount) | may be left out; left out when the use of pods isn't known |
| `items` | list of [ClusterItem](#clusteritem) | may be left out; of environments and builds |
| `builder` | [ClusterAmount](#clusteramount) | may be left out; of builds: the builder; left out when not measured |

### Times

| Field | Type | |
|---|---|---|
| `own` | [OwnTimes](#owntimes) |  |
| `policy` | [OwnTimes](#owntimes) |  |

### Sharer

| Field | Type | |
|---|---|---|
| `key` | string |  |
| `name` | string |  |

### Applied

| Field | Type | |
|---|---|---|
| `chart` | string |  |
| `version` | string |  |
| `components` | list of string |  |
| `shared` | list of string | may be left out |
| `workloads` | map of list of string |  |
| `cleaned` | boolean | may be left out |

### Workload

| Field | Type | |
|---|---|---|
| `name` | string |  |
| `ready` | integer |  |
| `wanted` | integer |  |
| `asleep` | boolean |  |
| `infra` | boolean |  |
| `url` | string |  |
| `repo` | string |  |
| `kind` | string |  |
| `created` | string |  |
| `updated` | string |  |
| `queued` | string | why it still waits |
| `waking` | boolean |  |
| `phase` | string | jobs and volumes |
| `memory` | string |  |
| `laptop` | string | where it runs instead |
| `noProbe` | string | containers of a repo's workload without a readiness probe |
| `trouble` | [Trouble](#trouble) |  |
| `restarts` | string | how often what runs now had to start again |
| `wakes` | list of [Took](#took) |  |

### Run

| Field | Type | |
|---|---|---|
| `id` | string | the first 8 characters of the UID of its Job |
| `job` | string | the Job it runs in |
| `repo` | string | the repository it belongs to; empty when its Job doesn't say |
| `command` | string | what it runs; empty when its Job doesn't say |
| `by` | string | who started it; empty when its Job doesn't say |
| `agent` | boolean | may be left out; started through a coding agent, not checked |
| `state` | string | one of queued, starting, running, ended, out of memory, lost |
| `exit` | integer | may be left out; the exit code of the command; left out as long as it has none |
| `started` | string | when the command began; empty when that isn't known |
| `ended` | string | when the command ended; empty while it goes on, or when that isn't known |
| `why` | string | why it waits; empty when it doesn't |
| `tests` | [Tests](#tests) | may be left out; what the reports of the run say of its tests; left out while it goes on, and when no test was read |

### Repo

| Field | Type | |
|---|---|---|
| `commit` | string |  |
| `ref` | string |  |
| `at` | string |  |
| `created` | string |  |
| `manifest` | string |  |
| `resources` | list of string |  |
| `builds` | map of [Build](#build) | may be left out |

### Deploy

| Field | Type | |
|---|---|---|
| `state` | string |  |
| `reason` | string |  |
| `applied` | boolean |  |
| `commit` | string |  |
| `ref` | string |  |
| `started` | string |  |
| `ended` | string |  |

### Took

| Field | Type | |
|---|---|---|
| `at` | string |  |
| `steps` | list of [Step](#step) |  |

### ClusterAmount

| Field | Type | |
|---|---|---|
| `cpuMilli` | integer |  |
| `memoryBytes` | integer |  |

### ClusterItem

| Field | Type | |
|---|---|---|
| `environment` | string | may be left out |
| `owner` | string | may be left out; of an environment |
| `team` | string | may be left out; of an environment |
| `volumeBytes` | integer | may be left out; of an environment: the size its volumes ask for; left out when unread |
| `job` | string | may be left out; of a build |
| `what` | string | may be left out; of a build: deploy, destroy or shared |
| `repo` | string | may be left out; of a build |
| `by` | string | may be left out; of a build: who asked for it |
| `pods` | integer | may be left out; left out when unknown |
| `used` | [ClusterAmount](#clusteramount) | may be left out; left out when unknown |

### OwnTimes

| Field | Type | |
|---|---|---|
| `sleepAfter` | string | may be left out; without use; left out: none of its own |
| `deleteAfter` | string | may be left out; asleep; left out: none of its own |

### Trouble

| Field | Type | |
|---|---|---|
| `state` | string |  |
| `reason` | string |  |

### Tests

| Field | Type | |
|---|---|---|
| `ran` | integer | the tests that were read in the reports |
| `failed` | integer | how many of them failed, also those that failures leaves out |
| `skipped` | integer | how many of them were skipped |
| `partial` | boolean | may be left out; true when not every report was packed or could be read, so more tests can have failed |
| `failures` | list of [FailedTest](#failedtest) | failed tests, at most 20 |

### Build

| Field | Type | |
|---|---|---|
| `source` | string |  |
| `digest` | string |  |
| `at` | string |  |

### Step

| Field | Type | |
|---|---|---|
| `name` | string |  |
| `ms` | integer |  |

### FailedTest

| Field | Type | |
|---|---|---|
| `suite` | string | the suite or class of the test |
| `name` | string | the name of the test |
| `why` | string | the first line of what it says |

<!-- end of the generated part -->
