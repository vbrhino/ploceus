# Roadmap

From a tool for one developer to a platform that a whole organisation shares. No dates: a stage ends when its result is there.

1. [The big picture](#the-big-picture)
2. [How it fits together](#how-it-fits-together)
3. [The stages in steps](#the-stages-in-steps)
4. [Decisions to make](#decisions-to-make)
5. [Not planned](#not-planned)

## The big picture

| Stage | Result | For whom |
|:---|:---|:---|
| **Today** | Environments that sleep, wake in a queue and clean up; a service on your laptop; failures that explain themselves; an MCP server. A server in the cluster that deploys, with sign-in, approval, teams and roles, and an audit log | Developers on one local cluster, and coding agents on a laptop. Signing in works with GitHub, and with OpenID Connect against a stand-in |
| **1. Solid ground** (done) | Code with clear borders, no needless waiting, failures that explain themselves, and an MCP server that agents work with fluently | Contributors, and coding agents on a laptop |
| **2. In the cluster** (partly) | One installation with one address, on any cluster | A small team that trusts each other |
| **3. Login, teams and admins** (partly) | Everybody signs in, is approved, and can do only what the role allows | An organisation with several teams |
| **4. Every day** (partly) | Fast, for a price that an admin sets; works from an IDE, syncs files, grows the cluster when needed | Developers who use it all day |
| **5. Automation** | Test reports on the page, and environments for agents | Developers, and coding agents anywhere |

## How it fits together

```mermaid
flowchart LR
  A["1.1 Packages"] --> B["2.1 Server in the cluster"]
  A --> C["2.2 Deploy as a job"]
  F["1.2 Clear failures"] --> C
  F --> Q["1.3 MCP server"]
  S["1.4 Faster for free"] --> T["4.5 Faster for a price"]
  K --> T
  B --> C
  C --> D["2.3 Install anywhere"]
  B --> E["3.1 Login and approval"]
  E --> G["3.2 Teams and roles"]
  G --> H["3.3 Admin interface"]
  D --> R(("Ready for a team"))
  H --> R
  A --> J["4.1 Replace from an IDE"]
  A --> K["4.2 Queue asks for a node"]
  J --> L["4.3 File sync"]
  B --> M["4.4 Wake on visit"]
  D --> U["4.7 Runs from the laptop"]
  G --> U
  K --> U
  U --> O["5.2 Test report"]
  R --> P["5.3 Agents anywhere"]
  Q --> P
```

- **The server (2.1) carries the rest.** Login has no use while everybody runs the UI with admin credentials on a laptop.
- **Login before teams, teams before the admin interface.** First who you are, then what you may do, then a place to manage it.
- **2.3 and 3.3 together make it ready for a team.** A cluster that others can reach is only opened when login works.
- **Agents come in two steps.** First an MCP server on the laptop, with the credentials of the developer (1.3). Later one in the cluster, with login and limits (5.3).
- **Speed comes in two steps.** First stop the waiting that has no use, for free (1.4). Then buy more speed with memory, disk or CPU, where an admin finds it worth the price (4.5).
- **4.1 and 4.2 only wait for 1.1.** They can go on next to stages 2 and 3.
- **Agents multiply the load**, so 5.3 needs the limits per team (3.2).

## The stages in steps

Every step works by itself and leaves the end-to-end checks green. In stages 2 to 4, and in 5.2, "Now" says what is true: ✓ it works and is checked, ◐ a part does, – not begun.

### 1. Solid ground

Done: all of it is in what Ploceus does today.

**1.1 Packages** · [#6](https://github.com/vbrhino/ploceus/issues/6)

| Step | What | Needs |
|:---|:---|:---|
| 1.1.1 | Access to the cluster in a package of its own | |
| 1.1.2 | Webhook, relay, sleeping and deleting | 1.1.1 |
| 1.1.3 | Wake queue, measured memory, leases | 1.1.2 |
| 1.1.4 | Deploying, then working on a laptop | 1.1.3 |
| 1.1.5 | UI and command line, so that the root holds no code | 1.1.4 |

**1.2 Clear failures** · [#7](https://github.com/vbrhino/ploceus/issues/7)

| Step | What | Needs |
|:---|:---|:---|
| 1.2.1 | Remember the last deploy of every repository, failed ones too | |
| 1.2.2 | Pod events and the reason of a crash in the UI | 1.2.1 |
| 1.2.3 | Warn about a workload that can't say when it is ready | |

**1.3 MCP server** · [#21](https://github.com/vbrhino/ploceus/issues/21)

| Step | What | Needs |
|:---|:---|:---|
| 1.3.1 | Tools for a whole working day, with answers as data | |
| 1.3.2 | Say which tools change something; a mode that only reads | 1.3.1 |
| 1.3.3 | Start, follow and cancel a deploy, without one long call | 1.3.1, 1.2.1 |
| 1.3.4 | One tool that explains why something doesn't work | 1.2.2 |
| 1.3.5 | An end-to-end check that uses nothing but MCP | 1.3.3, 1.3.4 |

**1.4 Faster, without extra cost** · [#23](https://github.com/vbrhino/ploceus/issues/23)

| Step | What | Needs |
|:---|:---|:---|
| 1.4.1 | Show per step where the time of a deploy or wake went | |
| 1.4.2 | Nothing changed and it already runs: done at once | |
| 1.4.3 | A service waits only for the infra its own repository needs | |
| 1.4.4 | Don't build the same source twice | 1.4.1 |
| 1.4.5 | A check that fails when deploying or waking gets clearly slower | 1.4.1 |

### 2. In the cluster

**2.1 A server** · [#8](https://github.com/vbrhino/ploceus/issues/8)

| Step | What | Needs | Now |
|:---|:---|:---|:---|
| 2.1.1 | Describe the API that UI, command line and agents share | 1.1 | ✓ [docs/api.md](docs/api.md) |
| 2.1.2 | Split what needs a laptop from what doesn't | 2.1.1 | ✓ |
| 2.1.3 | Run the server in the cluster, reachable from inside only, with the least permissions | 2.1.2 | ✓ |
| 2.1.4 | Audit log: who did what, where and when | 2.1.3 | ✓ |

**2.2 Build and deploy as a job** · [#9](https://github.com/vbrhino/ploceus/issues/9)

| Step | What | Needs | Now |
|:---|:---|:---|:---|
| 2.2.1 | Fetch a repository at a commit, with read-only access | 2.1.3 | ✓ |
| 2.2.2 | Run the deploy commands in a job that has the rights of one environment | 2.2.1 | ✓ |
| 2.2.3 | Follow and cancel a deploy; it goes on when the browser closes | 2.2.2, 1.2.1 | ✓ |

**2.3 Install anywhere** · [#10](https://github.com/vbrhino/ploceus/issues/10)

| Step | What | Needs | Now |
|:---|:---|:---|:---|
| 2.3.1 | Signed images and binaries from CI | | ◐ The workflow is there; there is no release yet |
| 2.3.2 | A Helm chart with settings for domain, storage, registry and certificates | 2.1.3, 2.3.1 | ✓ From a checkout; the chart isn't published |
| 2.3.3 | Allow clusters that aren't local, by an explicit choice | 2.3.2, 3.1 | ◐ `ploceus cluster use` and `ploceus login https://…` choose one, `ploceus cluster check` says what in it is in the way of an installation, `page.open` of the chart makes the address of the page, and the `scheme` of the values makes the addresses of services https; proven at another address of a local cluster, not yet on one in a cloud; the guide has "On AKS", from the documentation of Azure and from reading the code, and nobody tried it there |
| 2.3.4 | Checks on several Kubernetes versions, and for upgrades | 2.3.2 | ✓ The oldest and the newest version, and an upgrade |
| 2.3.5 | First stable release | 2.3.3, 2.3.4, 2.3.6, 2.3.7, 3.3 | – |
| 2.3.6 | Install and maintain from a git repository | 2.3.2 | ◐ The standard times and limits, and the first admin from the values; `ploceus server secrets` says which Secrets are missing, and with `--make` makes those of the webhook and the builder; a renewed certificate of the webhook needs no restart; not the rest |
| 2.3.7 | Back up what people decided, and put it back | 2.3.2, 3.2 | ✓ `ploceus backup` writes the file, the environments in it included, and `ploceus restore` puts it back and names what it doesn't make. The cluster keeps copies by itself, which `ploceus backup list` and `get` give |

### 3. Login, teams and admins

```
sign in with GitHub ──► waiting ──► approved ──► member of a team
                           │            │
                           └► refused   └► blocked
```

**3.1 Login and approval** · [#11](https://github.com/vbrhino/ploceus/issues/11)

| Step | What | Needs | Now |
|:---|:---|:---|:---|
| 3.1.1 | People as objects in the cluster; the first global admin is named at installation | 2.1.3 | ✓ |
| 3.1.2 | Sign in with any GitHub account, without access to its repositories | 3.1.1 | ✓ Tried with GitHub itself, with one account on a local cluster |
| 3.1.3 | A new person waits and sees nothing until an admin approves | 3.1.2 | ✓ |
| 3.1.4 | Refuse, block and expire; a block works at once | 3.1.3 | ✓ |
| 3.1.5 | `ploceus login`, with short-lived credentials instead of a file | 3.1.3 | ✓ |
| 3.1.6 | Other providers that speak OpenID Connect | 3.1.3 | ◐ Works with a stand-in; not tried with a real provider |

**3.2 Teams and roles** · [#12](https://github.com/vbrhino/ploceus/issues/12)

| May | Member | Team admin | Global admin |
|:---|:-:|:-:|:-:|
| Use and create own environments | ✓ | ✓ | ✓ |
| See the environments of the team | ✓ | ✓ | ✓ |
| Change or delete environments of others | | own team | ✓ |
| Approve or remove people, appoint team admins | | own team | ✓ |
| Set sleep and deletion | | own team, within the global limits | ✓ |
| Create teams, appoint global admins | | | ✓ |
| Shared infra and the settings of Ploceus | | | ✓ |

| Step | What | Needs | Now |
|:---|:---|:---|:---|
| 3.2.1 | Teams, with one or more admins each; an environment belongs to a person and a team | 3.1.1 | ✓ |
| 3.2.2 | The table above, checked in one place in the server | 3.2.1, 3.1.3 | ✓ |
| 3.2.3 | The same rights in Kubernetes itself, so that nobody gets around the server | 3.2.2, 3.1.5 | ✓ |
| 3.2.4 | Global admins add and remove each other; one always remains | 3.2.2 | ✓ |
| 3.2.5 | Limits per team: memory, environments, sleep and deletion | 3.2.2 | ✓ |
| 3.2.6 | What happens with environments when somebody leaves | 3.2.2 | ✓ An admin gives them to somebody else, or they expire |

**3.3 Admin interface** · [#13](https://github.com/vbrhino/ploceus/issues/13)

| Step | What | Needs | Now |
|:---|:---|:---|:---|
| 3.3.1 | Requests: approve or refuse, with a notice when somebody waits | 3.2.2 | ✓ |
| 3.3.2 | People, teams and roles | 3.3.1 | ✓ |
| 3.3.3 | Environments per team: use, age, date of deletion | 3.2.2 | ✓ |
| 3.3.4 | Settings for sleep, deletion and limits | 3.2.5 | ✓ |
| 3.3.5 | The audit log | 2.1.4 | ✓ |
| 3.3.6 | Admin on pages of its own, and the menu at your name says what waits for you | 3.3.2 | ✓ |

### 4. Every day

| Step | What | Needs | Now |
|:---|:---|:---|:---|
| 4.1 · [#14](https://github.com/vbrhino/ploceus/issues/14) | Replace a service from an IDE, with a debugger | 1.1 | ◐ A service that an IDE starts takes the traffic; not tried with a debugger |
| 4.2 · [#15](https://github.com/vbrhino/ploceus/issues/15) | The queue asks an autoscaler for a node; a load test with fifty environments | 1.1 | ◐ It asks, up to a maximum, and the load test is there; it doesn't see by itself whether there is an autoscaler |
| 4.3 · [#16](https://github.com/vbrhino/ploceus/issues/16) | Sync files to a container in the cluster, for what can't run on a laptop | 4.1 | – |
| 4.4 · [#17](https://github.com/vbrhino/ploceus/issues/17) | Opening the address of a sleeping service wakes it | 2.1 | ✓ Through an Ingress, with Traefik tested; a visit wakes the whole environment |

**4.5 Faster, for a price that an admin sets** · [#24](https://github.com/vbrhino/ploceus/issues/24)

Off by default. The UI shows what each option costs and saves. When a node gets full, these give way first.

| Step | What | Costs | Needs | Now |
|:---|:---|:---|:---|:---|
| 4.5.1 | Pull images to the nodes beforehand | disk | 1.4.1 | – |
| 4.5.2 | Light sleep: chosen infra stays awake longer than the services | memory | 1.4.3 | – |
| 4.5.3 | Extra CPU while a service starts | a short peak | 1.4.1 | – |
| 4.5.4 | Spares: environments with infra ready, handed out on request | memory and volumes | 4.2, 3.2.5 | – |
| 4.5.5 | Price and gain of every option, from measurements | | 4.5.1 | – |

**4.6 Small things that help** · [#25](https://github.com/vbrhino/ploceus/issues/25)

| Step | What | Needs | Now |
|:---|:---|:---|:---|
| 4.6.1 | Wake before work: at a set hour, spread by the queue | | – |
| 4.6.2 | Compare two environments: commits, infra and which variables differ | | ✓ |
| 4.6.3 | A message in a chat for a deletion, a failed deploy or a request | 1.2.1 | – |
| 4.6.4 | What sleeping saves, per team and over time | | – |
| 4.6.5 | A button "Open in Ploceus" for the README of a repository | 2.1.3 | ✓ |
| 4.6.6 | Variables per person and per team | 3.2.1 | – |
| 4.6.7 | A page for global admins: how full the machines are, and what uses them | 2.3.3, 3.3.6 | ✓ Runs from the laptop come with 4.7 |

**4.7 A build or test run from the laptop, in the cluster**

| Step | What | Needs | Now |
|:---|:---|:---|:---|
| 4.7.1 | One command sends the working copy, also what isn't committed, and runs a build or its tests in an environment: the log as it goes, the exit code, and the reports back | 2.3.3, 3.2, 4.2 | ✓ `ploceus exec` |
| 4.7.2 | Follow and stop a run in the UI, in its environment; an agent starts and follows one through MCP | 4.7.1 | ✓ The page lists runs in their environment, follows the log and stops a run; an agent starts, follows and stops one over MCP |

### 5. Automation

| Step | What | Needs | Now |
|:---|:---|:---|:---|
| 5.2 · [#19](https://github.com/vbrhino/ploceus/issues/19) | The test report of a run on the page | 4.7 | ✓ The panel of a run says how its tests went and which failed |

**5.3 Agents anywhere** · [#20](https://github.com/vbrhino/ploceus/issues/20)

| Step | What | Needs |
|:---|:---|:---|
| 5.3.1 | MCP at the address of the server, with the login of Ploceus | 1.3, 2.1.3, 3.1.5 |
| 5.3.2 | A person gives an agent chosen environments, to read or to change, until an end time | 5.3.1, 3.2.3 |
| 5.3.3 | An environment for one task, within the limits of the team | 5.3.2, 3.2.5 |
| 5.3.4 | The audit log names the agent and the person; stop an agent at once | 5.3.2, 2.1.4 |

## Decisions to make

| Before | Question | Proposal |
|:---|:---|:---|
| 2.2.1 | How does the server read a private repository? | A GitHub App that an organisation installs on chosen repositories |
| 3.1.2 | May everybody in the world ask for access? | Yes, with a limit on open requests; an installation can restrict it to its own GitHub organisations |
| 3.2.1 | Can a person be in several teams? | Yes, with a role per team |
| 3.2.2 | May a member open the environment of a teammate? | See it, not change it, unless the owner shares it |
| 3.2.3 | How does a developer reach the cluster? | Short-lived credentials for the own environments, never a shared account |
| 5.3.2 | May an agent delete an environment? | Only one that was made for its task |

## Not planned

A browser IDE, a VPN or daemon on the laptop, a service mesh, a CI system, production deployments. Good tools exist for those.

An environment per pull request: one for each that is open quickly costs a lot of infra. What does work: deploy the branch into an environment of your own, and run its tests with `ploceus exec`.
