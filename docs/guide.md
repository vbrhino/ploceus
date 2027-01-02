# Guide

- [Install a release](#install-a-release)
- [Install with the chart](#install-with-the-chart)
- [A cluster elsewhere](#a-cluster-elsewhere)
- [On AKS](#on-aks)
- [Describe a repository](#describe-a-repository)
- [When a deploy fails](#when-a-deploy-fails)
- [The infra chart](#the-infra-chart)
- [Work on your own machine](#work-on-your-own-machine)
- [Run a build in the cluster](#run-a-build-in-the-cluster)
- [Open the server for a team](#open-the-server-for-a-team)
- [One address for a team](#one-address-for-a-team)
- [Repositories for the server](#repositories-for-the-server)
- [Deploy from the server](#deploy-from-the-server)
- [Sleep, wake and delete](#sleep-wake-and-delete)
- [Back up and put back](#back-up-and-put-back)
- [Coding agents](#coding-agents)
- [Settings](#settings)

`ploceus` without arguments lists every command.

## Install a release

There is no release yet; [build it yourself](../CONTRIBUTING.md). A release will have binaries for Linux and macOS on the [releases page](https://github.com/vbrhino/ploceus/releases), and an image at `ghcr.io/vbrhino/ploceus`. The command line in them works with a local cluster, and [in part with one elsewhere](#a-cluster-elsewhere); the [chart](#install-with-the-chart) installs the image in [a cluster that has what it needs](#install-with-the-chart).

Check that a download was built from a tag by the release workflow of this repository, with the [GitHub CLI](https://cli.github.com):

```bash
gh attestation verify ploceus-linux-amd64 -R vbrhino/ploceus \
  --signer-workflow vbrhino/ploceus/.github/workflows/release.yaml --source-ref refs/tags/<tag> --deny-self-hosted-runners
```

For the image, run `docker login ghcr.io`, then the same command with `oci://ghcr.io/vbrhino/ploceus@sha256:<digest>` instead of the file. The digest is in the notes of the release; `docker pull ghcr.io/vbrhino/ploceus@sha256:<digest>` fetches it. `local/up.sh` installs its own build; [the chart](#install-with-the-chart) takes this image by its digest. With `-R` alone, any workflow of the repository passes.

```bash
chmod +x ploceus-linux-amd64
./ploceus-linux-amd64 version
```

- The macOS binaries are not notarized. After a download in a browser, run `xattr -d com.apple.quarantine ploceus-darwin-arm64`.
- The binary keeps `.state` beside itself, unless `PLOCEUS_HOME` names another folder; builds need the folder `builder` of `local/up.sh` in it. It looks for `local/catalog.yaml` next to that folder, unless your settings name catalogs.

## Install with the chart

`platform/chart` holds everything that Ploceus runs in a cluster. `local/up.sh` installs it for you, with [local/values.yaml](../local/values.yaml) and the [sign-in settings of that cluster](#the-settings-of-the-local-cluster). A cluster admin installs it from a checkout; it is not published. The command line works with a local cluster, or with [one elsewhere](#a-cluster-elsewhere) that you chose, also in a shell of a pod, where it doesn't take the account of that pod.

On the local cluster `local/up.sh` also:

- leaves sign-in off until an admin sets it, with [a GitHub App of your own](#a-github-app-of-your-own). The address stays closed until then, and `ploceus ui` shows the environments. It removes a [stand-in for a provider](#the-settings-of-the-local-cluster) that it finds;
- looks for a way from a pod to the page by way of the machine, the name `host.docker.internal` in the node, and gives the address to the chart as [`network.machine`](#closed-for-other-environments). `local/chart.sh upgrade` keeps it. When it can't look, or Docker Desktop has no address for the name, it stops before it changes anything. Elsewhere without the name, it says so in one line when the gateway of the network `ploceus` answers, and nothing closes that;
- sets `externalTrafficPolicy: Local` on the Service of Traefik with `local/traefik.yaml`, a `HelmChartConfig` of k3s, so that Traefik passes on who really asks. Another one of that name is left as it is, and it says so; the Service is patched then. It stops when the Service doesn't keep it, and closes the [address](#the-address-of-the-server);
- ends with the [address of the server](#the-address-of-the-server): it opens `http://ui.ploceus.localhost:18088/` when nothing is in the way, and closes it when something is.

The cluster needs Kubernetes 1.30 to 1.37, tested at every change (take one that still gets fixes), an ingress controller, network policies and a registry that the nodes can read, with a login of their own when it asks for one: the chart gives the nodes none. The chart takes a released image by its digest, `ghcr.io/vbrhino/ploceus@sha256:<digest>`. Or build the image from a checkout and push it to your registry:

```bash
CGO_ENABLED=0 GOOS=linux go build -o platform/ploceus-linux ./cmd/ploceus
docker build platform -t registry.example:443/ploceus:1
docker push registry.example:443/ploceus:1            # says the digest
```

`ingress` says where the ingress controller is: an environment lets in its own pods and the pods with all of `ingress.labels` in `ingress.namespace`, by default Traefik of k3s in `kube-system`. On a cluster where you shouldn't put things of your own in `kube-system`, as managed clusters advise, give Traefik a namespace of its own:

```yaml
ingress:
  namespace: traefik
  labels: {app.kubernetes.io/name: traefik}
```

- Choose it before the first environment. One that exists keeps its NetworkPolicy, which people may have changed: [`ploceus server check`](#what-is-in-the-way-of-an-address) names it, and making it again brings the new one: on the page, or for one without a person with `ploceus env create`.
- Helm adds your labels to the default one. `app.kubernetes.io/name: null` in `labels` leaves that one out.
- Whoever can make a pod with these labels in that namespace reaches every environment, and says to the server who asks: give the namespace to the ingress controller alone. It can't be a namespace of Ploceus (`ploceus-*`).
- Traefik's Deployment or DaemonSet has these labels itself, and so do its pods: `ploceus server check` and `ploceus cluster check` find it by the first, and environments let in the second.
- No new environment can have the name of `ingress.namespace`.
- Traefik there needs `externalTrafficPolicy: Local` on its Service, no `allowExternalNameServices`, and entry points named `web` and `websecure`.

The namespace and the Secrets come first; the chart names them and never holds them. `ploceus server secrets --make` makes the certificates, with the key of a cluster admin:

```bash
ploceus server secrets --make          # says what it would do, and changes nothing
ploceus server secrets --make --yes    # does it
```

Before the chart it makes the namespace `ploceus-system`, when it isn't there, and the Secret of the webhook, both under the names that the chart has by default; another name in the values needs a Secret by hand. It prints the authority of the webhook as a piece for the values, on stdout. The Secrets of the builder wait for the chart, which makes `ploceus-builds`: run the command again after it. It never replaces a Secret. Its certificates last ten years and nothing renews them; a tool such as External Secrets or cert-manager [may make them instead](#which-secrets-are-missing). By hand, make each of [those Secrets](#which-secrets-are-missing) with `kubectl create secret`, under the names and with the keys of the table there.

A file with what differs per cluster, `values.yaml`. [platform/chart/values.yaml](../platform/chart/values.yaml) explains every setting; a missing or unknown one is refused.

```yaml
image: registry.example:443/ploceus@sha256:<digest>
domain: dev.example
storage: {class: ploceus, provisioner: rancher.io/local-path}   # leave provisioner out for a class that exists
registry:
  address: "registry.example:443"
  login: registry-login                      # no login for a registry without one
  ca: |                                      # leave out for a certificate of a public authority
    <the whole of registry-ca.pem, every line indented like this one>
network: {pods: 10.244.0.0/16}   # machine: only for a cluster that reaches its own page around the ingress controller
cluster: {address: "https://127.0.0.1:6443"}   # the API server as laptops reach it; without it no command line signs in
certificates:                    # the command printed this, down to the last line of the certificate
  webhook:
    ca: |
      -----BEGIN CERTIFICATE-----
      <the lines that it printed>
      -----END CERTIFICATE-----
  builder: {fingerprint: "<of the builder's certificate>"}   # optional, leave out at first: another one restarts the builder
environments:
  secretStore: vault
  variables: {API_TOKEN: api-token}
  infraChart: oci://registry.example:443/infra/chart
policy: {deleteAfter: 14d}   # optional: the times that git decides, see "Other times"
teamLimits: {environments: 5}   # optional: the limits of every team, see "Standard limits"
wake: {onVisit: true}   # optional: opening the address of a sleeping service wakes it, see "Wake by opening the address"
catalog: {organisations: [example]}   # optional: their public repositories, see "Repositories of organisations"
```

Before `helm`, ask the cluster whether it takes these values, with the key of a cluster admin:

```bash
ploceus cluster check -f values.yaml
```

Its first line names the API server that it asks; [a cluster elsewhere](#a-cluster-elsewhere) you choose first with `ploceus cluster use`. It only reads, and no Secret; of the file it looks at the settings of this table and shows no other. It ends with 1 when something is in the way or couldn't be read; a remark doesn't change that. It also says what it can't see before the installation.

| It looks at | In the way |
|---|---|
| `domain` and `scheme` | with `scheme` other than `https`, a `domain` whose last label is `dev` or `app` is a remark: browsers open names under those over https alone, so nobody can open an environment there |
| the version of the API server | below 1.30; above 1.37 is a remark |
| `storage.class` | empty; no such class while `storage.provisioner` is empty; while it is set, a class that the release `ploceus` in `ploceus-system` didn't make. Remarks: without `provisioner`, a `volumeBindingMode` other than `WaitForFirstConsumer` (a disk can be made where its pod can't run) and a `reclaimPolicy` other than `Delete` (volumes of a deleted environment stay) |
| the pods that run, but those on the network of their node | `network.pods` is empty, or doesn't hold their addresses of its family |
| `ingress` | no Traefik with `ingress.labels` there; `allowExternalNameServices`; its Service without `externalTrafficPolicy: Local`; its namespace is an environment; pods without the labels |
| `environments.secretStore`, when set | no External Secrets, or no ClusterSecretStore of that name |
| `metrics.k8s.io` | not served is a remark: the page shows no use of CPU and memory |

```bash
helm upgrade --install ploceus platform/chart -n ploceus-system -f values.yaml
ploceus server secrets --make --yes          # now the Secrets of the builder
kubectl -n ploceus-system rollout status statefulset/server
ploceus server secrets                       # which Secrets are missing: see "Which Secrets are missing"
# One run for each check: Helm stops at the first that fails, and "--logs" doesn't find the pod in ploceus-builds.
helm -n ploceus-system test ploceus --filter name=network-check
kubectl -n ploceus-system logs pod/network-check   # "closed": this cluster enforces network policies
helm -n ploceus-system test ploceus --filter name=builds-check
kubectl -n ploceus-builds logs pod/builds-check    # "builds: in order": the policy "builds" holds
```

For a registry that asks for a login, builds need it in a Secret in `ploceus-builds` too, which `registry.login` in the values names. `registry.json` is in the form of Docker's `config.json`: the name in `auths` is exactly `registry.address`, with the port when that has one: `{"auths": {"registry.example:443": {"auth": "<base64 of name:password>"}}}`.

```bash
kubectl -n ploceus-builds create secret generic registry-login --type=kubernetes.io/dockerconfigjson --from-file=.dockerconfigjson=registry.json
```

The registry is asked over TLS. For one with a certificate of an authority of its own, give the authority to the chart as `registry.ca`. The builder, deploys, removals and the server's deploys then check the registry against it. A registry that shows a certificate that this authority didn't sign gets no login, and the deploy says so. The chart gives the nodes nothing: they need the authority in their own settings. A deploy from a laptop gets nothing from the chart either: it needs the authority in `.state/registry-ca.pem`, or in the file that `PLOCEUS_REGISTRY_CA` names, and the login in `.state/registry.json` or `PLOCEUS_REGISTRY_LOGIN`. Another authority, or another setting of the builder, restarts the builder, which ends the builds that run.

`registry: {insecure: true}` asks over plain http, only for a registry without a login: together with `registry.login` or `registry.ca`, or without the port in `registry.address`, it is refused. A deploy from a laptop to a registry of your own over plain http needs `PLOCEUS_PLAIN_HTTP=true`.

- The two `ca` values are certificates as text; `--set-file certificates.webhook.ca=webhook-ca.pem` and `--set-file registry.ca=registry-ca.pem` do the same from a file.
- The piece for the values is printed once. The certificate is in the Secret too: `kubectl -n ploceus-system get secret webhook-tls -o jsonpath='{.data.tls\.crt}' | base64 -d`.
- The `fingerprint` of the builder's certificate is optional: with it, an upgrade with another one, or that leaves it out, restarts the builder; without, restart it yourself after a renewal. This prints it: `kubectl -n ploceus-system get secret buildkit-tls -o jsonpath='{.data.cert\.pem}' | base64 -d | openssl x509 -noout -fingerprint -sha256 | cut -d= -f2`.
- With certificates of your own, `certificates.webhook.ca` is the certificate of the authority that signed `tls.crt`; for a self-signed one it is `tls.crt` itself. `'not' failed` on `certificates.webhook.ca` or `registry.ca` means that the file doesn't start with `-----BEGIN CERTIFICATE-----`, or holds a private key.
- Run both `helm test` commands after the server is ready and read their logs: a server that isn't there looks as closed as one behind a policy.
- The server answers only after the API server refused what each of its eleven admission policies forbids. Until then it isn't ready, and its log names the policy. In a cluster without External Secrets, with no `environments.secretStore`, there is nothing for one of them to guard: the log says that it is passed over.
- An upgrade that changes the settings of the builder starts it again, which ends the builds of that moment.
- A pod that is made in an environment in the first seconds of an installation or upgrade can be [refused](#what-a-pod-may-not-do), until the webhook that serves it is there. Its controller tries again. So can a [NetworkPolicy](#closed-for-other-environments) that is made or changed then: try again.
- When `ploceus policy set` made the ConfigMap `ploceus-policy` before the chart did, add `--take-ownership` (Helm 3.17 or later) to the upgrade: without it Helm refuses to touch the ConfigMap. Its settings stay.
- Upgrade with the same command and the same file; environments go on meanwhile. Never uninstall to upgrade, and don't let Helm roll back or clean up after a failed run: both delete what people made.
- After an upgrade from a version that didn't clean up by itself, the open environments of who is blocked or out of their team are cleaned up in the first round of the server. Unblock or put back before the upgrade whoever should keep theirs; afterwards an admin of the team [opens](#redeploy) it.
- An upgrade makes whoever may change an environment `admin` of its namespace [in Kubernetes](#in-kubernetes). A version without this keeps no binding right, while keys still work: after going back to one, delete the bindings with `kubectl get rolebindings -A --field-selector metadata.name=ploceus-people -o jsonpath='{range .items[*]}{.metadata.namespace}{"\n"}{end}' | xargs -I{} kubectl -n {} delete rolebinding ploceus-people`.
- An upgrade removes the account `developer` and its binding from [environments of a person](#what-cant-be-made-in-an-environment-with-a-person), within seconds after the server runs. That ends every file with a key of `developer` there, and a pod that names the account, with `serviceAccountName: developer`, doesn't start again: give it an account of its own. The token of one that runs ends too. This finds those pods, and the workloads that would make one:

  ```bash
  kubectl get pods,deployments,statefulsets,daemonsets,cronjobs -A -o json |
    jq -r --argjson ns "$(kubectl get namespaces -l ploceus.dev/person -o json | jq -c '[.items[].metadata.name]')" '.items[]
      | select(IN(.metadata.namespace; $ns[]))
      | select((.spec.jobTemplate.spec.template.spec // .spec.template.spec // .spec).serviceAccountName == "developer")
      | "\(.metadata.namespace) \(.kind)/\(.metadata.name)"'
  ```

  Opening a cleaned environment during the upgrade can fail once: ask again.
- An upgrade that was killed leaves a note that stops the next one. Delete it, which removes no object, and upgrade again: `kubectl -n ploceus-system delete secret -l 'owner=helm,name=ploceus,status in (pending-install,pending-upgrade,pending-rollback)'`.
- What is already in an environment and that a rule would refuse now stays: a Service, an Ingress, a pod with `NET_RAW`. [`ploceus server check`](#what-is-in-the-way-of-an-address) names it.
- Environments whose names can't be [told apart in addresses](#environments-of-a-person-and-a-team), one name ending on a dash and the other one, stay too, and each of such a pair can take addresses of the other. Deleting one of them solves it. This lists the pairs, the shorter name first:

  ```bash
  kubectl get namespaces -l ploceus.dev/env -o json |
    jq -r '[.items[].metadata.name] as $all | $all[] as $a | $all[] as $b | select($b | endswith("-" + $a)) | "\($a) \($b)"'
  ```
- `network.machine` is an IPv4 address with a port, such as `192.168.65.254:18088` and not one that is [closed](#closed-for-other-environments), by which pods reach the page of the server around the ingress controller, as on Docker Desktop. No pod of an environment, of `ploceus-shared` or of `ploceus-builds` and no `RUN` step then reaches that port of it, and environments, `ploceus-shared` and `RUN` steps reach nothing outside the cluster over IPv6. It takes network policies that count a pod as an address, as those of k3s.
- `network.dns` lists the addresses of a DNS server on the node, such as `169.254.10.11`. Set it where the `nameserver` in `/etc/resolv.conf` of a pod of the cluster starts with `169.254`: everything that people run is [kept from that range](#closed-for-other-environments), so it finds no names. Environments, `ploceus-shared`, the builder and the pods of `ploceus-builds` may then ask those addresses on port 53, over UDP and TCP, and nothing else there. `helm test` shows whether it works, as some network engines count an address of the node in another way. Without it, nothing of this is installed. An upgrade that adds an address in `169.254.0.0/16` can be refused at the NetworkPolicy `ploceus-machine` of `ploceus-shared`, as the webhook still runs with the old list: run it again.
- `storage.class` can't change after the installation.
- `wake.onVisit` is off. With it, opening the address of a sleeping service wakes it; it needs `ingress.namespace` and `ingress.labels`, and [Wake by opening the address](#wake-by-opening-the-address) says what a visit does and doesn't do.
- `page.open` makes the address of the page, with the certificate of the Secret that `page.tls` names. It is off: [Open the server for a team](#open-the-server-for-a-team) says when to set it.
- Without `environments.infraChart` the chart is `oci://registry.local:5000/demo/demo-infra`, that of the local registry. For a chart in the registry of `registry.address`, write the address the same in both, with or without the port: only then do `registry.ca` and plain http count for it.
- A server whose image didn't start stays stuck, also after a good upgrade: `kubectl -n ploceus-system delete pod server-0`.

### Which Secrets are missing

```bash
ploceus server secrets      # with the key of a cluster admin
```

Without `--make` it asks the cluster which Secrets the installation needs, and says of each whether it is there with its keys filled, and what doesn't work without it. It reads the names of the keys and the type, never a value. It ends with 1 when one is missing, unfit or couldn't be read. The names of the webhook's and the builder's Secret are those of the values, that of the page is read from the Ingress `server`; the table has the defaults.

| Secret | Read by | Without it | One that comes after the chart | One that is replaced |
|---|---|---|---|---|
| `ploceus-system/webhook-tls`: `tls.crt`, `tls.key` | webhook | it doesn't start; no pod, Ingress, volume or NetworkPolicy is made in an environment, and no pod, Ingress or NetworkPolicy in the shared infra | taken up: the pod waits for it | taken up within about a minute and a half, without a restart; one of another authority needs that one in `certificates.webhook.ca` first |
| `ploceus-system/buildkit-tls`: `ca.pem`, `cert.pem`, `key.pem` | builder | it doesn't start; no image is built | taken up: the pod waits for it | read at start: `kubectl -n ploceus-system rollout restart statefulset/buildkit`, which ends the builds that run. Another `certificates.builder.fingerprint` does it too |
| `ploceus-builds/builder-client`: `ca.pem`, `cert.pem`, `key.pem` | each deploy of the server | the deploy waits, and fails after an hour | taken up by a deploy that still waits and by each next one | taken up by the next deploy |
| the Secret of `registry.login`, in `ploceus-builds`: `.dockerconfigjson`, type `kubernetes.io/dockerconfigjson` | each deploy, removal and shared install of the server | it waits, and fails after an hour | taken up by one that still waits and by each next one | taken up by the next one |
| `ploceus-system/ploceus-tls`: `tls.crt`, `tls.key`, only when the Ingress `server` names it, as with [`page.open`](#open-the-server-for-a-team) | ingress controller | browsers get a certificate of the ingress controller that isn't for the page | taken up by the ingress controller | taken up by the ingress controller |
| `ploceus-system/ploceus-login`: `client-secret`, only with [sign-in](#signing-in) settings | server | sign-in is off | the server reads the file each time; if sign-in stays off, start the server again | see [Signing in](#signing-in) |

At most four deploys, removals and shared installs go on at the same time. One that waits for its Secret counts, so four of them hold up every other one.

`ploceus server secrets --make` makes the three of the webhook and the builder that are missing, and with `--yes` only; it says of each what it would do without it. It only creates: a Secret that is there stays, also an unfit one, which you delete first. The two of the builder are one set of one authority, whose key is thrown away: they are made only when neither is there, and when the second can't be made, the first is deleted again, unless it was written to meanwhile. Of a webhook Secret that is there it also gives the command that reads its certificate back for the values. Before the chart only the webhook's is made. The certificate of the page it doesn't make or name. The login of the registry and `ploceus-login` it only names, and they don't change how it ends: with 1 when a Secret of the webhook or the builder is unfit or only one of the builder's two is there, or when something can't be read or made, else with 0. The certificates are ECDSA P-256, last ten years and are renewed by nothing. The webhook's is self-signed for `webhook.ploceus-system.svc`; the builder's are for `buildkit.ploceus-system` and `127.0.0.1`.

External Secrets, cert-manager or another tool can make them instead, in the namespaces of the table; `ploceus-builds` is made by the chart. The webhook takes up a certificate that such a tool renews; the builder needs the restart of the table.

A renewal of the webhook by another authority, which every new self-signed certificate is, needs the new authority in `certificates.webhook.ca`: between the renewal and the upgrade, no pod and no NetworkPolicy is made in an environment. To bridge that, put both in `ca`, the old and the new one after the other, and upgrade; then renew the Secret; then, after a minute and a half, leave out the old one and upgrade again.

### What is in the way of an address

A rule on what an environment may make leaves what was there before. Of the other namespaces, only `ploceus-shared` has the rules on Ingresses and `NET_RAW`. As a cluster admin, this names everything that keeps an address of the server from being safe:

```bash
ploceus server check                        # or: ploceus server check http://ui.dev.example
```

Without an address it takes `login.address` when that has a name for a host, else `http://ui.<domain><port>` of the server. The first line says which. Each further line is one object: its kind, namespace and name, why, and what to do. With anything named, or anything that couldn't be read, it ends with 1. It only reads: it restarts and deletes nothing.

| It names | When |
|---|---|
| an Ingress, in any namespace | it has the host of the address, a name below it, a wildcard that covers it, a rule without a host or a `defaultBackend`. The one of the server, in `ploceus-system` to the Service `server`, is not named |
| an Ingress of an environment or of `ploceus-shared`, a Service of an environment | the rule on [hosts](#which-hosts-an-ingress-takes) or on [Services](#how-far-a-service-reaches) would refuse it now |
| a pod of an environment or of `ploceus-shared` | it has [`NET_RAW`](#what-a-pod-may-not-do). The line says how it starts again; sleeping and waking an environment also gives its Deployments and StatefulSets new pods |
| a route of Traefik (`IngressRoute`, `IngressRouteTCP`) or of Gateway | in an environment every one. Elsewhere one that is on `web` or `websecure`, or doesn't say where, and isn't plainly for other hosts only |
| the ClusterRole `admin`, which people have in their environments | it may write Endpoints, EndpointSlices or one of those routes |
| Traefik, the Deployment or DaemonSet in `ingress.namespace` with `ingress.labels` | the arguments of its container have `allowExternalNameServices`: an `ExternalName` Service of an environment can then be the backend of a route |
| the same Deployment or DaemonSet | it has `ingress.labels` and the pods of its template don't: no environment lets them in, so no address works |
| an admission policy of Ploceus, or its binding | it isn't there or doesn't deny |
| an environment or `ploceus-shared` | it has no NetworkPolicy [`ploceus-machine`](#closed-for-other-environments), or one that isn't the server's |
| a NetworkPolicy of an environment or of `ploceus-shared` | it lets out to a [closed address](#closed-for-other-environments), so it would be refused now; the line names the rule. Not `ploceus-machine`: the row above names that one, by its namespace |
| the Service of Traefik: in `ingress.namespace` of the chart, with a selector that matches the pods of that Deployment or DaemonSet | its `externalTrafficPolicy` isn't `Local`, so the server can't tell who asks |
| the namespace of `ingress.namespace` | it is an environment |
| an environment | its NetworkPolicy `ploceus-environment` doesn't let in the pods of [`ingress`](#install-with-the-chart): make it again, on the page or for one without a person with `ploceus env create`. One without that policy isn't named |

An Ingress in any namespace with a path of other characters than letters, digits and `. _ ~ / -` is in the way too. A policy of your own that opens the way by the machine again isn't named.

## A cluster elsewhere

The folder of the credentials belongs to one cluster: one on this machine, or the one of its record, `cluster.json`.

**A developer** makes that record by signing in at the address of the server:

```bash
export PLOCEUS_HOME=$HOME/.ploceus/example          # a folder for this cluster alone
ploceus login https://<host>[:port]                 # prints the address and the fingerprint of the cluster
```

Typing the address is the choice: the record takes the cluster that this server names, by address and certificate authority. So give only an address that you know. A kept address, or the default one, chooses nothing, and neither does a server on this machine or a port-forward: they are taken only when the record already has the cluster that is named. `ploceus logout` removes the record, also when the session is over or the server doesn't answer; a session that is over keeps it, to sign in again.

- The server has to name `https://<host>[:port]` without a user, path, query or fragment, and an authority with nothing but certificates in it.
- A folder with a key of another cluster, or a file that can't be read, is refused, as `cluster use` does it. `login_key.yaml` counts only while there is a sign-in.
- A sign-in that is refused ends its session at the server too.
- When the server names another cluster than the record has, the sign-in is refused with both addresses and fingerprints: run `ploceus logout` and sign in again, or `ploceus cluster forget` for a record of an admin.
- Loopback addresses, `localhost` and names under it are this machine: a cluster there is taken at `127.0.0.1` only.

**A cluster admin** makes that record from a kubeconfig file of their own and one of its contexts:

```bash
export PLOCEUS_HOME=$HOME/.ploceus/example          # a folder for this cluster alone
ploceus cluster use --kubeconfig admin.conf --context example          # says what it would do, writes nothing
ploceus cluster use --kubeconfig admin.conf --context example --yes
ploceus cluster                                     # which cluster the folder takes
```

Both flags are needed, only this command takes them, and nothing stands in for one: `KUBECONFIG`, `~/.kube/config` and the current context of the file have no say. The file is read with `kubectl` and the cluster isn't asked. The command shows the address, the fingerprint of the certificate authority, `tls-server-name` and how the file signs in, never a value of it. With `--yes` it writes the record, and then `admin.yaml`: a **copy of that context with its key**, readable by you alone. From then on the folder takes no file of another cluster, by address and certificate authority. A program that the file names to sign in (an exec plugin) runs with your rights at every command.

Refused:

- an address that isn't https, or has a user or a query; `insecure-skip-tls-verify`; a `proxy-url`; no certificate authority;
- a cluster on this machine, which needs no choice when the file names it `127.0.0.1`;
- an exec plugin whose program is a relative path (a name that is looked up in the `PATH` is fine), a relative `tokenFile`, `auth-provider`, `as`, `as-uid`, `as-groups`, `as-user-extra`;
- a user without a client certificate with its key, a token, a `tokenFile`, a user name with a password or a program;
- a folder that holds a record or a kubeconfig of another cluster, such as `admin.yaml`, `<environment>.yaml`, `<environment>.toolbox.yaml`, or the `login_key.yaml` of a sign-in, or one of these that can't be read, or a sign-in without its kubeconfig (`ploceus logout`). The `login_key.yaml` that a logout leaves doesn't count.

The same command for the same cluster goes through again: that finishes a run that was cut off, and puts a new key in.

What works in such a folder:

| Command | In a folder of a cluster elsewhere |
|---|---|
| `env list`, `env persist`, `env delete`, `policy`, `people`, `backup`, `restore`, `audit`, `server check`, `server secrets`, `cluster check` | yes, with the key of the cluster admin |
| `ui --cluster` | yes, while the server has no address with a name |
| `status`, `logs`, `exec`, `explain`, `compare`, `sleep`, `wake`, `restart`, `env extend`, `connect`, `run` | with the key of `ploceus login`, or a file `<environment>.yaml` of that cluster in the folder: `cluster use` writes none |
| [MCP](#coding-agents) | `environments`; of one environment as the row above |
| `deploy` (also over MCP), `push` (also `--watch`), `destroy`, `env create`, `shared install` | no: use the page of the server |
| `ui` | no: its page has no login and uses the key of a cluster admin. A page that runs already stops answering |
| `login` | yes, at the address of the server of this cluster. Without an address it takes the kept one, else it says to name one |
| `check`, `version`, `cluster`, `cluster use`, `cluster forget` | need no cluster |

The builder, the registry on a port of this machine, the container network and the settings for the secret store are those of this machine alone, and the certificate of the builder and the login of the registry reach the builds and images of every environment: that is why deploys start on the page of the server.

To undo it, `ploceus cluster forget` removes `admin.yaml`, the copies `admin.yaml.<digits>` that an interrupted write leaves, and the record. It keeps them all, and says why, when `admin.yaml` is of another cluster or can't be read (remove it by hand), or when the folder holds a sign-in: run `ploceus logout` first.

Tried: at another address of a local cluster, by the cluster tests. Not tried: a sign-in over https at a real host, and a cluster in a cloud.

## On AKS

What this section says comes from the documentation of Azure and from reading the code. Nobody tried it on AKS yet.

**The cluster.** AKS Standard; AKS Automatic refuses privileged pods, and the builder is one.

- Network policies aren't on by themselves: choose them when the cluster is made, with the Cilium data plane (`--network-dataplane cilium`, `--network-plugin azure --network-plugin-mode overlay`).
- With Cilium an address range in a policy never counts a pod or a node. The policies of Ploceus let out to pods by a selector, which goes on working. What runs on the network of a node isn't reached from an environment there.
- A node carries few disks: 4 for a D2s_v5, 8 for a D4s_v5. The [queue](#with-a-node-autoscaler) counts them: every volume of an environment is a disk.
- The volume of the [runs](#run-a-build-in-the-cluster) of a repository is such a disk. A class can give a larger disk than the [size asked](#caches). It hangs on one node at a time, and a disk of one zone holds the pod of the run in that zone. Attaching it makes a run take longer to start.
- LocalDNS gives pods a name server on the node, `169.254.10.11`. Whether it is on: the `nameserver` in `/etc/resolv.conf` of a pod starts with `169.254`. Then [set `network.dns`](#install-with-the-chart).
- Azure has a lock of its own for the address where it answers machines, in preview (`--enable-imds-restriction`). It comes on top of the policy of Ploceus, and some add-ons don't go with it.

**Traefik.** In a namespace of its own, `traefik`, with the chart of Traefik; not in `kube-system`, as [the chart](#install-with-the-chart) says for a managed cluster. On its Service:

| Setting | Why |
|---|---|
| `service.spec.externalTrafficPolicy: Local` | the server tells who asks by what Traefik says |
| the annotation `service.beta.kubernetes.io/azure-load-balancer-internal: "true"` | an address inside the network of the company only. Without it every service of every environment is open to the internet |

With `scheme: https`, Traefik needs a wildcard certificate: [step 2 of Open the server for a team](#open-the-server-for-a-team).

**The registry**, Azure Container Registry. The nodes:

```bash
az aks update --resource-group <group> --name <cluster> --attach-acr <registry>
```

The builder and the deploys: a token of the registry in the Secret of [`registry.login`](#which-secrets-are-missing), with a scope map that may read and write `*`; then a push makes a repository that isn't there. Such a token doesn't end by itself: note when to renew it. Its certificate is of a public authority: no `registry.ca`.

The login of the nodes covers images named without a port, such as `image` below, so leave it out of `registry.address` too.

**The kubeconfig** of a [cluster admin](#a-cluster-elsewhere), before `ploceus cluster check`:

```bash
az aks get-credentials --resource-group <group> --name <cluster> --file admin.conf
ploceus cluster use --kubeconfig admin.conf --context <cluster> --yes
```

A file that signs in with `kubelogin` works.

**The values**, as `values.yaml` for the [`helm upgrade`](#install-with-the-chart). Names and public addresses are examples.

```yaml
image: example.azurecr.io/ploceus@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
domain: dev.example.test
scheme: https                                    # Traefik needs a wildcard certificate: see "Traefik" above
storage: {class: managed-csi}                    # a class of AKS, so no provisioner; it waits for the first pod and deletes along
registry:
  address: example.azurecr.io
  login: registry-login                          # the Secret of "The registry" above
network:
  pods: 10.244.0.0/16                            # the pods, by default in overlay mode
  inside: [10.224.0.0/16, 192.0.2.10/32]         # the nodes by default, and the public address the cluster goes out with
  dns: [169.254.10.11]                           # only where LocalDNS is on: see "The cluster" above
ingress:
  namespace: traefik
  labels: {app.kubernetes.io/name: traefik}
cluster: {address: "https://api.example.test:443"}              # the API server as laptops reach it
login:
  clientID: <client ID of the GitHub App>
  address: https://ploceus.example.test
  admin: {name: <your account>, id: "<your account number>"}     # the first global admin, as step 3 of "Open the server for a team" says
page: {open: false}                              # true after step 4 of "Open the server for a team"
wake: {maxNodes: 5}                              # the autoscaler of the cluster; see "With a node autoscaler"
# certificates.webhook.ca: "ploceus server secrets --make --yes" prints it; paste it here, or give it with
# --set-file certificates.webhook.ca=webhook-ca.pem
```

**The checks.** Install in the order of [Install with the chart](#install-with-the-chart), with its `helm test` commands and their logs. When a check fails:

| The check says | What it means |
|---|---|
| `this cluster ignores network policies: every pod can reach the server` | the policies aren't enforced: the cluster was made without a network policy engine. Don't go on |
| `builds can't look up names` | no names: LocalDNS, so [set `network.dns`](#install-with-the-chart). It lets out to a range, and whether Cilium counts a name server on the node in one is untried: when the check goes on failing, report it |
| `builds can't reach the API server (curl: …)` | the API server isn't reached: its address may be one that Cilium doesn't count in a range. This is the point to report, with what the test said |
| `builds can reach other pods: this cluster doesn't enforce the policy "builds"` | as `network-check`: the policies aren't enforced. Don't go on |
| `builds can reach the address where a cloud hands out keys` | a build can get the rights of the machine in Azure. Don't go on |
| `this pod can't reach anything` | the network of the pods itself doesn't work, so the check says nothing about the policies |

**What differs for applications.**

- A disk of Azure belongs to root and holds a folder `lost+found`: a pod that doesn't run as root needs `fsGroup`, and Postgres a folder below the mount (`PGDATA`). On the local cluster neither shows.
- A disk is at one node at a time. A Deployment with a volume needs `strategy: {type: Recreate}`, or its new version waits for the disk of the old one; `ploceus explain` says so.
- With more than one zone, `managed-csi` makes disks that every zone can use from Kubernetes 1.29 on. A class of your own with LRS ties an environment to one zone.
- An app that got its rights in Azure from the machine gets none in an environment: [give it a key of its own as a Secret](#closed-for-other-environments).

## Describe a repository

A `ploceus.yaml` in the root of the repository:

```yaml
name: shop
exec:
  image: maven:3-eclipse-temurin-21
  memory: 4Gi     # request and limit
  cpu: "2"
  timeout: 1h     # at most 6h
  reports: ["**/target/surefire-reports"]   # files that come back
  cache: [/root/.m2/repository]             # folders that the next run finds again
  cacheSize: 20Gi                           # of the volume with source and caches
infra:
  needs: [postgres, redis]     # components of the infra chart
  version: ~1.4                # optional; without it the latest release
build:
  service: {context: .}        # also: dockerfile, target, args
deploy:
  - name: Set the image
    command: cd k8s && kustomize edit set image service=${PLOCEUS_BUILD_SERVICE_IMAGE}
  - name: Apply
    command: kubectl apply -k k8s
```

The `exec` section holds the settings of builds and tests in the cluster; a flag of `ploceus exec` replaces a
setting. An empty `image` is refused; an empty `memory` or `cpu` is left out, as is `timeout:` with nothing after it,
while `timeout: ""` is refused. `reports` is a list of patterns of the files that come back from a run, relative to the
root of the repository; `ploceus check` names a wrong one, and `--report` replaces the whole list. `cache` is a list of
[folders that the next run finds again](#caches), written out in full; `ploceus check` names a wrong
one, and `--cache` replaces the whole list. `cacheSize` is the [size of the volume](#caches), from `1Gi` to `100Gi`;
`--cache-size` replaces it. A server with an older Ploceus refuses a `ploceus.yaml` with a setting of
`exec` that it doesn't know, such as `cache` or `cacheSize`, so upgrade the server first.

`ploceus check <dir>...` reads the `ploceus.yaml` of every folder it is given and says what stands in the way of a deploy, each time naming the place that is wrong: something of another type than what goes at a place of the file, such as `build: hello`, `infra takes a map with needs` or `infra.version takes text`; a key it doesn't know, such as `infra.extra is not supported` or `deploy command 1: nmae is not supported`; a command that is no text, named by its number, such as `deploy command 2 takes text or a map with command`; a name that says more than a name; a build argument that tells the builder what to do; a section it doesn't know; a file with no deploy section. Given no folder it prints nothing and says to name one. `build`, `dev`, a key of a build or a build argument with nothing behind it is left out: `build:` alone is no problem. A command is text too: `yes` or a number is refused. `name` is taken as written. Elsewhere, where text goes, an unquoted number or `yes` is what YAML makes of it: `1.20` becomes `1.2`, `yes` becomes `true` and a long number can come out with an exponent. Put quotes around it to keep it as written.

It prints one line per folder and looks at all of them, also when the first is wrong. It ends with 1 when a folder can't be read or can't be deployed, and with 0 only when all of them can: what a pipeline asks for.

```bash
ploceus check .    # the step of a build that says whether the repository can be deployed
```

A deploy that succeeds ends with the time each of its steps took, and how long the one before it took. In the UI the tab Times of a repository compares the last five.

When no Deployment or StatefulSet changed, nothing restarts; to have pods pick up a changed ConfigMap, put a hash of it in its name, as kustomize's `configMapGenerator` does.

The same source isn't built again within a day in the same environment: the deploy takes the last image, when the registry still has it. The last build counts only after a deploy whose commands succeeded. The source is the build's folder, `Dockerfile`, `.dockerignore`, target, arguments and platform. The deploy commands always run.

- `ploceus deploy --build` builds anyway, for example for a newer base image.
- A Dockerfile with `ADD` always builds, and so does a folder of more than 20,000 files or 200 MB.
- Name `.git` and build output in `.dockerignore`, without patterns: otherwise every change there builds. A `.dockerignore` with a `!` line leaves nothing out: then everything counts.

The registry asks for a login. `local/up.sh` makes it, gives it to the node without restarting k3s, and keeps it in `.state/registry.json`; builds, the infra chart and pushes use it, deploy commands don't get it. When the running node doesn't take it, `local/up.sh` leaves the registry without a login and ends with an error. All checkouts on a cluster share the login: run `local/up.sh` in a checkout that has none or another one. `PLOCEUS_REGISTRY_LOGIN` names another file.

The local registry speaks TLS, with an authority of its own that the nodes, the builder and deploys check. `local/up.sh` makes it, and writes its certificate to `.state/registry-ca.pem`, which deploys from the checkout use.

- A cluster whose registry speaks plain http goes over to TLS by `local/up.sh`: images stay, k3s isn't restarted, and pulls go on. Deploys can fail until it is done, so run it when nobody deploys, then in every other checkout. A run that stops halfway is finished by the next.
- The certificates last ten years; `local/up.sh` makes them again when it runs in the last month. Run it in the other checkouts then too.
- `local/up.sh` of a version for plain http stops with `login.yaml.new: Is a directory`, before it changes anything. Use the `up.sh` of this version.
- `PLOCEUS_PLAIN_HTTP=true` is about your own registry only, that of `PLOCEUS_REGISTRY`: an infra chart from another one isn't asked over plain http. With a login or an authority it is refused.

All environments build on one builder in the cluster. It answers only who has its certificate, so no pod and no build step can use it. A `RUN` step has a network of its own, not that of the builder's pod: it doesn't see the traffic of other pods, and connects through the builder to what the builder's pod reaches, the internet included, and not [what is closed for everything that people run](#closed-for-other-environments). `RUN --network=host` is refused. The steps that run at the same moment share that network, those of other builds too, so they can disturb each other. `local/up.sh` makes the certificates with `openssl`, keeps the one for builds in `.state/builder/` and restarts the builder when they change. They last a year; `local/up.sh` makes them again when it runs in the last month.

- All checkouts on a cluster share the certificates: `local/up.sh` takes the ones that the cluster has. After new ones are made, run it in the other checkouts too.
- `RUN --mount=type=cache` folders are kept per environment.
- A `# syntax=` line can name `docker/dockerfile` only, and not an experimental version below 1.1.3: that one would share cache folders between environments.
- The name of an argument can't be `DOCKER_AUTH_CONFIG`, start with `BUILDKIT_` or hold a variable.
- `name` and the names under `build` hold only letters, digits, `.`, `_` and `-`.

"Done" means that every service is ready. Kubernetes can only tell with a readiness probe; a container without one counts as ready as soon as it starts. A deploy and the UI name the containers that lack one.

A deploy waits for the Deployments and StatefulSets that its own commands applied in the environment. One that isn't there when it is done ends the deploy, and says which: `deployed, but not there: shop (Deployment)`. Something removed it, or a command applied it in another namespace: `kubectl` doesn't say which one. For another namespace, take it out of the command or manifest. A command that applies nothing in the environment can get `>&2` instead: a deploy reads only stdout, so it neither waits for nor records what that command applied. What the commands took away again themselves is no error, and goes off the record; `ploceus destroy` still removes what is left of it. A workload with 0 replicas is fine, and so is one that sleeps.

```yaml
containers:
  - name: service
    readinessProbe: {httpGet: {path: /health, port: 8080}, periodSeconds: 2}   # or tcpSocket: {port: 8080}
    # without a port: {exec: {command: [test, -f, /tmp/ready]}}
```

| In the deploy commands | |
|---|---|
| `PLOCEUS_BUILD_<NAME>_IMAGE` | the image that was built |
| `PLOCEUS_NAMESPACE`, `PLOCEUS_NAME`, `PLOCEUS_DOMAIN` | where it goes |
| `PLOCEUS_GIT_COMMIT` | the commit |
| `PLOCEUS_ENV` | a file; `NAME=value` lines in it reach the next commands |

An Ingress with the annotation `ploceus.dev/generate-host: "true"` gets the host `<name>-<namespace>.<domain>`; `ploceus status` shows its address as [the settings say](#open-the-server-for-a-team).

## Compare two environments

`ploceus compare demo test` says what differs between two environments, and how much is the same. It only reads, so it wakes nothing, and you need [a key](#with-which-key) for both.

| | What it says |
|---|---|
| Repositories | the commit and ref in each, or that it is only in one; the same commit under another ref is the same. A last deploy that was applied and failed after that is named, and then the commit does say what runs; one that failed earlier, goes on or never ended, or a working copy, is named too, and then it doesn't; one that is not fully removed says so, and for one that failed or never ended it says when nothing of it is on record there |
| Infra | the chart version, the components, and which run centrally |
| Workloads | a Deployment or StatefulSet, or a container, that only one of the two has |
| Variables | of every container, init containers too, of each Deployment and StatefulSet that is in both: `differs`, `only in demo` or `can't be read in demo` |

A value is never shown. What a Secret or ConfigMap holds is compared, not its name. A value that is written the same in both is the same. The name of an environment in a host name or path doesn't count as a difference: `redis.demo.svc` equals `redis.test.svc`, and `hello-demo.<domain>` equals `hello-test.<domain>`. A reference to something that is missing sets no variable. A value that refers to another, `$(NAME)`, is compared as it is written.

## When a deploy fails

The environment remembers how the last deploy of every repository ended, also one from the command line or from a colleague. The UI and `ploceus status` show it.

| It says | Meaning |
|---|---|
| Deploying | it goes on, on some machine. One that was killed shows this for up to two minutes, and can't be deployed again, or removed from the UI, until then |
| Deploy failed | it ended with this error; the version that is shown is the last one that was applied |
| Recovered | it ended with an error, but every service of it runs steadily by now. Only the UI says this: `ploceus status` still shows the failed deploy, beside services that run |
| Deploy unfinished | it was killed, or its machine lost the cluster; deploy again to finish it |

Beside it the UI says per service why it doesn't run:

| It says | Look at |
|---|---|
| Can't start | the image name, a secret or ConfigMap that isn't there, or a quota or security rule that refuses the pod of a Deployment |
| Crashing | the exit code, and the log of the service |
| No node | why no node takes it, such as too little room for what the service asks |
| Not ready | the last warning about it, such as a readiness probe that fails, or a quota or security rule that refuses the pod of a StatefulSet |

A repository or Infra says "Has a problem" when one of its parts can't start, crashes or is a failed job. How the last deploy ended comes first when that went wrong.

The reason of a deploy holds no output of your commands and no values of variables. The whole log is on the machine that deployed; for a [deploy from the server](#deploy-from-the-server) the page shows it.

What a deploy prints, on the screen and in its log, has `***` for every value of a variable, and for every line of one that has more. Shorter than 4 characters stays. A value that a command changed, such as with `base64`, is not found.

Only one deploy of a repository runs in an environment at a time, wherever it was started; a second one is refused.

"Not fully removed" means that `destroy` goes on elsewhere or stopped halfway; run it again.

A deploy gives up after five crashes or ten minutes. Kubernetes doesn't: it goes on starting the service, with up to five minutes in between. So one that waited for something else can still recover, and deploying again without a change doesn't help.

`ploceus destroy` removes what the deploys of a repository applied, also by one that failed, the first one too, and what a later deploy no longer applies. `ploceus status` says how many such objects are still there. It keeps volumes, what another repository applied, and what is part of the infra. In an environment that is being deleted, or when that can't be read, it removes nothing and says so.

Only what `kubectl` prints is known, such as `deployment.apps/shop created`, and `deployment.apps "shop" deleted` for what a command took away again. So not what `helm` makes, or a command whose output is `-o yaml` or goes to `/dev/null`.

## The infra chart

A normal Helm chart in which every component is a dependency with a `condition`, so it can be switched on by itself. [demo-infra](../local/infra/demo-infra) is an example. Two annotations in its `Chart.yaml` are optional:

```yaml
annotations:
  ploceus.dev/requires: db-seed=postgres       # what a component needs itself
  ploceus.dev/shared: keycloak=keycloak        # what environments can use together: component=service
```

[Shared infra](#shared-infra) runs the shareable parts once for all environments. A repository that wants its own copy lists the component under `infra.own` too.

A service that wakes waits for the infra its own repository lists under `needs`. So list everything it uses. It waits for all infra when its repository has no `infra` section, when several repositories deploy it, or when the chart runs a Deployment or StatefulSet outside these components. It also waits for all infra after an infra rollout that failed, until one succeeds, and after a deploy that stopped halfway, until that repository is deployed again.

`deploy` and `wake <repo>` return once what the repository needs is ready. Other infra may still be starting.

## Shared infra

The components that `ploceus.dev/shared` names run once, in the namespace `ploceus-shared`, and environments reach them under the same short name. Two ways install and upgrade them:

| | By whom | With |
|---|---|---|
| "Shared infra" on the page of the server, under the name and "Admin" (`#/admin/infra`) | a [global admin](#global-admins) | the chart and settings of the server |
| `ploceus shared install`, with `--version` for a version other than the newest | a cluster admin | the chart, `infraValues` and [settings](#settings) of their machine |

The page shows the version and components that run. The only choice there is the version; empty is the newest. "Install" runs it in a Job in `ploceus-builds`, one at a time, which takes a turn among the [Jobs](#deploy-from-the-server) like a deploy. Its output, "Cancel" and the [log](#one-address-for-a-team) are for global admins. A cancel before Helm changes nothing; Helm that is at work finishes first. The Job may do anything in `ploceus-shared` and nothing outside it.

Values of the installed release other than the switches of its components stay: the page then changes nothing and says "shared infra was installed with values of its own; a cluster admin upgrades it with ploceus shared install". It refuses too when it can't read the values.

The rules on [Ingresses](#which-hosts-an-ingress-takes) and [pods](#what-a-pod-may-not-do) hold in `ploceus-shared` as in an environment, its hosts being `<name>-ploceus-shared.<domain>`. So no environment is made whose addresses can't be told apart from those, such as one named `shared`. Pod Security `baseline` is enforced there.

## Closed for other environments

A pod can't reach a pod or service of another environment. An Ingress address stays open to all who reach the ingress controller, and shared infra to every environment. Other pods don't get in, so shared infra can't call into an environment.

A cloud answers the machines of a cluster at addresses of its own. They are closed for environments, for `ploceus-shared`, for the deploys in `ploceus-builds` and for the `RUN` steps of the builder, on every cluster:

| | closed |
|---|---|
| IPv4 | `169.254.0.0/16`, `168.63.129.16/32` |
| IPv6 | `fe80::/10`, `fd00:ec2::254/128`, `fd00:ec2::23/128`, `fd00:c1::a9fe:a9fe/128`, `fd20:ce::254/128` |

The deploys reach nothing over IPv6. The addresses of [`network.dns`](#install-with-the-chart) stay open on port 53.

On Docker Desktop a pod also reaches what the machine publishes, the page of the local cluster included, and looks like a browser there. Where the chart has `network.machine`, that port is closed for the same pods and steps, and nothing goes out of the cluster over IPv6; the machine's other ports, the internet and the cluster stay reachable.

The NetworkPolicy `ploceus-machine` does this. Every environment has it, and so has `ploceus-shared`, from the chart; the server writes it in environments, and puts it back within a minute when somebody takes it away or changes it, which takes that right in the whole cluster: the admin of an environment is refused it. A new environment of the server has it before its first pod, one of `ploceus env create` at the next round. The builder has the same rules in `buildkit-machine`.

- Policies only add up, so `ploceus-machine` lets everything else go out: a restrictive egress policy of your own in an environment restricts nothing beside it.
- For the same reason a NetworkPolicy of an environment or of `ploceus-shared` that lets out to one of these addresses is refused, also from a cluster admin. That is a rule of `egress` without `to`, also one for some ports only, or an `ipBlock` that holds such an address and doesn't leave it out with `except`. The refusal names the rule and what to leave out with `except`, or says to remove a block that lies within a closed range. No rule is needed for what isn't closed: it goes out anyway. A rule with selectors only passes, and so do the addresses of `network.dns` on port 53. For DNS, name the DNS pods with a selector.
- One from before stays, and counts, until its `spec` changes: [`ploceus server check`](#what-is-in-the-way-of-an-address) names it.
- The port of `network.machine` is closed by `ploceus-machine` only: a NetworkPolicy of your own in an environment can open it again there.
- A network engine that starts to hold a policy only a moment after a pod started leaves that moment open. Where the cloud has a lock of its own for these addresses, set that too.
- An engine that ignores network policies closes nothing.
- The list is that of AWS, Azure, Google Cloud and Oracle Cloud. Another cloud may use other addresses.
- An app that gets its rights in the cloud from the machine or from an agent on it, such as EKS Pod Identity, gets none here: give it a key of its own as a Secret.
- A policy doesn't hold a pod on the network of its node. Pod Security refuses such pods in environments.

An environment without the NetworkPolicy `ploceus-environment` is open. A cluster admin adds it by making the environment again:

```bash
ploceus env create demo --owner <its owner>
```

`<its owner>` is the name on the label `ploceus.dev/owner` of the namespace, not a login. If it has times of its own, add `--sleep-after` and `--delete-after`, or it follows the policy again. Making it again on the server adds it too, and keeps the times.

## How far a Service reaches

A Service of an environment is of type `ClusterIP`, headless ones too, or `ExternalName`, and has no `externalIPs`: any other could take what is meant for another address in the cluster or on a node. The API server refuses the rest to everybody, cluster admins too, in every environment. `deploy` fails with what it says. To reach a service from outside, use an Ingress; from your machine, `ploceus connect`.

One that was there before stays. It can be deleted, and changed as long as it gets no other type and no new address in `externalIPs`.

## Which hosts an Ingress takes

An Ingress in an environment, or in [shared infra](#shared-infra), names only hosts of its namespace: `<name>-<environment>.<domain>`, with a name of `a-z`, `0-9` and `-`, so one label and no wildcard. `ploceus.dev/generate-host: "true"` [fills it in](#describe-a-repository); the name of the Ingress then has no dot. The address of the page, of the sign-in and of another environment can't be taken. The API server refuses the rest to everybody, cluster admins too, in every environment, and `deploy` fails with what it says:

- every rule has such a host, and there is no `defaultBackend`;
- every entry of `tls` names at least one host, and only such ones, written out: `generate-host` fills in only the hosts of rules;
- of the annotations of Traefik there are only `router.entrypoints`, with `web`, `websecure` or `web,websecure`, and `router.tls`, with `true` or `false`;
- a path starts with `/` and holds only letters, digits and `. _ ~ / -`.

One that was there before stays. It can be deleted, and changed where the `spec` and the annotations of Traefik stay as they are; another change has to meet all of this.

While a service sleeps, the paths below `/.ploceus/` on its address are of the [door](#wake-by-opening-the-address): the page, its state and the one ask that it writes.

## What a pod may not do

No pod of an environment or of [shared infra](#shared-infra) has `NET_RAW`, the capability for raw packets, with which one pod can read and redirect the plain http of others. Every new pod gets it added to `securityContext.capabilities.drop` of each container, init container and debug container (`kubectl debug`), whoever makes it, with or without a person. A pod that asks for it is refused, to cluster admins too. Tools that send or read raw packets, such as `tcpdump` or `arping`, don't work; `ping` can fail, depending on the image. A pod that was there before [keeps it until it starts again](#what-is-in-the-way-of-an-address).

## Work on your own machine

What happens on your own machine starts with a command. The button "Connect" in the bar of the page shows the commands for the environment on screen, with "Copy": "My machine", "AI agent" and "IDE". The page starts nothing on your machine. On the server its "Set up" comes first: the program, and `ploceus login <address of the page>`.

| Goal | Command |
|---|---|
| Deploy the last commit | `ploceus push -n demo` |
| Do that for every new commit | `ploceus push --watch`; while another deploy of the repository runs, the commit waits for it. When another one takes over, such as after your machine slept, it says so and waits for the next commit |
| Deploy a branch or a commit | `ploceus deploy <folder> -n demo --ref <branch or commit>` |
| All services on localhost | `ploceus connect -n demo` |
| Run a service here, against the environment | `ploceus run demo-api -n demo -- <command>` |
| The same, in place of the one in the cluster | `ploceus run demo-api --replace -n demo -- <command>` |
| The variables in a file, for an IDE | `ploceus run demo-api -n demo --env-file .env` |
| In place of the one in the cluster, started by an IDE | `ploceus run demo-api --replace -n demo --env-file .env` |
| Why something in it doesn't run | `ploceus explain -n demo`: the causes in order, what to do about each, and the telling lines of the log. `--json` gives the same to a script, and a name shows one workload and the infra it needs |

`connect` prints every service with its address, and each one that comes or gets another port while it goes on; sleeping services are woken and answer once they run, Ctrl-C ends it. When the environment is connected already it says so, with the addresses.

`run` translates addresses in the variables and in the Spring configuration of the repository to `localhost`. On Java 18 and later, services are also found by their own name.

The variables of the workload come over as it has them, except those that belong to the machine the command runs on: `PATH`, `HOME`, `USER`, `LOGNAME`, `SHELL`, `PWD`, `TMPDIR`, `IFS`, `ENV`, `BASH_ENV`, `SHELLOPTS`, `BASHOPTS` and everything that begins with `LD_`, `DYLD_` or `BASH_FUNC_`, in any case. Others that steer a program, such as `JAVA_TOOL_OPTIONS` and `NODE_OPTIONS`, do come over, as a workload has them on purpose; they can make your program load code, so run only with an environment that you trust. `run` names the ones it leaves out, never their values. The same holds for the file of `--env-file` and for `--replace`.

Without `--ref`, `deploy` sends the files as they are. With it, what isn't committed stays behind, so `--ref HEAD` is the last commit. Nothing is fetched first, and git decides what a name is: a tag or a branch of the checkout, the tag where both have the name, and else the branch of its remote, so one that you only fetched goes by its short name too. What git doesn't know is refused before anything starts, by the name you typed.

### With which key

[`ploceus login`](#signing-in-on-the-command-line) is all that an environment of a person needs: every command above takes its key, and so do `status`, `exec`, `explain`, `logs`, `sleep`, `wake`, `restart`, `destroy`, `compare` and `mcp`. It may what you may: change the environments that you [may change](#who-may-do-what).

| The folder of the credentials has | What is used |
|---|---|
| `<namespace>.yaml`, a file of `ploceus env create` | that file. When the API server refuses it, remove it to use your sign-in, or have `ploceus env create` write a new one for an environment without a person. Ploceus never takes another key by itself |
| no such file, and you signed in | the key of your sign-in |
| neither | nothing; the command says to run `ploceus login` |

- Without a file, name the environment with `-n`: it is only guessed from the files of `ploceus env create`.
- A command that is refused says that you may not change the environment: ask its owner to share it with you, or an admin of its team.
- A session lasts 12 hours. What `connect` and `run` have open goes on after it; a new call says to run `ploceus login` again, and `run --replace` gives the service back.
- Builds still need the certificate of the builder, and the login of the registry and the certificate of its authority when it has them. `local/up.sh` makes these; `login` doesn't give them.

`deploy` and `push` run the commands of the repository in a container, which gets a key:

- With the key of your sign-in, those commands get your key, for at most an hour at a time. It opens every environment that you may change, and `deploy` says so before the first command: deploy only what you trust with that. With a file, they get the key in the file, which opens one environment.
- The key of a **global admin** opens every environment, so it is never handed to the commands of a repository: `deploy` refuses before it builds anything. Use "Workspace" on the page of the server, whose key is for one environment. When the server can't say whether you are one, `deploy` refuses too.
- The container gets a new key between commands when a deploy takes long. A command that runs past the end of the key it began with, which has at least five minutes left, can be cut off by the API server; the error says so.
- The key is in a file of its own, readable by you alone, in a folder `deploy-key-…` among the credentials, which goes when the deploy ends, also after a failure or Ctrl-C. Only `kill -9` or a power cut can leave it; the key in it is dead within the hour. Your session is never in the container.
- A repository that holds the folder of the credentials is refused: set `PLOCEUS_HOME` to a folder outside it.

`destroy` gives the same file to Helm and runs no command of a repository, so a global admin can use it.

### `--replace`

- Traffic for the service comes to your machine and the service stops in the cluster, so messages aren't handled twice.
- Your program must listen on the same port, or use `--port 8080:9090`.
- The service comes back when your command ends (from an IDE: see below). When your machine disappears, the cluster takes it back after about a minute.
- While it is replaced, a deploy of its repository is refused: end `ploceus run` (Ctrl-C), then deploy again. If that machine is gone, wait until the service is back.
- When a sleeping laptop wakes up again, both can run for a fraction of a second.

#### From an IDE

Leave out the command and name a file:

1. `ploceus run demo-api --replace -n demo --env-file .env`, with `--port 8080:9090` when your program listens on another port. End `ploceus connect` first.
2. Wait for `start demo-api now`. The service has stopped in the cluster then, and the file is written.
3. Start or debug the program in your IDE, with the variables of that file. Restart it as often as you like. Requests for the service fail until it listens on `127.0.0.1`.

- Ctrl-C ends it. While something still listens on the port, Ploceus waits: stop the program in your IDE. Then it closes the connection to the environment and gives the service back.
- Without contact with the cluster for 45 seconds, Ploceus closes the connection; the cluster takes the service back.
- Ploceus can't stop your program, so stop it yourself. After the session it can still listen, do work that needs nothing of the environment, and reach the environment again when you connect again.
- A suspended Ploceus (`kill -STOP`) acts like a sleeping laptop.
- The file stays, for your run configuration. It can hold secrets, so keep it out of git.
- A service without a TCP port can't be replaced this way; use a command.

## Run a build in the cluster

```bash
ploceus exec -n demo --image maven:3-eclipse-temurin-21 -- mvn verify
```

`-n <environment>` names the environment; it can be left out only when the folder of the credentials has a file of `ploceus env create`: then the command uses the one remembered for the folder or the only one there is, from those files. `exec` sends the working copy of the repository to a pod of that environment, runs the command in the image where you stand in the repository, prints its log as it goes and ends with its exit code. With `--report` it brings files back too, and with `--cache` it keeps folders for the next run. Put `image`, `memory`, `cpu`, `timeout`, `reports`, `cache` and `cacheSize` under `exec:` in `ploceus.yaml` instead of the flags; [Describe a repository](#describe-a-repository) shows the section.

**What goes along.** What git tracks and what is new and not ignored, as it is on disk now, including initialised submodules up to 10 deep. `.git` never goes, and neither does a new file whose name looks like a secret; a tracked and committed file goes, whatever its name. `--include <path>` (relative to where you stand) sends one file that stays behind only because it looks like a secret; a path that git ignores, a folder or another reason is an error. Links that leave the repository, other repositories, special files and uninitialised submodules stay behind. The limits are 20,000 entries (files and links), 200 MiB of file content and 20,000 folders, with paths of at most 4096 bytes and 50 folders deep. The names in `not sent:` are printed before the run is made, and again if something changes while it is sent, at most 20 and then how many more each time.

**How it ends.**

| Exit code | What it means |
|---|---|
| the command's | the command ran and exited with it; 0 succeeds |
| 124 | the command reached its time limit and was stopped |
| 125 | Ploceus couldn't start or finish the run, or no end was recorded |
| 130, 143 | the run was stopped by `SIGINT` (Ctrl-C) or `SIGTERM` |
| 137 | the command was killed, often for lack of memory (`OOMKilled`) |

When the command runs, the first Ctrl-C asks to stop the run: Ploceus stops its pod, keeps printing what it writes and ends with 130 (143 for `SIGTERM`) if it was still running, or ends after at most 40 seconds, saying `run <id> may go on` if the stop hasn't returned. A second Ctrl-C ends at once with the same code, says `run <id> may go on in <ns>`, and leaves the run. Before the command has all the source, a signal cancels the start and takes its Job away, or names a Job that may be left. Once the source is there and the command runs, closing the terminal or the laptop leaves the run going in the cluster until its time limit: [`exec follow`](#leave-a-run-and-take-it-up-again) takes it up again. `ploceus exec list [-n <ns>]` lists the runs of the environment, with their ids and how they stand.
`ploceus exec stop <id> [-n <ns>]` ends a run left running in this way; the flags of a run are refused with `list` or `stop`.

**What comes back.** The log goes to stdout and is kept on this machine, byte for byte, in the folder of the run: `.state/runs/<environment>/<id>/log`, beside the program, or under `PLOCEUS_HOME`. A run ends its stderr with `log: <path>`. A log that can't be written is said once and stops nothing.

`--report <pattern>`, more than once, or `exec.reports`, also brings files back, such as test reports. A pattern is relative to the root of the repository, wherever you stand; `*` and `?` stay within one folder, `**` stands for any number of folders, and a folder that matches comes whole. The flag replaces the whole list of the setting.

```bash
ploceus exec -n demo --report '**/target/surefire-reports' -- mvn verify
```

After the command ended, also with a failure or at its time limit, the files come to `reports/` in the folder of the run, or with `--out <folder>` to that folder. `--out` takes a pattern, its folder may not be there yet and its parent must: both are looked at before anything is asked of the cluster. At most 100 MiB and 10,000 regular files come back, and what is left out is counted in the line `reports: ...`. A run that is stopped brings no reports. While the reports come, the command has ended: the first Ctrl-C says so and they go on coming, a second one leaves them, and the exit code stays that of the command. The cluster needs a Ploceus that can bring them back.

From the JUnit XML among the files that came back, or that are there from before, stderr says before the exit code how many tests ran, failed and were skipped, names the first 20 failed ones, and says what couldn't be read; none of this changes the exit code.

The [page](#one-address-for-a-team) says the same in the panel of a run that ended, above the log: how many tests ran, failed and were skipped, and of at most 20 failed ones the suite, the name and the first line of what it says. The run reads them in the XML files that it packed, of at most 1 MiB each, as the reading takes of the memory of the run: a larger one isn't counted on the page, which then says that not every report was read, while `exec` still reads it. It has 10 seconds for it, and leaves them in the status of its pod, so they are there while the pod is. That place holds 4 KiB: with long texts the page names fewer tests, and says how many more the reports name. A run without a test in its reports, or that was stopped meanwhile, shows nothing of tests.

With `--quiet`, of `exec` and `exec follow`, stdout stays empty and the log goes to its file alone, while stderr also says how long the run took, and that it ended with 0 when it did. When the log isn't kept on this machine, or the pod let go of the run and Kubernetes still has it, stderr names `ploceus logs`, which prints its end. After the pod let go, a log that the folder of the run already has is named instead, also one of which only a part came.

With `--json`, of `exec` and `exec follow`, all of `--quiet` holds and stdout has one object, also when the run didn't end well:

```json
{"id":"abcd1234","environment":"demo","state":"failed","exit":1,"reason":"the command ended with exit code 1","seconds":192,
 "tests":{"ran":214,"failed":3,"skipped":2,"failures":[{"suite":"ShopTest","name":"totals","why":"expected:<3> but was:<4>"}],"remarks":[]},
 "reports":"/.../reports","log":"/.../log"}
```

| `state` | What it says |
|---|---|
| `succeeded` | the command ended with 0 |
| `failed` | the command ended with another code, or the run failed in its pod |
| `timed_out` | the command reached its time limit |
| `out_of_memory` | the run was killed for memory and left no end; a command that ends with 137 itself is `failed` |
| `stopped` | the run was stopped |
| `not_started` | nothing runs |
| `goes_on` | this command left the run, which may go on |
| `unknown` | nothing says how it ended, or `follow` couldn't find or read the run |

`exit` is always the exit code of `ploceus`. A run that reached its time limit, ran out of memory or ended with another code than 0 keeps that `state` and `reason` after a Ctrl-C, while `exit` is 130 or 143. `reason` is the line of stderr about the end, or the error, and empty after a run that succeeded. `id` is left out when there is no run yet, `seconds` when the time isn't known, `tests` when no test was read and there is nothing to remark, `reports` and `log` when they aren't on this machine. `failures` names at most 20 tests; `failed` counts all. A flag that can't be read gives no object, and `--detach` takes no `--json`.

Of the runs of an environment the folders of five stay: a new run or a follow removes the older ones, except one that another `ploceus exec` or `exec follow` still writes in, and one that holds something else than `log` and `reports`. A folder of `--out` is yours and is never removed.

**The run.** Each environment has one run at a time per repository, and at most three in all. A run that was stopped counts until its command has ended. It has 1 hour unless `--timeout` or `exec.timeout` says otherwise, up to 6 hours. `--memory` (4Gi by default) is both its request and its limit, and `--cpu` (2 by default) is its CPU limit, requested as 100m or less. The Job is made suspended and waits in the queue of the waker like every workload. `exec` does not wake a sleeping environment: the command runs, but its services don't answer. `--wake` wakes the environment first and waits for it. The command gets the variables that the settings name under `environments.variables`.

**What isn't there.** Ploceus gives the pod no Docker daemon or socket, so Docker and Testcontainers aren't there; use the services of the environment. `.git` is not sent. The work folder is empty for every run: of what the command writes, only its [caches](#caches) stay for the next one.

**What is kept.** What was sent stays on a volume of the repository in that environment, `exec-<repository>-<n>` of 10Gi or of the [size asked](#caches), so that the next run sends only what the volume lacks. It holds your source, also what isn't committed. A part that no run asked for in 7 days goes at the next run. The command reads it and can't change it. The [caches](#caches) are on the same volume. The volume goes with `--fresh`, which puts an [empty one](#caches) in its place, with a [clean-up](#redeploy) of the environment and with the environment; sleep, a deploy and `destroy` leave it. The pods of the runs that ended on it go with it, as Kubernetes keeps a volume while a pod names it. It counts among the 20 volumes of an environment and in the size of its volumes on the [page Cluster](#what-uses-the-cluster), and it isn't listed with the workloads. Without room for it, or with no volume left, the start says what to do; when it is full, send less, or start again with `--fresh` and a larger `--cache-size`. A cluster with an older Ploceus keeps nothing, neither source nor caches, and `exec` says so.

**Where it shows.** `ploceus status -n <ns>` lists runs under `Runs`, newest first, with all that go on and at most five that ended: id, state and exit code or why it waits, time, command and who started it. A run that was [started through a coding agent](#coding-agents) has `, through an agent` behind the name, or `an agent` without a name, here, in `ploceus exec list`, in the panel of the page and when a run is refused because the repository has one already. The page lists runs under `Runs` in their environment too, with the command, its duration and its state. A run opens with its log, which follows it while it goes on and is read once more after it ends, with its id, repository, who started it (not checked), start, time taken, why it waits, and [how its tests went](#run-a-build-in-the-cluster). Whoever may change the environment can stop a run that waits or runs, also in a closed environment; the page asks first and says that what the run wrote stays in the log as long as its pod is there. The page starts no run. `ploceus restart` refuses a run with `a run can't be restarted`. `kubectl -n <ns> get jobs -l ploceus.dev/run` names the Jobs of the runs; `ploceus logs -n <ns> <id>` shows the log of the command of a run, not the containers of Ploceus, while its pod is there.

### Caches

`--cache <path>`, more than once, or `exec.cache`, names folders of the run that the next run of the repository in that environment finds again, such as the downloads of a build tool. The flag replaces the whole list of the setting.

```bash
ploceus exec -n demo --image maven:3-eclipse-temurin-21 --cache /root/.m2/repository -- mvn verify
ploceus exec -n demo --image node:22 --cache /root/.npm -- sh -c 'npm ci && npm test'
```

A path is written out in full: `~` and `$HOME` are not read. There are at most 10, of at most 512 bytes, without `:` or control characters, and none equal to or inside another. `/`, and what is, holds or lies in `/work`, `/out`, `/ctl`, `/tools`, `/chunks`, `/cache`, `/proc`, `/sys`, `/dev`, `/etc`, `/var/run/secrets` or `/run/secrets`, can't be one. Nor can a folder that is or holds one of the programs of the image, such as `/usr` or `/usr/bin`; one in it can, such as `/usr/local/cargo/registry`.

- The cache hides what the image has at that path: name a folder that the tool fills, not one that the image filled.
- Parent folders that the image lacks are made for the mount and belong to root, so a command that isn't root can't write beside the cache in them. Name a folder whose parent the image has.
- A cache goes by its path, so another image finds it at the same path. One that a run doesn't name stays as it is.
- A repository has one run at a time in an environment, so two runs never write a cache at once, also that of a tool that locks it badly. A command that is stopped halfway can leave half a file in it.
- Nothing in a cache goes by age. Caches share the room of the volume with the source. `--fresh` empties them.
- A command that runs as root can give its cache another owner and a narrower mode. It stays so, and an image that runs as somebody else may not be able to use it.

**An empty volume.** For a cache that is broken or a volume that is full, `--fresh` starts the run with a new volume and removes the one before, with the source and every cache of this repository in this environment. Other repositories keep theirs. The one before goes once the run has its place in the environment, before its pod starts, so for a moment the environment needs room for one volume more among its 20; the pods of the runs that ended on it and were kept for their logs go with it, as Kubernetes keeps a volume while a pod names it. A start with `--fresh` that is refused or interrupted before its run has its place removes the new volume, and the one before stays, with those pods. Where it can't, such as when `ploceus` is killed or loses the cluster, the next run starts with the empty one and removes the one before, with its pods. A start also takes such pods from a volume that is going already, whatever it does with `--fresh`. It is a flag only, with no setting. A [clean-up](#redeploy) of the environment does the same for all its repositories.

**Size.** `--cache-size 20Gi` or `exec.cacheSize` is the size of a volume that is made, from `1Gi` to `100Gi`, 10Gi without either. A volume that is there keeps its size: `exec` says so when it differs from the one asked, and `--fresh` makes a new one of that size.

### Leave a run and take it up again

```bash
id=$(ploceus exec -n demo --report '**/target/surefire-reports' --detach -- mvn verify)
ploceus exec follow "$id" -n demo
```

`--detach` starts the run as `exec` does, Ctrl-C included, and once the command has all the source prints its id on stdout and ends with 0. It makes no folder and takes no `--out`, `--quiet` or `--json`.

`ploceus exec follow <id> [-n <ns>] [--out <folder>] [--quiet] [--json]` follows a run by its id, also one that you didn't detach, or one of a teammate whose log you may see. A run that waits its turn is followed from there, and why it waits is said when that changes. As long as the pod of the run holds its log, `follow` gives what `exec` gives: the log from its first byte, the folder of the run, the reports and the exit code. The pod does so until 30 minutes after the command, until whoever started the run has followed it to its end, or until a new run of the same repository starts; a start with `--fresh` that has its place also takes the pod of a run that ended on the volume it replaces, and a start that has its place takes one on a volume that is going already. A follow of a run of somebody else leaves the pod for them. Who started it is compared by the name of the account on the machine, which nothing checks.

After the pod let go, `follow` prints what Kubernetes still has of the log, as `ploceus logs` does, says that the reports are gone when the run asked for them, and ends with the exit code that Kubernetes recorded, or with 125 without one. A run that was stopped ends with 125. The start of another run of the repository takes the pod of an ended one, also when that start fails or is stopped. Once a pod was taken away, `follow` can't tell this from a stop, so it names both and ends with 125. A follow whose pod lets go while the log comes says at which byte the log stops, as it may be incomplete.

A log that is there is written anew, and `reports/` that is there stays and isn't fetched again. Two follows of one run on one machine: the second prints the log and keeps nothing.

Ctrl-C or `SIGTERM` ends a follow and nothing else: a run that goes on stays so, and `follow` ends with 130 or 143. While the reports come, another `follow` fetches them again within those 30 minutes. In the `exec` that started the run, Ctrl-C stops the run.

## Open the server for a team

For a cluster that isn't local, after [the chart is installed](#install-with-the-chart): what a cluster admin does, in this order, so that [the server](#one-address-for-a-team) answers at a name of its own. The example has the API server at `api.example.test:6443`, the environments under `dev.example.test` and the page at `ploceus.example.test`. These settings go into `values.yaml`, and the [same `helm upgrade`](#install-with-the-chart) applies them.

**1. The API server.** `cluster.address` is its address as laptops reach it, `https://<host>[:port]`. The server hands a command line that address with the certificate authority of the cluster, so an address behind another certificate, such as of a proxy with one of its own, doesn't work.

```yaml
cluster: {address: "https://api.example.test:6443"}
```

**2. The domain of the environments.** A service is at `<name>-<namespace>.<domain>`: point `*.dev.example.test` at the ingress controller. `scheme` is `http` or `https`, what stands before those hosts in the addresses that are shown; `port` is the port of the ingress controller in the same addresses, with its colon, such as `":8443"`; empty for port 80, and empty for port 443 with `https`. Browsers open every name under some top-level domains, such as `.dev` and `.app`, over https alone, on any port: an environment there needs `scheme: https`. On a laptop the same setting is `PLOCEUS_DOMAIN`, which [`compare`](#compare-two-environments) uses to read the hosts of two environments as the same; signing in doesn't need it.

```yaml
domain: dev.example.test
network: {pods: 10.244.0.0/16}   # the address range of the pods of this cluster
```

With `scheme: https`, the ingress controller serves the hosts of the environments itself on `websecure`: a wildcard certificate for `*.dev.example.test` as the default certificate of Traefik (a `TLSStore` named `default`), TLS on by default at that entry point (the chart of Traefik does so), and best a redirect from `web`. An Ingress of an application needs no `tls`. Ploceus doesn't check whether it is so, and this isn't tried on a cluster in a cloud.

Where pods reach the ingress controller by way of the machine that the cluster runs on, also set `network.machine`, as [the chart](#install-with-the-chart) says it: the check can't name that way while it is empty.

**3. Sign-in.** `login.address` is the page. Its host isn't the `domain` or a parent of it, and below the `domain` it has no dash. At the provider the one callback is that address with `/`, here `https://ploceus.example.test/`.

```yaml
login:
  clientID: <client ID of the GitHub App>
  address: https://ploceus.example.test
  admin: {name: octocat, id: "583231"}   # the first global admin: your account
```

Then the client secret, in the Secret `ploceus-login`: see [Signing in](#signing-in), and [another provider than GitHub](#another-provider-than-github). The server answers nobody until there is a [global admin](#global-admins). `admin` names the first one, by the number of the account at GitHub (your own: `gh api user -q .id`), or its `sub` at another provider, in quotes.

**4. The check**, before anything is open, after the `helm upgrade` with the settings of steps 1 to 3, as it reads what is in the cluster:

```bash
export PLOCEUS_HOME=$HOME/.ploceus/example          # a folder for this cluster alone
ploceus cluster use --kubeconfig admin.conf --context example --yes          # see "A cluster elsewhere"
ploceus server check https://ploceus.example.test
```

It names [what is in the way of the address](#what-is-in-the-way-of-an-address) and only reads. Solve that first, and run it again after every change to these settings.

**5. Open the page.** First the certificate for its host, in the Secret `ploceus-tls` of type `kubernetes.io/tls` in `ploceus-system`; [`page.tls`](#install-with-the-chart) names another one.

```bash
kubectl -n ploceus-system create secret tls ploceus-tls --cert=<certificate and its chain> --key=<its key>
```

Then, when the check names nothing:

```yaml
page: {open: true}
```

The same `helm upgrade` makes, in `ploceus-system`:

| Object | What it does |
|---|---|
| NetworkPolicy `address` | lets the ingress controller alone reach the server, on port 8080: the pods of [`ingress`](#install-with-the-chart) of the chart. The server tells who asks by what that controller says, and tells a pod by it. Traefik of k3s is the only one that is tested |
| Ingress `server` | the host of `login.address` alone, path `/`, on `websecure` alone, so that the page is served by https only, to the Service `server` |

The upgrade is refused when `login.address` isn't `https://<name>[:port]`: a host in numbers and `localhost` don't open a page. [`ploceus server secrets`](#which-secrets-are-missing) says whether the certificate is there. `page: {open: false}` with the next upgrade closes the page.

An Ingress `server` or a NetworkPolicy `address` that you made by hand has to go first, as Helm refuses what it didn't make. The page is away from then until the upgrade is done:

```bash
kubectl -n ploceus-system delete ingress server
kubectl -n ploceus-system delete networkpolicy address
```

The server takes the last address in `X-Forwarded-For`, which Traefik writes, as the place that a request comes from, and refuses one in `network.pods` ([what that guards](../SECURITY.md)). The Service of Traefik needs `externalTrafficPolicy: Local`, as [local/traefik.yaml](../local/traefik.yaml) sets it on k3s, or it doesn't see who asks.

A pod that goes out and comes back by the public address, or by a node, can show the address of the node or the one that the cluster goes out with, which is not in `network.pods`. Name those in `network.inside`:

```yaml
network:
  pods: 10.244.0.0/16
  inside: [10.224.0.0/16, 192.0.2.10/32]   # the nodes, and the address that the cluster goes out with
```

`kubectl get nodes -o wide` shows the addresses of the nodes; the outgoing address is a setting of the cloud. The server doesn't start with a range that has bits outside its mask, such as `10.224.0.7/16`. It takes ranges of IPv6 too, but they change nothing: `network.pods` is IPv4, so every IPv6 sender is refused already. The end of this step says how to see whether you need the setting. People who come from such a range, such as over a VPN that ends in the network of the nodes, are refused too.

Without `login.admin` a cluster admin names the first global admin:

```bash
ploceus people add <name> --admin                   # shows the account of GitHub; again with --yes
```

With another provider than GitHub and no `admin`, the first one signs in on the page, which answers with the command that lets them in.

Once the page opens in your browser, ask it from a pod of an environment, at the same address:

| The pod gets | It means |
|---|---|
| 403, `pods can't use this address` | refused as a pod: good |
| 200, the page | a way around: the pod shows an address that neither `network.pods` nor `network.inside` has. Name its range in `network.inside` and ask again |
| no connection, or none in time | the pod doesn't reach the page: no way around |

**6. What a developer types**, on a machine that reaches both the page and `cluster.address`:

```bash
export PLOCEUS_HOME=$HOME/.ploceus/example          # a folder for this cluster alone
ploceus login https://ploceus.example.test
```

They [ask to be let in](#asking-to-be-let-in), and see an environment once they are approved and in a team.

Not tried: these steps on a cluster that isn't local, so no sign-in over https at a real host and no certificate for one. Nor a load balancer in front of Traefik: when Traefik sees its address instead of the sender's, everybody is one place.

## One address for a team

The same UI also runs in the cluster, as the server. It shows the environments that you [may see](#who-may-do-what), their services, logs and YAML, and can put to sleep, wake, restart and call off a deletion. It makes and deletes environments too, makes them persistent (what it makes belongs to [a person and a team](#environments-of-a-person-and-a-team)), and [deploys and removes repositories](#deploy-from-the-server) of its catalog. The page asks the server again every three seconds. Once it has drawn something, a poll that brings no good answer leaves that page and says under the bar how old it is. As long as it has heard nothing from the server, the page says that the server doesn't answer and has a button "Try again", also when only the environments stay unanswered; the first answer that comes draws over that page. When the server is there and says no to the first question, the page says what it said instead of standing empty, and asks again by itself; the first answer draws over that page too. So does the page when it can't read who is signed in, and "Sign out" stands on it. A question that only reads has 20 seconds to answer, after which the page reads "the server didn't answer within 20 seconds"; a question that changes something is never cut off, because it may have happened anyway. A poll that draws the page you stand on anew leaves you where you were: the same button again, or the page itself when that button is gone, and what you were typing or had chosen in a field that stands for nothing the server knows, with the cursor where you left it. When the chosen person is offered no more, what you typed beside that choice goes too and the focus is on the page, so that nothing is sent with somebody else. A button that can't be pressed by then leaves you on the page too. After a choice in the menu of Admin you stand on that choice. A menu of the bar closes on Escape, on a click beside it, and when the focus goes from it to something outside; while one is open, the page asks nothing. At the head of the page of an environment, its name is such a menu: it opens a list of your environments. Each row names one, with a dot for how it stands and, at the right, whether it will be deleted, is closed and why, can't expire or is persistent. The one you stand on has a tick. From 8 environments the list has a search field that takes rows away; below that, typing a letter goes to the next name that begins with it. The arrows, Home and End go over the rows (Home and End only while the search field is empty), Enter chooses, Escape closes. Above the rows, "New environment" opens the same dialog as on the page of the server. The list glides in, which a setting that asks for less movement turns off.

> **Who may do what goes by [teams](#who-may-do-what).** Whoever may change an environment can run there what the catalog [gives its team](#repositories-for-the-server), is admin of what it runs and can read its source: approve only people you trust with that.

On the local cluster the page is at `http://ui.ploceus.localhost:18088/`. Signing in starts there, or with `ploceus login`; nobody needs a key for the cluster first.

| Who | What |
|---|---|
| Whoever wants in, once | open the address and [sign in](#signing-in), which [asks to be let in](#asking-to-be-let-in) |
| A global admin, or an admin of the team that the person asks for, once per person | approve on the page of [People](#asking-to-be-let-in). Making an environment takes a [team](#teams); a global admin puts somebody in one who asked for none |
| Whoever is approved | [`ploceus login`](#signing-in-on-the-command-line) for a command line |

#### The address of the server

`local/up.sh` opens the address when nothing is in the way: one Ingress for that host and a NetworkPolicy that lets in Traefik alone, both of [local/address.yaml](../local/address.yaml). It asks the address for a page and closes it again when none comes within a minute. The chart opens nothing unless `page.open`: without it nothing connects to the server directly elsewhere, as there is no Ingress and a network policy lets nobody in; [Open the server for a team](#open-the-server-for-a-team) says when to set it. A cluster that ignores network policies lets every pod in.

In the way is whatever [`ploceus server check`](#what-is-in-the-way-of-an-address) names or can't read, a way by the machine that no rule closes, `network.machine` that isn't in force, and settings by which the server signs nobody in.

| The address is | Something is in the way | `local/up.sh` |
|---|---|---|
| closed | yes | leaves it closed, says what is in the way and ends with 0. Run it again after that is solved. Meanwhile, with sign-in off, `ploceus ui` shows the environments on your own machine; with no settings or a loopback `login.address`, `ploceus ui --cluster` shows the page that says [sign-in is off](#signing-in). With the stand-in, who has the key of a cluster admin gets in with `ploceus ui --cluster`, at `http://127.0.0.1:18091`; with a client secret that isn't the stand-in's, or with GitHub or another provider, nobody does |
| open | yes | closes it, names what is in the way and fails |
| closed or open | no | opens it, or leaves it open |

Pods of the shared infra or of an environment that started before the rule on `NET_RAW` keep the address closed until they start again. `up.sh` names them and restarts nothing.

`ploceus ui --cluster` serves the page only while the address is closed: with it open, it names the address and fails.

These work only on your own machine, or for a cluster admin:

| Goal | Command |
|---|---|
| Deploy what isn't pushed, or what the catalog doesn't list | `ploceus deploy <folder> -n demo` |
| Services on localhost, run a service | `ploceus connect -n demo`, `ploceus run` |
| `deploy`, `connect` and `run` in an environment of a person | [`ploceus login`](#with-which-key). A global admin deploys from the page |
| The same in an environment without a person | `ploceus env create demo --owner <who>`, by a cluster admin, writes its credentials |

- An environment that the server makes follows the policy and gets the variables of the server's settings: `environments` in the values of the [chart](#install-with-the-chart). An upgrade with other ones restarts the server. It makes no credentials, and `ploceus env create` makes none for it either. It has no account `developer`.
- The server itself can touch environments only; the Job that installs the [shared infra](#shared-infra) has an account of its own. The API server refuses the server any other namespace, a namespace without Pod Security `baseline`, and a role for anybody but the accounts it is for: the account `developer` of an environment without a person, that of its deploys, whose name ends in the UID of the environment, and in [`ploceus-people`](#in-kubernetes) those of people. That needs Kubernetes 1.30 or newer.

The server shows the YAML of a workload without the values of its variables.

The server writes down every change that somebody asks for, before it makes it, and how it ended. A cluster admin reads that log, newest first:

```bash
ploceus audit                        # everything
ploceus audit -n demo --since 7d     # one environment, the last week
ploceus audit --person alice         # what one person asked for
```

On the page of the server, global admins and team admins read it on the page "Log" of [Admin](#global-admins), at `#/admin/log`, newest first, by environment, person and period. A page on your own machine has no page of "Log".

| Who | Reads on the page |
|---|---|
| Global admin | every entry, and how many can't be read |
| Team admin | the entries of their teams |
| Member | nothing |

- An entry without a team is for global admins only.
- The [first global admin](#global-admins) that `login.admin` names is one entry, with `installation` as who did it and no team.
- A team admin sees the older entries of their team too, from before they became its admin, also those of a team with the same name that was removed.
- The person is the whole name as the log shows it, in any case of letters; the environment is the whole name. A period is such as `8h` or `7d`.
- The page shows at most the 500 newest entries that fit, and says when there are others: choose a person or an environment. A shorter period gives the same newest 500.
- The page asks when it opens and on "Show". It doesn't follow the log by itself, and a poll of the page never asks for it again.

| In the log | Not in the log |
|---|---|
| when, the name, the action, the environment, the [team](#teams) | secrets, variables, output, why something failed |
| the repository, workload or Job that the action is about, the person who asked or was decided about, the new limits of a team, the [repositories that a team chose](#the-choice-of-a-team), whole, the new times of an environment, or the new policy | what can't happen on the server: wrong input, an environment that isn't there, what needs a laptop |
| `asked`, `done`, `refused` or `failed` | what is done with a key of your own: `deploy`, `kubectl`, the other commands. The audit log of Kubernetes covers that |
| | what the commands of a repository do in a deploy from the server |
| | what the janitor and the waker do by themselves |
| | signing in and out, apart from the first time, and picking a team while waiting: see the output of the server |

- The team of an entry is, by what it is about:

| Entry | Team |
|---|---|
| making an environment, approving, letting somebody in by name, a change of a team or of its limits | the one that the request names |
| refusing or blocking who waits or was refused | the one they asked for |
| setting the policy | none |
| anything else about an environment | the one on its label |
| giving an environment to somebody | the one that it had, never the one that it goes to; the entry names the person and that team |

- An entry has no team when there is none: about an environment from before, a first request, somebody who picked no team, somebody who is approved, who can be in several, and the entry that counts refusals.
- The name is the one somebody signed in with. An entry that says `(not checked)` holds a name that nobody checked, on the page too.
- When the log can't be written, the server changes nothing and says why. An entry that stays on `asked` is a change that the server didn't see the end of, or didn't start because the log gave no answer in time. So does a change whose write to the cluster got no answer within 30 seconds: the page reads "the cluster didn't answer in time; the change may have arrived, so look before you ask again".
- It outlives the environment. It keeps at least the last 7500 entries, unless they are old or long: a part of the log is also full at 768 KiB, which is about 27 of the longest choices of repositories. A refused choice is cut short; `ploceus audit` writes a long one behind the outcome. Entries go when they are old: once a day, a part of the log whose newest entry is older than 90 days is emptied.
- After 100 refused changes within an hour, one entry counts the rest.
- A change that is refused for too many requests at once is `failed`, and takes one entry an hour for each person: further ones within the hour aren't kept.
- One person has at most 20 changes in progress that the log records. One more reads "you have 20 changes in progress, the most at once; try again when one has ended": nothing is changed, the log gets no entry, and the output of the server gets a line, counted like those below. On your own machine there is no such limit.
- A [clean-up that the server starts by itself](#cleaned-up-by-itself) and that fails is one entry, however often it is tried. Once the environment no longer has to be cleaned up, a later clean-up gets an entry of its own.
- The output of the server has the same entries, as lines of JSON with `"log":"audit"`. Signing in and out, a sign-in that is refused and what somebody who waits tries are not in the log, so neither `ploceus audit` nor the page shows them; signing in and out, a refused sign-in and a picked team are in the output.
- The output counts what anybody can cause instead of repeating it: of a sign-in that is asked for, of one that fails and of one that is refused, of a change that is over the limit of a person, and of the messages that the people can't be read or that a session can't be written, ten of each are printed in a minute, then one line says how many more there were. What else somebody with a session does is always printed.

An environment that was made without the server's rights in it says so on its page. An admin adds them:

```bash
kubectl -n demo create rolebinding ploceus-server --clusterrole=ploceus-server-environment --serviceaccount=ploceus-system:server
```

### The list of environments, and the page of all of them

The choice of the environment in the bar lists your own: those that are yours and those [shared](#environments-of-a-person-and-a-team) with you. The environment on screen, when it is somebody else's, stands last, with "of" and its owner ("of nobody" without one); its dot says how it is. "New environment" stands above the list and, under it, "All environments", only while there are environments that the list doesn't have. Who is an admin of the team of an environment, or a global admin, may change everything there, so for them their own are those with their name, or shared with them; the name of an owner is only shown, and gives no right. On your own machine every environment is in the list.

The page opens with the environment that was last on screen when it is yours, else the first of yours. With none it says "You have no environment yet", with "New environment" and, when there are others, "All environments". The band above the page warns only when the environment on screen will be deleted; the others are marked in [the list](#the-list-of-environments-and-the-page-of-all-of-them). The address of any environment that you [may see](#who-may-do-what) opens it.

"All environments", also "Environments" in the menu of [Admin](#global-admins), opens `#/environments`: everything that you may see, and no more. A member sees the environments of their teams, an admin of a team those of theirs, a global admin every one. A laptop has no such page.

- A row has the name, which opens the environment, its state, owner, team, age, last use, and "deleted on … if nobody uses it": the date by the present [policy](#other-times), before it is announced too. Where there is no date it says why: persistent, [can't expire](#cant-expire), never deleted by itself, being cleaned up, or it can't be told. A global admin and an admin of the team also see, where the team has a [limit on memory](#limit-on-memory), the memory limits of the environment beside it.
- "Take over" opens a clean environment whose owner left, for who may [open it](#redeploy). "Give to somebody" [gives it](#give-an-environment-to-somebody), for global admins.
- Those that belong to nobody stand first: without a person or a team, or clean with an owner who left, and for a global admin also those of a team that was removed, "which isn't there". Then the soonest date, then the name. Above the rows stands how many are shown of how many.
- The search looks at the name and the owner. "Team" chooses one team or "No team"; `#/environments/<team>` opens the page with that team, and the chosen state stands behind it in the address. "State" chooses those that will be deleted, are closed, persistent, can't expire or belong to nobody. What is typed and chosen stays while the page reads anew.

### Environments of a person and a team

"New environment", above [the list of environments](#the-list-of-environments-and-the-page-of-all-of-them) in the bar, on the page of the server asks for a name and one of your [teams](#teams). The environment belongs to whoever signed in, and to that team: its namespace has the labels `ploceus.dev/person` (their key) and `ploceus.dev/team`. `ploceus.dev/owner` is their name, made to fit a label; it is only shown.

- It takes a role in the team; a global admin can pick every team. Anybody else who is in no team makes none.
- A team at [its limit](#the-number-of-environments) gets no new one.
- Making one that exists finishes it for the same person and the same team, also after a new name at the provider. Anybody else is refused, also with the same name, and a global admin too. Person, team and times don't change by it.
- One that was made by `ploceus env create`, or before environments had a person, belongs to nobody. On the server only global admins see and change it, and it doesn't make it again: a cluster admin does.
- Of two who make the same name at once, one gets it.
- A refusal says why in the dialog, and what you typed stays there for the next try.
- No new environment has a name that ends on a dash and the name of another one, or the reverse: beside `b` there is no `a-b`, since a host ending on `-a-b.<domain>` ends on `-b.<domain>` too. `ab` beside `b` is fine. `ploceus env create` names the other one; the server only says to pick another name. One that exists is never refused for its name. A cluster admin and the server at the very same moment can still make such a pair; [the list](#install-with-the-chart) finds it.

**Sharing.** The owner of an environment, or an admin of its team, lets somebody else of that team change it: "Share" in the panel [Workspace](#deploy-from-the-server), then choose them. "Take back" ends that.

- Who it is shared with can do with it what [the table](#who-may-do-what) says: not delete it, share it or make it persistent.
- A share counts while that person has a role in the team. Sharing is refused for who isn't approved, isn't in the team or owns it.
- "Take back" asks first. It counts from their next request. What they started in the environment goes on, and so do the keys of its pods, which they may have copied: [cleaning it up](#redeploy) ends both, and the window of "Share" then has a button "Redeploy" beside the environment, which opens the window of "Redeploy"; when that closes, "Share" is back and says the same. It also works for somebody who left the team.
- It is the annotation `ploceus.dev/shared-with` on the namespace, which only the server writes.

### What can't be made in an environment with a person

Every key in such an environment belongs to a pod there, and nobody from outside gets rights in it. The API server itself refuses the rest, and says why.

| Refused | For | Instead |
|---|---|---|
| a token of a ServiceAccount, such as with `kubectl create token`, by External Secrets or by a certificate manager | everybody, cluster admins too | the token that Kubernetes mounts in a pod, also one in a `serviceAccountToken` volume for another audience |
| a permanent token: a Secret of type `kubernetes.io/service-account-token` | everybody, cluster admins too | the same |
| a RoleBinding for a user, a group or an account of another namespace | everybody but a cluster admin | bind a ServiceAccount of the environment |
| changing, removing or making the bindings `developer` and `ploceus-...` | everybody but a cluster admin; the server makes its own | a binding with another name |
| an ExternalSecret with a key that `environments.variables` doesn't name, with another store than `environments.secretStore`, with `find` or with `sourceRef` | everybody, cluster admins too | have an admin add the key to the settings |
| a SecretStore, and a PushSecret | everybody, cluster admins too | the store of the settings |

- Pods, Helm, variables, deploys from the server, and an app with its own account, role and binding go on as elsewhere. The environment can be deleted as usual.
- `ploceus env create` on it applies everything, sets its times and says that no credentials were made. From their own machine, whoever may change it uses [`ploceus login`](#with-which-key). It applies the settings of the machine it runs on: with another store or key than the installation has, the ExternalSecret is refused, so keep them the same.
- A ClusterSecretStore that logs in with an account has to name the namespace of that account; without it, it asks for tokens in the environment.
- A ClusterExternalSecret for all namespaces is refused in these for a key that the settings don't name.
- Only keys of people open it: it has no account `developer` and no binding of that name, and nobody but a cluster admin can make that binding. Where an environment got a person later, both are removed by themselves within seconds, and a file of `ploceus env create` is refused. An account `developer` that somebody makes there has no rights and stays.
- Other things that were made before an environment had a person stay. A permanent token, a binding for somebody from outside and a SecretStore don't end by themselves: remove those yourself.
- External Secrets 2.15 and older lets who is admin in an environment make a SecretStore, which can send the token of its controller to any address. In an environment without a person nothing stops that: use 3.0 or later.

### Who is let in

Who installs names a first global admin, with `login.admin` in the [settings](#signing-in) or with the command. Until there is one, nobody gets a session. Everybody else [asks](#asking-to-be-let-in), is [let in by name](#let-somebody-in-by-name) by a global admin, or is added with the command.

```bash
ploceus people add octocat --admin         # shows number, name and age of the account at GitHub
ploceus people add octocat --admin --yes   # writes it
ploceus people                             # who is on the list, and the days that a request or refusal has left
```

- It needs the credentials of the admin of the cluster. The people are ConfigMaps in `ploceus-people`.
- A person is the provider and the number of the account there, at an [OpenID Connect provider](#another-provider-than-github) its `sub`. The name is only shown: who takes over a name is somebody else.
- `--id <number>` gives the number without asking GitHub, `--issuer <address>` names another provider than `https://github.com`. With such a provider `--id` is the `sub` of the account, taken as written.
- Without `--admin` the person is let in and nobody is made admin; who is a global admin stays one. Somebody who isn't approved and is still named in the ConfigMap `admins` is refused: add `--admin`, or remove the entry first.
- It gives no team, also to who asked for one, and removes what teams still hold of somebody who wasn't approved. A global admin puts them in a team on the page of ["Teams"](#teams).
- After an interruption, run it again. It doesn't lift a block: a global admin [unblocks](#refusing-and-blocking) on the page.
- An account that was renamed keeps what it may; run `add` again to show the new name.

### Asking to be let in

Whoever signs in for the first time waits. Their page shows their name, since when they wait and, when there are [teams](#teams), a choice of the one they ask for, which the output of the server notes. It shows the names of the teams and nothing else of them, and the server answers them nothing else. "Sign out" is in the menu under their name in the bar, and nothing else. The page opens by itself once they are approved, without a new sign-in while their session lasts, which is 12 hours.

**The menu at your name.** The bar ends in a button with your name, after "Connect", which slides out over the page. The menu holds, from the top: a line for each thing that waits for you, "Admin" (for [admins](#global-admins)), "Connect" on a screen under 600 pixels, where the bar has no button for it, and "Sign out". The number of what waits stands in the button. Who still waits for approval has "Sign out" only, and no "Connect". On your own machine there is no name, and "Connect" is in the bar at every width. A line stands for, in this order: who asks to be let in, for who may decide a request, to the page of People; what the server has to say of [its copies of the backup](#copies-by-themselves), for a [global admin](#global-admins), with no page to go to; an environment of their own that will be deleted, with the same date as the band above its page, to that environment; and a deploy of their own that failed, to its environment. Whether one is their own goes by the name the server shows there and gives no right: the page knows no key of a person. For who may decide, a menu without other lines says that who waits can't be read yet, once reading the list failed and as long as it was never read. The menu asks nothing of its own and keeps nothing, so it says only what the page read anyway. The one sentence about the copies is the server's: the page asks for it at most once a minute, beside the list of who waits, and shows what comes back, empty when all is well. Where the server makes no copies, it says nothing. A deploy started from your own machine is not among the Jobs the page reads, so that line stays until a deploy goes from the page or the Job is gone, a week at most. The menu decides nothing itself, and the button is drawn in place, so a poll takes nothing away from the page.

The page of [People](#global-admins), at `#/admin/people`, has "Waiting": everybody who waits, with the number of their account at the provider, and the buttons "Approve", "Refuse" and "Block". Below them stands "Everybody else". A name can be chosen to look like that of somebody else, so check the number. At GitHub the name links to the profile. Opened before the server has answered who waits, the page says "Reading the list...". When the list can't be read, the pages of People and of Teams say why, in the words "The list can't be read: <what the server said>. The page asks again by itself."; when an earlier answer did read it, what it brought stays on the page and the last sentence is "What stands here is from <age>", the age in the same words as the bar gives of what a poll drew.

An admin of a team sees the same page about who asks for one of their teams, with "Approve" and "Refuse"; "Everybody else" and "Block" are for global admins only. For both, the number at the name counts who waits.

The questions and answers of People and "Teams" show the number beside the name. When the person is gone from your list meanwhile, the message says to look at the list again.

"Approve" lets them in, as a member of the team that stands beside their number, or of none when there is none. When they picked another one meanwhile, or the team is gone, the approval is refused: look at the list again. An approval takes away what other teams still held of them.

An approval opens no environment by itself: what somebody sees and changes goes by their [teams](#who-may-do-what). Who decides about people and teams is under [Teams](#teams).

- At most 50 wait. Who comes after that reads "Too many people are waiting" until there is room. Who is approved or waits already signs in as before.
- A request is gone 14 days after asking; its owner can then ask again.
- A decision is refused when the page shows an old name and when another admin was first: the message says what they did. Letting in is also refused when the account is still named in the ConfigMap `admins`: it would make them a global admin.
- `ploceus people add` approves somebody who waits or was refused, too.

### Let somebody in by name

A global admin lets in somebody who never signed in. On the page of People, "Let somebody in":

1. Type the name at GitHub and "Look up". The page shows the number, the date the account was made, a link to its page, and the state of who is on the list already. Check that it is the account you mean: a name can be chosen to look like another.
2. Choose a team, or none, and "Let in". The button works only about the name that stands there.

- With an [OpenID Connect provider](#another-provider-than-github), or when GitHub doesn't answer or was asked too often without a key, give the number (the `sub`) yourself: nothing is looked up. GitHub shows the number as `id` at `https://api.github.com/users/<name>`.
- They can work at their first sign-in. A team that you choose gets them as a member; who has a role in it keeps it.
- Somebody who was in already stays in, and only gets the new name and the team.
- It makes nobody a global admin: "Make global admin" does. Somebody still named in the ConfigMap `admins` is refused until a cluster admin removes the entry.
- A block stays: unblock first, on the page of People.
- The [audit log](#one-address-for-a-team) says who let whom in.

### Refusing and blocking

| Button | Of whom | Then |
|---|---|---|
| Refuse | who waits | a sign-in reads "Your request was refused on" and the day. After 14 days they may ask again. A global admin can still approve or block them |
| Block | anybody who is on the list | a sign-in reads "You have no access", until an admin unblocks. It never ends by itself |
| Unblock | who is blocked | they are approved, and sign in again. It doesn't make them a global admin again; the roles that they had in [teams](#teams) when approved count again |

- A block or a refusal ends the sessions, so the next request is refused. What already began goes on.
- A block, a refusal, the removal of a global admin, a drop from a team, a demotion and taking a share back go ahead of everything else that the server has to write, so they hold within seconds, however much others ask. Many requests of the person themselves don't delay them: [only a few of one person wait](#signing-in-on-the-command-line).
- A block [cleans up](#cleaned-up-by-itself) the environments of that person by itself. The question before it names those that the page knows of.
- A block ends the [keys for Kubernetes](#signing-in-on-the-command-line) of that person within about ten seconds, and none is given while it is made. When their account can't be removed, the block still counts and the answer gives the command that removes it. It takes them out of every environment [in Kubernetes](#in-kubernetes) too.
- **A block doesn't reach everything.** Keys that an admin gave out as files, with `ploceus env create`, keep working where nothing is cleaned up. What the person started in environments of others goes on, so do the keys of the pods there, and so does a connection that is open. The answer [names those environments](#who-may-have-left-something).
- Nobody blocks themselves: ask another admin. So the only global admin can't be blocked: a cluster admin names another one first, with `ploceus people add <name> --admin`. Blocking a global admin takes that right away.
- A block of somebody approved leaves their roles in teams as they are, and they count for nothing while it lasts. The page "Teams" shows them as blocked, with "Remove". When that leaves a team without an admin, the answer names it: name another one there.
- A block of who isn't approved takes what teams hold of them away.
- The page offers no "Block" on your own row.
- Every decision is in the [audit log](#one-address-for-a-team), with who took it.

### Global admins

A global admin may do everything: every environment, every team and all people. Global admins appoint and remove each other on the page of People, under "Everybody else", and one always remains. A team admin does neither.

`login.admin` of the [settings](#signing-in) names the first one only. It counts while there is no global admin of the provider that signs in: the server then makes that account one within seconds, lets it in when it waits or is new, and writes it in the [log](#one-address-for-a-team). It does nothing for an account that is blocked or refused, while something of the people can't be read, or where there was a list that is lost: an environment is of a person who isn't on it, or people are approved and the ConfigMap `admins` is missing. The output of the server says why; there, [put the list back](#put-back) with `ploceus restore`, or name an admin with `ploceus people add --admin`. A change of the setting later does nothing while there is an admin. Whoever takes the last admin away with `kubectl` takes the setting out too, or the account comes back.

What is of the server itself stands on pages of their own: under the name, "Admin", at `#/admin`. There are "People" (`#/admin/people`), "Teams" (`#/admin/teams`), "Shared infra" (`#/admin/infra`), "Cluster" (`#/admin/cluster`), "Settings" (`#/admin/settings`) and "Log" (`#/admin/log`), in that order; after "Teams", "Environments" leads to [the page of all environments](#the-list-of-environments-and-the-page-of-all-of-them), which is everybody's. A global admin sees all six pages; an admin of a team "People", "Teams" and "Log", and who is neither sees no page of them and no "Admin" under their name. An address of a page that isn't theirs says "Only for global admins" for "Shared infra", "Cluster" and "Settings" and "Only for admins" for the rest, and "Ask a global admin." on every one of them. "Workspace" is hidden there, and "Back to environments" leads back.

| Button | Of whom | Then |
|---|---|---|
| Make global admin | who is approved | they are one at their next request, without a new sign-in; a page that is open shows the buttons once it is loaded again |
| Take away global admin | a global admin, also your own row | they are none from their next request on. Refused for the only one: a cluster admin names another first, with `ploceus people add <name> --admin` |

- Both ask first, and you type the name of the person.
- Sessions stay, and so do keys for Kubernetes: what a key opens follows the rights [in Kubernetes](#in-kubernetes), which are written again at once.
- Roles in teams stay, with what they allow.
- Their own environments in a team that they aren't in are [cleaned up](#cleaned-up-by-itself) by itself, as they were theirs by the right alone. The question names those that the page knows of, the answer those that are being cleaned up. Their own in a team that they are in stay open.
- The answer [names the environments](#who-may-have-left-something) of others that they could change and no longer may.
- Only who is in the list counts: approved, and of the provider that signs in now.
- Both are in the [audit log](#one-address-for-a-team).

### What uses the cluster

A global admin reads what uses the cluster on the page "Cluster" of [Admin](#global-admins), at `#/admin/cluster`; the server answers [`GET /api/cluster`](api.md) for it. CPU is in thousandths of a core and memory in bytes; what isn't known is left out, never 0, and `problems` says why.

- **Nodes**, all of them: what pods can get of each, its use, whether it is ready or cordoned, and whether it is short of disk, memory or process IDs. `total` adds them up; its `used` is that of the measured nodes only, beside `usedOf`, what pods can get of those.
- **Groups**, each pod in the first that fits: `environments` (with owner, team and the size that its volumes ask for), `builds` (the Jobs that run, and the builder), your named groups, and `other`. The largest item comes first. When every node is measured, `other` is all the use of the nodes that the groups before it don't account for, such as that of the system.
- **Use** needs metrics in the cluster (the `metrics.k8s.io` API). Without them the answer has the nodes, environments, builds and volumes, and no use.

The answer is kept for 10 seconds, the volumes for a minute. The whole answer has 15 seconds; the question for the volumes of one environment has 8, and is left out when it answers too late. Only the list of environments can make the whole answer fail, for then everything would be filed wrong; what is missing elsewhere is told in `problems`. A node that isn't measured leaves its pods out of the use, so an environment can show less than it uses.

The page asks when it opens and again 10 seconds after each answer, and asks nothing while its tab is hidden or a window of the page is open; the page you left is followed no more. When an answer comes back wrong, the reason stands above what was read last, with the time of that answer; the next answer takes it away. What the page shows of an answer:

- Two bars, for CPU and for memory: what the measured pods use of what pods can get of those nodes. Where nodes aren't measured a line says how many; where no use is known there is no bar and the line says what the cluster has for pods, such as "16 cores and 64 Gi for pods".
- A row for every node, in the order of the answer: whether it is ready, whether it is cordoned, what it is short of, and its CPU and memory as a whole percent of that node. Without its use the row says "not measured".
- "Who uses it": the groups, the largest first and "Everything else" last of all. "Environments" and "Builds and deploys" open with a button, and at most 20 of their items stand at a time, with "Show all 63" under them. An environment leads to its page and names who it belongs to, its team and what its volumes ask for; a build says what it is ("Deploy", "Removal", "Shared infra"), of which repository and environment, and by whom. The builder is a row of its own. A group of a kind the page doesn't know shows its totals under its own name, and nothing under it.
- Where the values of the chart name a `dashboard`, a link "Dashboard" opens it in a new tab; the page only links an address that begins with `http://` or `https://`, and the server never asks that address itself.

A page on your own machine has no page of "Cluster", as it has no ["Shared infra"](#shared-infra) or "Settings".

Two values of the chart add to it:

```yaml
clusterPage:
  groups:                          # at most 10, each with 1 to 20 namespaces that are no environment
    - {name: Runners, namespaces: [runners]}
    - {name: Monitoring, namespaces: [metrics, logs]}
  dashboard: https://dashboard.example/cluster   # http or https, without a user; the answer names it, the server never asks it
```

A name or namespace that stands twice is refused. A group in the values that can't be used is left out, and `problems` names its place in `clusterPage.groups` and why.

Not shown: how much of a disk is really used, which jobs run in a named group, and volumes outside environments.

### Teams

A team is a list of people with a role each: `member` or `admin`. A person can be in several. A role in a team is what it takes to make an [environment](#environments-of-a-person-and-a-team) in it, and to see the environments of that team.

"Teams" is a page of [Admin](#global-admins), at `#/admin/teams`: a global admin every team, an admin of a team those that they are an admin of. With no team at all the page says "No teams yet." to a global admin, who makes one below with its name, its first admin and "Make team". Who becomes an admin of a team while the page is open, and had no such page, loads the page again.

| An admin of a team | Only a global admin |
|---|---|
| Approves and refuses who waits for the team | Approves who was refused or asks for no team |
| Gives, changes and takes the roles of who is in the team | Adds somebody to a team, and [lets somebody in by name](#let-somebody-in-by-name) |
| [Says when its environments sleep and are deleted](#other-times), within the limits, and makes one persistent where no limit on time is set | Sets the limits on [environments](#the-number-of-environments), [on memory](#limit-on-memory) and [on time](#limits-on-time), and [the policy](#other-times) |
| Lists who waits for the team and who has a role in it | Blocks, unblocks, makes and removes teams |
| [Chooses the repositories](#the-choice-of-a-team) of the team | |
| | [Appoints and removes global admins](#global-admins) |

| To | On the page |
|---|---|
| Make a team | a global admin: a name, its first admin, "Make team". Refused when it would clean up open environments of others, as after the team was lost: [clean them up](#redeploy) first, or ask a cluster admin to [put it back](#back-up-and-put-back) from a backup with `ploceus restore` |
| Put somebody in it | a global admin: choose them, "Add as member" or "Add as admin" |
| Change a role | a global admin or an admin of the team: "Make admin", "Make member" |
| Take somebody out | a global admin or an admin of the team: "Remove", which asks first. Their environments in that team are [cleaned up](#cleaned-up-by-itself) |
| Choose its repositories | a global admin or an admin of the team: "Repositories", see [the choice of a team](#the-choice-of-a-team) |
| Remove the team | a global admin: "Remove team". Refused while it has environments, also one that is being deleted. Its choice of repositories goes with it |

Each person in a team is listed with the number of their account, so two names that look alike can be told apart.

Under each team stands its number of environments, which leads to them on [the page of all environments](#the-list-of-environments-and-the-page-of-all-of-them), and what is above its limits. Where the team has a [limit on memory](#limit-on-memory), the memory of its environments together stands there, or "not known" when none of theirs is; that sum has no limit. A global admin also has "Environments that belong to nobody", with their number, when there are any.

- A name has lowercase letters, digits and hyphens, at most 40. No new team can be called `all`: in [the catalog](#repositories-for-the-server) that means every team.
- Only who is approved gets a role. A role with another name, written with `kubectl`, gives nothing.
- Who changes their own role or takes themselves out reads the answer in a dialog, and the page shows what they may still do.
- A team keeps at least one admin: the last one can't be taken out or made a member. A block can leave it without one, and says so.
- A team is a ConfigMap `team-<name>` in `ploceus-people`, with an entry for each person.
- Every change is in the [audit log](#one-address-for-a-team).

### The number of environments

A global admin sets how many [environments](#environments-of-a-person-and-a-team) a team can have, [how much memory](#limit-on-memory) each can have and [how long they may live](#limits-on-time): on the page of ["Teams"](#teams), the button "Limits" of a team. Environments from 0 to 1000. An empty field takes the [standard](#standard-limits), and is no limit where there is none; `none` is no limit whatever the standard. Periods are typed as `8h` or `3d`. When somebody else saved meanwhile, the dialog keeps what you typed and shows what holds now beside each field that changed; saving again writes over that. A team admin sees the limits and can't change them.

The same goes through the [API](api.md):

```json
{"action": "limit", "environments": 5, "memoryGi": 16, "sleepAfter": "8h", "deleteAfter": "14d", "shown": {"environments": 3}}
```

Post it to `/api/teams/<team>`. It replaces all limits of the team: one that is left out follows the [standard](#standard-limits), and is no limit where there is none; `null` or an empty text is refused. `"noLimit": ["memoryGi", "sleepAfter"]` takes limits off whatever the standard: `environments`, `memoryGi` and `sleepAfter`, which stands for both times, and none that also has a value. `shown` is `limits` as [`GET /api/teams`](api.md) gave it, and is left out when it gave none. When what holds changed since then, also by another standard, the answer is 409: look again.

- Every environment of the team counts: asleep, persistent, closed, being cleaned up, one that can't expire, and one that is being deleted until it is gone. Environments without a team count nowhere.
- At the limit nobody makes a new one in the team or [gives](#give-an-environment-to-somebody) it one, a global admin included. Making one that exists still finishes it.
- [`GET /api/teams`](api.md) tells whoever is in a team how many environments it has, and its limits: `fromValues` names those of the standard, `noLimit` those that the team has none of on purpose, and `standard` what the values give.
- A lower limit deletes and stops nothing. "Teams" shows how many each team has, of how many, and which team is above its limit.
- `ploceus env create` of a cluster admin is outside the limit.
- The limits of a team are the entry `limits` of the ConfigMap `team-<name>`, and those it has none of on purpose the entry `no-limit`, such as `environments,memoryGi`. When `limits` can't be read, the team gets no new environment and none is given to it, and an admin of the team keeps none and sets no times; what exists stays as it is, its memory included. `ploceus people` names it, and a global admin sets the limits anew.

### Standard limits

The values of the chart give every team the same limits, so that a new team has them without anybody clicking:

```yaml
teamLimits: {environments: 5, memoryGi: 16, sleepAfter: 12h, deleteAfter: 14d}
```

Each key is optional: environments from 0 to 1000, `memoryGi` from 4 to 1000, the times as for [a limit on time](#limits-on-time), `deleteAfter` only beside `sleepAfter`. What a team has of each limit:

1. what a global admin set on the team, the exception;
2. else no limit, when the team has `none` of it;
3. else the standard;
4. else no limit.

The two times are one: a team with a time of its own, or `none` for sleep after, takes neither time of the standard.

- "Teams" shows what each team has, and names the limits "From the values of the chart". Look there before an upgrade: every team without a limit of its own gets the new one.
- A new standard reaches existing teams. That of memory goes into every environment of such a team, ten at a time, and a pod above it is refused at the next wake or deploy. One of time marks environments that are persistent, or have longer times, as above the limit, and deletes and stops nothing.
- A standard that the server can't read, or that is wrong, never counts as none: a team that would get anything from it gets nothing new and keeps what it has, its memory included. A team that decides that limit itself isn't touched. The refusal and "Teams" say which value, such as `teamLimits.memoryGi`: correct it in the values and upgrade. `ploceus people` names it too. Nobody is kept from signing in, or from being blocked.
- A wrong `team-…` key that somebody put in the ConfigMap `ploceus-defaults` by hand, and that the values don't give, stays after an upgrade, because Helm leaves alone what it didn't write: take it out of the ConfigMap in `ploceus-system`.

### Limit on memory

`memoryGi`, set in the same [dialog or request](#the-number-of-environments), is the most memory of each environment of the team, from 4 to 1000 Gi. It counts the memory **limits** of all containers of all pods that haven't ended, so Kubernetes refuses a pod that asks little with a huge limit, and one that is too much together with what runs. There is no limit on the sum over the environments of a team; "Teams" [shows that sum](#teams).

- **A container that names no limit counts as 4Gi**, the default of an environment. With 16Gi, four such containers fit. That includes those of infra, whose limits only the infra chart can set. Write limits in your manifests, or count 4Gi for each container.
- **Leave room for your largest pod.** A rolling update starts the new pod before it stops the old one, so a full environment can't deploy. With one Deployment of a container that names no limit, 8Gi is the least that works; with 4Gi it starts, and its next rolling update is refused.
- **A lower limit stops nothing that runs.** A new pod is refused until there is room, also after a wake, a deploy or a drained node. A refused Deployment shows "Can't start" and a refused StatefulSet "Not ready", with "exceeded quota". "Teams" and the environment say who is above it. Sleeping frees all of it; volumes stay.
- The server writes `limits.memory` into the quota `ceiling` of every environment of the team, open or closed, and puts a change by hand right: every 15 seconds, ten environments at a time. It marks what it wrote with the annotation `ploceus.dev/memory`. A value without that mark is a cluster admin's and stays, unless it is more than the limit of the team: then the limit replaces it.
- Making an environment again, "Open" or `ploceus env create` leave the limit as it is.
- When the limits can't be read, no quota changes.
- The [standard](#standard-limits) is a limit like any other.

Way of working: set the limit, see who is above it, raise it where needed.

### Limits on time

A global admin also sets the longest times that environments of a team may have, in the same [dialog or request](#the-number-of-environments). The [policy](#other-times) stays the default, a limit is the most.

| Limit | The most | Also |
|---|---|---|
| `sleepAfter` | without use before one sleeps, at least `1m` | `never` is refused: `none` takes it off |
| `deleteAfter` | asleep before one is deleted, at least `1h` | only together with `sleepAfter`, as deletion counts from the sleep |

- A team admin [sets times](#other-times) within them. While a limit on time is set they make nothing persistent.
- A global admin may go above them, and make one persistent.
- A new environment gets the limit as its own times where the policy is longer.
- **A lower limit deletes and stops nothing.** It is asked only when times are set, never by the janitor. Persistent environments stay persistent, longer times stay, and so do those of one that was [given](#give-an-environment-to-somebody) from another team. The page says "Above the limit" above the content and why, and "Teams" lists them.
- When the policy is longer than a limit, environments without times of their own follow it, and are shown as above the limit.
- Unticking "Persistent" always works.
- `ploceus env create` of a cluster admin is outside the limits.

### Who may do what

On the server, in an environment of a person and a team:

| | Member | Shared with them | Owner | Team admin | [Kubernetes](#in-kubernetes) |
|---|---|---|---|---|---|
| Make an environment in the team | yes | yes | yes | yes | nobody |
| See it: services, logs, YAML, deploy logs, what is going on | yes | yes | yes | yes | only who may change it |
| Sleep, wake, restart, deploy, remove, cancel, stop a run, call off a deletion | no | yes | yes | yes | the same people, as `admin` of the namespace |
| Delete it, or [share](#environments-of-a-person-and-a-team) it | no | no | yes | yes | nobody |
| [Redeploy](#redeploy) it, open it, "Go on" and "Leave it empty" | no | no | yes | yes | nobody |
| Never sleep or delete it, undo that, and say when it sleeps and is deleted | no | no | no | yes, within [the limits](#limits-on-time) | nobody |
| [Give it](#give-an-environment-to-somebody) to somebody | no | no | no | no | nobody |
| [Choose the repositories](#the-choice-of-a-team) of the team | no | no | no | yes | nobody |
| Read [what uses the cluster](#what-uses-the-cluster), of everybody: a global admin only | no | no | no | no | nobody |

- The owner is the person on its label, and only while they have a role in its team.
- Somebody without a role in the team sees nothing of it: the page and the API answer as for one that isn't there.
- Only a global admin gives an environment to somebody.
- A global admin may do all of this in every environment, but for opening one after a clean-up whose owner is blocked or out of the team: that takes an admin of the team. An environment without a person or a team is for global admins only.
- A member who owns an environment can't make it persistent or change its times: ask an admin of the team.
- [`GET /api/teams`](api.md) answers with the teams that you are in, and tells who is blocked there to admins of that team and to global admins. The page of ["Teams"](#teams) is for global admins and for admins of a team.
- The page shows only the buttons that you may use. Lists leave out what you may not see.
- The [audit log](#one-address-for-a-team) on the page is for global admins and team admins, the latter of their teams only.
- A right that ends counts from the next request, also for a change that waits its turn. In an environment of somebody else, nothing that began ends when a right goes: a deploy that runs, or a Job that waits, goes on. See [who may have left something](#who-may-have-left-something).
- Which repositories can be deployed into an environment goes by its team, as [the catalog](#repositories-for-the-server) names them and as [the team chose](#the-choice-of-a-team).
- On your own machine there are no rights: the page does what your credentials can.

#### In Kubernetes

With the [key of `ploceus login`](#signing-in-on-the-command-line), whoever may change an environment is `admin` of its namespace, and nobody else is anything there. Each open environment has one RoleBinding, `ploceus-people`, that names exactly those people; an environment without a person or a team names the global admins.

- `admin` shows more than the page does, such as the values of Secrets and `exec` in a pod. Who may only see an environment gets neither.
- No person makes, labels or deletes a namespace, or gets anything outside the environments.

How fast a right ends:

| What happens | In Kubernetes |
|---|---|
| A change on the page or through the API | written before the answer, and the API server follows within seconds. A right that was taken away and couldn't be written is named in the answer, and the server keeps trying. A binding that a finalizer holds is named with it: a cluster admin takes it off |
| A change of the people with `kubectl`, or a binding changed by hand | put right by itself, within about ten seconds |
| A block | the account and its keys end, and the person is taken out of every binding |
| Somebody is removed from the list with `kubectl` | out of the bindings within about ten seconds; their account is removed within about a minute, which ends their keys |
| An environment that is [cleaned up](#redeploy) | the binding goes at once, and comes back when it is opened |
| An environment [closed](#close-an-environment) by a cluster admin | the binding stays right, and nobody can change anything there |

When the people, the settings or the environments can't be read, or there is no global admin of the provider, nothing is changed. A connection that is open goes on.

### Signing in

The server asks every question for a session, apart from where it runs and the two steps of signing in. The provider, GitHub or an [OpenID Connect one](#another-provider-than-github), says who somebody is; [the list](#who-is-let-in) says what they may. Who waits or is approved gets a session. Without a global admin of that provider, or when the list can't be read, the server answers nothing else.

Without usable settings sign-in is off. `/` then says so on a page with status 503, which points an admin to [a GitHub App of your own](#a-github-app-of-your-own); the API, `/api/place` too, answers 503 and one line. Why sign-in is off is only in the output of the server: `kubectl -n ploceus-system logs server-0`.

Signing in starts at the [address](#the-address-of-the-server) in the settings. With a name for a host, the server answers that host and port alone, through the ingress controller, and no pod. GitHub sends a code to any port of `127.0.0.1`, so a program on the machine of whoever signs in could receive it: sign-in with a real provider needs an address with a name, never `127.0.0.1` or `localhost`, and Ploceus refuses those with a provider over https.

- Four sign-ins ask the provider at once. One that finds no turn free waits up to 5 seconds, then reads "many are signing in at once; try again".
- Where the server tells apart where requests come from, one such place has two of the four turns and 64 requests in progress, over which it reads "too many requests from this place at once; try again". After 20 refused sign-ins in a minute it reads "too many sign-ins from this place failed; try again in a minute" until that minute is over, and goes on with everything else. On a loopback address everybody is one place, and none of this counts.
- A request has 5 seconds for its headers and 15 to arrive in full; the answer may take longer. A connection without a request is closed after 60 seconds, and the server holds 512 at once.
- A session lasts 12 hours. It goes on when the server restarts and ends with "Sign out", that of a terminal with `ploceus logout`. A person has at most ten, those of [terminals](#signing-in-on-the-command-line) among them.
- The page keeps the session in the browser and sends it in the `Authorization` header. There are no cookies.
- A decision on the page counts at the next request. A change with `kubectl`, a removal from the list too, counts within two seconds for the page and [later in Kubernetes](#in-kubernetes).

The settings are `login` in the values of the [chart](#install-with-the-chart):

```yaml
login:
  clientID: <client ID of the GitHub App>
  address: https://ploceus.example      # where the page is, port included: the only place codes are sent to
  organisations: [my-org]               # optional: only active members of one of these
  admin: {name: octocat, id: "583231"}  # optional: the first global admin
```

`admin` names the [first global admin](#global-admins): `name` is the account's, `id` its number at GitHub, or its `sub` at an [OpenID Connect provider](#another-provider-than-github), always in quotes. A wrong one names nobody, which the output of the server says; sign-in stays on.

No environment may be able to take the page's address: its host isn't the `domain` or a parent of it, and below the `domain` it has no dash, such as `ui.<domain>`. The chart refuses the rest.

- An address other than `127.0.0.1`, `localhost` or `[::1]` needs `network.pods`, the address range of the pods, such as `10.244.0.0/16`.
- Over plain http the address is a loopback one or a name that ends on `.localhost`, and `insecure: true` is set. Anything else is https.
- A host has no empty part between dots, such as `localhost..`.

**On the local cluster** sign-in is off until you set it, with [a GitHub App of your own](#a-github-app-of-your-own). For tests, `PLOCEUS_STAND_IN=1 local/up.sh` sets all this up with a stand-in for a provider, which checks nobody. Open `http://ui.ploceus.localhost:18088/` and sign in as `alice`, number `1001`: the first global admin. The stand-in asks for its word, which is in `.state/stand-in-word`. Others sign in under a number of their own and wait, or are added with the number and the provider, as the stand-in is not asked for them:

```bash
ploceus people add bea --id 1002 --issuer http://login.ploceus.localhost:18088
```

The client secret is no setting. Set the settings first, then the secret: from a file that isn't in a repository, or from the keyboard, never typed in the command.

```bash
kubectl -n ploceus-system create secret generic ploceus-login --from-file=client-secret=<file>

# or from the keyboard
read -rs secret && printf %s "$secret" | kubectl -n ploceus-system create secret generic ploceus-login --from-file=client-secret=/dev/stdin; unset secret
```

[`ploceus server secrets`](#which-secrets-are-missing) says whether it is there and has a value.

- The server reads the settings each time it needs them. It takes a secret that starts with `stand-in-` only when the whole provider is over http, and any other one only when no address of the provider is: a real secret never goes to the stand-in, in whatever order the two are set.
- A secret that `local/up.sh` or `local/sign-in.sh` made or saw is immutable. To replace it, delete it (`kubectl -n ploceus-system delete secret ploceus-login`), create it, and start the server again (`kubectl -n ploceus-system delete pod server-0`).
- For `organisations`, the GitHub App needs to read the members of each organisation, and be installed there. An invitation that isn't accepted is no membership. When the app isn't installed there, or may not read the members, the sign-in says that the provider doesn't let the server see the members of every organisation that may sign in, and that an admin installs the GitHub App there, with the permission to read members.
- `authorize`, `token` and `api` name a provider that speaks like GitHub, and `insecure: true` allows one over http. Over http only the client secret of the stand-in goes, so such a provider needs one that starts with `stand-in-`. The stand-in in `local/` uses all this. It checks nobody: whoever reaches it and has its word is whoever they say.
- A setting that the server doesn't know turns sign-in off, as it can be a restriction. The message names it: the name is misspelt, or the chart is newer than the server.

#### The settings of the local cluster

They belong to the cluster, which several checkouts can share. `local/up.sh` and `local/chart.sh upgrade` read them there. None: sign-in is off, and stays off. Ones that point at the stand-in: `local/chart.sh upgrade` keeps them, and `local/up.sh` removes the stand-in unless `PLOCEUS_STAND_IN` is `1`. Anything else stays. When they can't be read, or only some addresses of the provider are the stand-in's, the script stops before it changes anything.

```bash
local/sign-in.sh github <client ID> [organisation]   # GitHub, at http://ui.ploceus.localhost:18088; the stand-in goes
local/sign-in.sh stand-in                            # the stand-in, which checks nobody
PLOCEUS_STAND_IN=1 local/up.sh                       # the same where sign-in is off or the stand-in is, and opens the address
```

- Neither `local/sign-in.sh github` nor `local/sign-in.sh stand-in` opens or closes the address; each says at the end whether it is open. The stand-in's `login.address` follows that: `http://ui.ploceus.localhost:18088` when open, `http://127.0.0.1:18091` when closed. GitHub's is the named address from the start.
- `github` asks for the client secret of the app and doesn't show it, or reads it as one line from stdin: `local/sign-in.sh github <client ID> < <file>`, with a file that isn't in a repository. It sets the settings, replaces the client secret of the cluster, takes the stand-in away and starts the server again. An empty secret, or one of the stand-in, changes nothing. When it can't make the Secret, the cluster has none. When it fails after it changed the settings, run the same command again.
- Without a global admin of github.com, `github` asks for the GitHub login of the first one, shows the account and asks whether to make it one. Enter skips. When stdin isn't a terminal it prints the command.
- `stand-in` removes no secret that holds something else than the stand-in's. While there is one, it stops and says how to remove it.
- `local/up.sh` without the variable removes a stand-in: it closes the address, removes the stand-in, its client secret and `.state/stand-in-word`, and leaves sign-in off. A client secret that isn't the stand-in's stays. So do people, teams and environments, and the settings of another provider that are set while it runs.
- `PLOCEUS_STAND_IN=1 local/up.sh` changes nothing and stops where the settings are those of another provider, or where there are none and the cluster has a client secret that isn't the stand-in's.
- With `PLOCEUS_STAND_IN=1`, the settings of the stand-in and a client secret that isn't empty or its own, `up.sh` says that sign-in is off and how to remove that secret, and goes on.
- With the settings of another provider, `up.sh` adds no `alice`; without a global admin it says which command makes the first one.
- The word of the stand-in is in the cluster too. Each checkout takes it, the settings and the secret from there.
- `local/up.sh` of an older checkout stops with `field is immutable when 'immutable' is set`, before it upgrades the chart. Update that checkout.

#### A GitHub App of your own

Every command below is for the local cluster, by `--kubeconfig .state/admin.yaml` or by a script that uses that file.

1. On GitHub, under Settings, Developer settings, GitHub Apps, make an app. Give it one callback URL, exactly `http://ui.ploceus.localhost:18088/`: no wildcard, no `127.0.0.1`. It needs no webhook. Generate a client secret.
2. `local/sign-in.sh github <client ID> [organisation]`. It asks for the client secret, and for the GitHub login of the first global admin.
3. `local/up.sh`, which opens the address.
4. Sign in at `http://ui.ploceus.localhost:18088/`, where the button reads "Sign in with GitHub", or with `./ploceus login`.

**Then try it.** Open `https://github.com/login/oauth/authorize?client_id=<client ID>&redirect_uri=http%3A%2F%2Fui.ploceus.localhost%3A18089%2F`, the same name with another port. GitHub has to answer "The redirect_uri is not associated with this application". When it doesn't, sign-in stays off: delete the secret (`kubectl --kubeconfig .state/admin.yaml -n ploceus-system delete secret ploceus-login`), start the server again (`kubectl --kubeconfig .state/admin.yaml -n ploceus-system delete pod server-0`) and run `local/up.sh`, which closes the address.

**A secret that leaked.** Generate a new one in the app, run the command of step 2 again with the same arguments, and remove the old one in the app.

Not tried with GitHub itself: who may sign in when the app is for "Only on this account", and what GitHub takes of other sub-domains and paths of the callback.

#### Signing in on the command line

For `kubectl` with a key that lasts an hour, sign in once a day:

```bash
ploceus login                       # opens the browser; --no-browser prints the address only
ploceus login https://<host>[:port] # to the server at that address, without any file of the cluster
export KUBECONFIG=<path>            # the line that login prints
kubectl auth whoami                 # system:serviceaccount:ploceus-people:person-<key>
ploceus logout
```

The command prints a short code, such as `K7QX-2MPA`, and the page asks you to type it; case, spaces and the dash don't matter, and the page never shows it. That gives that terminal your rights for 12 hours: it can do what you can. **Say no when you didn't just run `ploceus login` yourself**, also when somebody gives you a code to type. The name of the machine on that page is what the link says; nobody checks it.

- The browser has to be on the machine of the terminal, so this doesn't work over ssh.
- `ploceus login` without an argument signs in at the address that is kept, else at `http://ui.ploceus.localhost:18088`; in a folder of [a cluster elsewhere](#a-cluster-elsewhere) without a kept address it says to name the address of the server. A kept address elsewhere in a folder without a record is refused until its address is typed: that is what chooses the cluster. It opens no port-forward. When a server on this machine doesn't answer, it says to look whether `local/up.sh` opened the address.
- `--addr 127.0.0.1:<port>` reaches the server by a port-forward instead, with the key of a cluster admin, and the page is at that port. It works only while the settings give a loopback address; with a named one it names it and fails. When something else listens there, it has to be `ploceus ui --cluster`; the command then talks to the server through a port of its own.
- A sign-in that was made through a port-forward goes on working for who has the key of a cluster admin, while the address is closed. Anybody else reads `ploceus login <address>`; nothing of what is kept is lost by that.
- With an address the command opens no port-forward and reads no file of the cluster, also later: keys, `deploy` and `logout` go to the address that it keeps. `ploceus logout` forgets it. `--addr` doesn't go with it.
  - The address is `https://<host>[:port]`, or `http://` for `127.0.0.1`, `localhost` and names on `.localhost`, which are reached at `127.0.0.1` without DNS. No path, query, user or `#`.
  - A session goes there and nowhere else: no proxy, no redirect, and the certificate is always checked.
  - The server says where the cluster is: `cluster.address` in the values of the [chart](#install-with-the-chart), and the authority of its pod. The command takes a cluster at `127.0.0.1`, or [a cluster elsewhere](#a-cluster-elsewhere) that the folder takes.
- When the server can't tell where the cluster is, `ploceus login` ends at once and says so: an admin sets `cluster.address`, or reads in the output of the server what is wrong.
- `connect` and `run` never give a service the port of the environments' addresses, nor that of a kept address on this machine; with `run --replace`, give your program another one with `--port`.
- The key opens no way to the server. Like every account in the cluster it may connect to the shared infra. In the environments that you may change it is [`admin`](#in-kubernetes), and [`deploy`, `connect` and `run`](#with-which-key) use it there.
- `kubectl` gets a new key from `ploceus` by itself while the session lasts. After that it says to run `ploceus login` again, with the address of the server in a folder of [a cluster elsewhere](#a-cluster-elsewhere).
- A key goes only to the cluster of your sign-in. `this kubeconfig is of another cluster than your sign-in: start the command again, or run ploceus login <address> for the other one` comes after a sign-in at another cluster, in a `kubectl` or a deploy that was running meanwhile, or with a copy of `login_key.yaml`. Started again, a command uses the cluster of your sign-in, and a copy has to be made again; for the other one, sign in there with `ploceus login <address>`, the address of its server.
- The server writes about people one change at a time, and lets only a few requests of one person wait for that: enough for two terminals and a page at once. More are answered with "too many of your requests are being worked on; try again in a moment", which `ploceus` does by itself a few times.
- You have one account, `person-<key>`, for all your machines. A logout on one ends the keys of all of them within about ten seconds; run `ploceus login` on the others, which needs no browser while their session lasts.
- Without a network, `ploceus logout` removes the session from your machine, and the server ends it by itself at the time that it prints. The same when the server doesn't answer in time. A key that you had can still work then: `logout` says until when, and what an admin runs to end it. A logout that was stopped before it ended is run again: meanwhile nothing counts as signed in.
- When the server says that the session was over already, a key that you had can still work; `logout` says until when.
- A connection that is open, such as `kubectl logs -f` or a port-forward, goes on until it ends, also after a logout or a block.
- What is kept is in the folder of the credentials: `login.json`, with the session, the key, the cluster and the address of the server, `login_key.yaml`, which holds no secret, and for a cluster elsewhere its record, `cluster.json`. While a deploy runs there is also its folder `deploy-key-…`, with [the key for its commands](#with-which-key).

#### Another provider than GitHub

A provider that speaks OpenID Connect takes one setting, `issuer`: its address as it writes it itself, in the `issuer` of `<issuer>/.well-known/openid-configuration` and in `iss` of its tokens. A path is part of it, so two tenants on one host are two providers. Leave `authorize`, `token`, `api` and `organisations` out, and don't use it for github.com.

```yaml
login:
  clientID: <client ID>
  address: https://ploceus.example
  issuer: https://id.example/tenant
```

The client secret goes in the Secret `ploceus-login`, as above. At the provider, make a client that is:

- confidential, with the authorization code flow;
- allowed one redirect address: `address` with `/`, such as `https://ploceus.example/`;
- the only audience of its ID tokens: a token that names another one too is refused. `azp`, when there, is the client ID.

The name that is shown is `preferred_username` in the ID token, up to the first `@`. A provider that leaves it out there shows people by their `sub`. A `sub` with a space at either end is refused.

**The first admin.** A `sub` can differ per application, so only a sign-in tells it. With no global admin of the provider, a sign-in gives no session and answers with the command, which has the `sub`; `login.admin` in the [settings](#signing-in) takes the same `sub`:

1. Sign in yourself on the page.
2. Run the command of your own sign-in, and no other: whoever has an account at the provider and reaches the page gets one. It shows name and `sub`.
3. Run it again with `--yes`, and sign in.

**A change of provider.** People belong to their provider. After a change only the global admins of the new one count, sessions of the old one are refused, and you name a first admin again. What was written about the old provider stays, and counts again when you set it back.

- The provider and its endpoints need https; `insecure: true` is for a cluster of your own only. An issuer over https never leads to an endpoint over http.
- The server trusts the certificate authorities of its image only, so a provider with a certificate of a private authority doesn't work.
- The server asks the provider for its endpoints at a sign-in and keeps the answer for 5 minutes, a failure for 10 seconds.

## Repositories for the server

The server has no checkouts. Its catalog is the ConfigMap `ploceus-catalog` in `ploceus-system`, a key per repository, together with the [public repositories of the organisations](#repositories-of-organisations) that the values of the chart name, or that [a team chose](#the-choice-of-a-team). The ConfigMap is what a cluster admin edits with `kubectl -n ploceus-system edit configmap ploceus-catalog`:

```yaml
data:
  shop: |
    repository: https://git.example/team/shop
    branch: main              # optional; what the page fills in to deploy; without it the default branch of the repository
    credential: git-shop      # a Secret in ploceus-builds; without it the repository is public
    description: Web shop     # optional
    teams: [blue, green]      # who may deploy it; [all] for every team
```

| Field | Rule |
|---|---|
| the key | the name: lowercase letters, digits and hyphens, at most 40 |
| `repository` | `https://`, without user, password, `?` or `#`. `http://` only with `insecure: true`, for a server that has no certificate |
| `branch` | starts with a letter or digit; letters, digits and `. _ / + # @ -`, at most 200; no `..` or `//`, not ending in `.lock` |
| `credential` | `git-`, then lowercase letters, digits and hyphens, not ending in a hyphen |
| `teams` | a list of [teams](#teams), or `[all]`, also beside others, for every team. Without it, or with an empty one, nobody can deploy the repository from the server. A team may be named before it is made |

Who deploys a repository can read its source, so `teams` says who gets it:

- The team of the environment decides, for a global admin too: an environment of team `blue` gets what names `blue` or `all`. An environment without a team gets nothing from the server.
- The Workspace panel shows a global admin every entry, its teams and why one is wrong. Others see the entries that name one of their teams, or `all` when they are in a team, and no names of other teams.
- A change of `teams` doesn't touch what runs, waits or is being deployed, and "Remove" also takes away what the team may no longer deploy.
- `ploceus deploy` and the catalogs of your own machine don't ask.

A version of the server that doesn't know `teams` can't read an entry that has it. So before an upgrade to one that does, the server deploys no entry between the moment you add the field and the end of the upgrade, nor between the upgrade and the moment you add it. What runs goes on, and the command line works. This lists the entries that still lack it:

```bash
kubectl -n ploceus-system get configmap ploceus-catalog -o json \
  | jq -r '.data // {} | to_entries[] | select(.value | test("(^|\n|[{,]) *teams:") | not) | .key'
```

Don't keep this ConfigMap in a file that you `apply`: installing again then removes the entries.

A private repository needs a key: a token that can only **read** this one repository, in a Secret of its own.

```bash
kubectl -n ploceus-builds create secret generic git-shop --from-file=token=./token
```

A server that wants a certain user name with it gets a second file, `--from-literal=username=<name>`; without it the name is `x-access-token`.

`ploceus fetch <name> <address> <branch or commit>` gets one commit. It runs as the first container of a pod in `ploceus-builds`, the only one that mounts the key, and leaves the files in `/source/tree` and the number of the commit in `/source/commit`.

| | |
|---|---|
| A commit | by its whole number. The server of the repository has to give single commits |
| Not fetched | history, submodules (the log names them), Git LFS |
| Files | as `git checkout` writes them: `export-ignore` in `.gitattributes` leaves nothing out, unlike a deploy of a branch from your machine |
| No connection | tried up to 5 times, with about 15 seconds of waiting in between, each said in the log. A try that took 5 seconds or more is a time-out and is the last. An unknown host name, a refused key or a missing branch is not tried again |
| A moved repository | is refused with the new address, so that the key doesn't go there |
| Network of `ploceus-builds` | nothing comes in. Out: DNS (the DNS pods, and with `network.dns` port 53 of those addresses), the builder, what is outside the cluster (not `169.254.0.0/16` or `168.63.129.16/32`, not IPv6, not the port of `network.machine`), and a Git server inside the cluster whose namespace has the label `ploceus.dev/git: "true"`. The cluster has to enforce network policies |

### Repositories of organisations

The values of the chart name up to 10 organisations at github.com. The server lists their public repositories by itself, without a key, and every team with an environment can deploy them, unless its admin [chose others](#the-choice-of-a-team). A repository needs no entry, and there is nothing to make in the cluster:

```yaml
catalog: {organisations: [example, other]}
```

`helm upgrade` with them; the server reads them at every question and isn't restarted. What leaves the values leaves the catalog at once. What runs, waits or is deployed goes on, and "Remove" works.

| | |
|---|---|
| Listed | every public repository of the organisation that isn't archived or disabled, also one without `ploceus.yaml`: its deploy then fails. A personal account is no organisation. Of more than 1000 only the first 1000 |
| The branch | the default branch of the repository |
| The name | lowercase, with `.` and `_` as `-`. One that doesn't fit the rule for names (at most 40) can't be deployed: list it in `ploceus-catalog` under a name of your own |
| The same name twice | among what one team gets, from two organisations or from one (`my.app` beside `my-app`): that team can deploy neither until a cluster admin lists one in `ploceus-catalog` under another name, or an admin of the team chooses only one. Other teams aren't touched. When one of the two goes away, or the team chooses another, "Deploy again" brings the other one: the row of the panel shows the address |
| An entry of `ploceus-catalog` | wins. One with the same address takes the repository out of the organisation's list, so its `teams` hold. One with the same name hides it from the teams that the entry names, which get the entry instead; an entry that names no team, or can't be read, hides it from every team. A global admin sees why. While an entry has no address that can be read (a typing error in it, no `https://`, or no repository after the server), no repository of an organisation is offered, and the entry says what in it is wrong |
| How old | a list is read again after 10 minutes at the earliest, later for big organisations. The page says when each list was read, and why one couldn't be |
| Private | never. No key is used, so GitHub itself refuses what turned private after it was listed |

Without a key GitHub answers 60 questions an hour for an address. The server asks at most 40, one for each 100 repositories, and none while GitHub says that 20 or fewer are left; the rest is for the lookup of accounts. Ten organisations of a thousand repositories therefore take hours to read. After a start of the server, a team gets the repositories of its organisations when each of them has answered once; until then a deploy of one is refused with why. Other teams aren't held up, and entries of `ploceus-catalog` work.

**Rename an organisation in the values first.** At GitHub its old name is free for anybody, and their code would then be offered in your catalog. The same holds for the choice of a team.

#### The choice of a team

A team follows the organisations of the values until its admin, or a global admin, chooses others with "Repositories" on the page of [the teams](#teams): organisations, or single repositories as `organisation/repository`, such as `example, other/shop`. Public repositories only, read without a key, as those of the values.

| Team blue chose | Values | Blue gets |
|---|---|---|
| nothing | `example` | all of `example` |
| `other` | `example` | all of `other`, nothing of `example` |
| `example/shop` | `example` | `shop` alone |
| `example/gone` | any | nothing; the Workspace panel says that `example` has no public `gone`, or that its list was cut off at 1000 |
| `example, other`, both with `shop` | any | neither `shop`; `example, other/web` solves it |

- A choice replaces the default as a whole: a default that is added later doesn't reach the team. The dialog shows the default, or says that the values name none. Empty is the default again.
- At most 10 organisations and 200 repositories. `example` beside `example/shop` is refused.
- Entries of `ploceus-catalog` that name the team stay, whatever it chose. An entry there still decides about its repository for every team, also one that chose it.
- An organisation that leaves the values stays for a team that chose it by name.
- It is the entry `catalog` of the ConfigMap `team-<name>`: `example, other/shop`. One that can't be read, or that a later version wrote in a form this one doesn't know, gives the team nothing from any organisation, not the default. The dialog under "Repositories" says so, and saving anew repairs it.
- It touches nothing that runs. A team that goes from `example` to `other`, both with a `shop`, gets the other one at its next "Deploy again".
- A new name is asked at GitHub within 15 seconds, within the limit above. Saving doesn't ask whether it is there.

The catalog on your own machine, and the MCP server, go by their own files and don't have these.

## Deploy from the server

The yellow button "Workspace" opens a slide-out for the environment you stand on. It lists its whole catalog: what can be deployed here, what can't and why, and for a repository its address, its branch, its infra and, for a global admin, its teams. "Deploy" stands only at what can go into *this* environment: [the team of the environment may get it](#repositories-for-the-server), it has no reason against it, the environment is open and you may change it. Choosing a repository opens its row: the version, what is prepared first, and "Deploy". The version is a branch or a commit; it stands at rest as a button with a pencil, and a click, Enter or space puts a field of the same size in its place with the name selected, with nothing else in the row moving. Enter in the field deploys, as "Deploy" does. Escape puts the button back with the focus and is used up, so a second Escape closes the panel; the field stays a field when the focus leaves it. What is filled in is the first of: the version that "Deploy again" named, what you last deployed of this repository from this browser, and the branch of the catalog. While something else than that branch stands there, a button with its name waits beside the field and fills it in. An emptied field means that branch. Where the catalog names none the row says "default branch" and no version is named, which at the server is the default branch of the repository; while something is filled in there, the button is "default branch" and empties it. On your own machine the catalog names a branch even when its file doesn't: what the remote has as its own, else `main`, else `master`, else what is checked out; so the page there always names a version, and what isn't committed goes only from the command line. A name is a tag or a branch of the checkout, the tag where both have the name, and else the branch of its remote, so one that was only fetched goes by the short name. What is sent is the address the row showed, so a repository of another team that took the name is refused rather than deployed. "Deploy again" on a repository opens the panel on its row with its version filled in. The panel is of the environment it was opened for: another one on screen closes it, and nothing goes to the environment before. "Remove" takes a repository away, also one that left the catalog. A deploy or removal goes on in the cluster, also when the browser closes or the server restarts.

Above the list stands what you can do with the environment. Each button opens a window.

| Button | Its window |
|---|---|
| "Sleep settings" | when it sleeps and is deleted, for whoever sees the environment, also a closed one: "Sleep after, without use", "Delete after, asleep" and the box "Persistent" (never sleeps and is never deleted by itself). "Sleep now" while something is awake, for who may change it. For one that [can't expire](#cant-expire) it says why, with "Extend" for who may. Who may [set them](#who-may-do-what) gives it [its own times](#other-times) on the server; an empty field shows what the policy gives. Everybody else reads the times that hold, and who can change them. On your own machine the times are read only, as `ploceus policy set` says them. "Save" sends only what changed, and no times while the box is ticked. When somebody else changed "Persistent" since the window opened, it sends nothing and says so; another "Save" goes by the box |
| "Share" | who else of the team [may change it](#environments-of-a-person-and-a-team), with "Take back" for each. On the server, for one with a person and a team |
| "Redeploy" | what to deploy again, then the name; it [cleans the environment up](#redeploy), opens it and deploys |
| "Delete environment" | it asks for the name, then deletes it |

"Cancel", "Close" or Escape closes a window, and so does a saved change. A refusal stands in the window and keeps what you typed.

| On the page | |
|---|---|
| Who sees it | whoever [may see](#who-may-do-what) the environment: that it waits or runs, who started it, its log from the first line, how it ended, and why a removal failed |
| Cancel | beside one that waits or runs, for whoever may change the environment. What was applied or removed stays |
| A cancelled one that runs | stops after the step it is in. A change that Helm makes to the infra is finished first. A step that doesn't end is ended with the Job, 3 minutes after the cancel, or after Helm is done: at the latest 12 minutes after the cancel while Helm is at work and in a removal, else 15; its log is then gone |
| A cancelled one that waits | never starts, and leaves no log. A removal of this kind is in the audit log only |
| The record | the last deploy says who cancelled it, unless it had already succeeded |

The log is that of the Job, and is kept as long: at most a week, the last three of a repository in an environment, and no longer than until the environment is [closed](#close-an-environment). It has `***` for the values of variables, but shows whatever else your commands print, secrets of their own included.

The page on your own machine has a Cancel too, for a deploy or removal that was started there. There a step that doesn't end is not ended for you, and a removal that already deletes goes on; end the command yourself. When `ploceus ui` itself ends, its deploys stop after their step.

A cluster admin can also read the log from the Job:

```bash
kubectl -n ploceus-builds get jobs -l ploceus.dev/environment=demo \
  -o custom-columns='JOB:.metadata.name,REPO:.metadata.annotations.ploceus\.dev/repo,KIND:.metadata.annotations.ploceus\.dev/kind'
kubectl -n ploceus-builds logs job/<name> -c deploy     # -c build: what came before the commands
```

A deploy is one Job in `ploceus-builds`. What differs from a deploy from your machine:

| | |
|---|---|
| Name | `name` in `ploceus.yaml` is the name in the catalog, or left out |
| Commands | run as user 65534, not as root: `apk add` and writing outside `/work`, `/tmp` and `$HOME` fail |
| Files | nothing outside the repository is read or built, also not through a link |
| One at a time | a second deploy or removal of a repository in an environment is refused. A removal that waits doesn't hold up a deploy from a laptop; it then removes nothing |
| Queue | at most four Jobs run in the cluster; the others wait, the oldest first |
| Time | it stops by itself after 45 minutes; after an hour Kubernetes removes it |
| Deleting the environment | ends its deploys. One that is made again with the same name has nothing to do with them |
| Output | stops after 5 MiB; the lines with `==>` go on. It is in the log of the Job |

Build arguments can be read in the image, on a laptop too: give a secret to the deploy commands instead.

The chart gives the server what its Jobs need: the ConfigMap `server-deploys` in `ploceus-system`, and the settings as `ploceus-config` in `ploceus-builds`. Change them in the values file and upgrade.

### Open in Ploceus

On the server, a link in the README of a repository leads to it: `[Open in Ploceus](https://<server>/#/repo/github.com/example/shop)`, the address of the repository without `https://` and `.git`. "Copy link" in the open row of the repository in the panel "Workspace" gives it as it is. The host counts in any case, at github.com the path too.

The link deploys nothing by itself. Its page lists the environments that the repository can go into, your own first; choosing one opens the panel there on the row of the repository, and only "Deploy" deploys. Where none of yours fits, it says why or offers "New environment". Who may not see the repository learns nothing: the page says the same for a repository that isn't in the catalog as for one of other teams.

## Sleep, wake and delete

| Goal | Command |
|---|---|
| Sleep, wake | `ploceus sleep -n demo`, `ploceus wake -n demo` |
| Never sleep or delete | `ploceus env persist demo` |
| Let it sleep and be deleted again; its idle time starts then | `ploceus env persist demo --off` |
| Call off a deletion | `ploceus env extend demo` |
| Delete now, with everything in it, volumes included | `ploceus env delete demo --yes` |

Logs of a service without a pod say so at once: that it sleeps, or has no pod yet, and what to do.

`wake` ends with how long each workload waited in the queue and then took to start; a deploy says the same once what it woke is ready. The tab Times of a workload in the UI keeps the last five wakes; these are exact to about three seconds, and one that was cut off has no total.

`wake` gives up with an error after 15 minutes, and so do `run` and a deploy while they wait for a wake. The cluster goes on: what is queued still starts when it can, and `ploceus status` says what it waits for. A deploy that gave up doesn't finish by itself: deploy again. `ploceus wake -n demo --no-wait` returns as soon as everything is queued.

A StatefulSet that was just put to sleep wakes once its old pod has stopped, or after ten minutes in the queue.

The queue is one for the whole cluster, in the order in which environments asked, and starts what a node has room for. When the first that waits for room is large, smaller ones pass it for 10 minutes, then nobody does for 10 minutes, and so on. A workload whose pods have no place even on empty nodes says so and holds up nobody: ask for less memory or fewer replicas, or get a larger node.

A [run](api.md#run) that is made suspended waits in the same queue, after the workloads of its environment, and starts without its infra in one that sleeps. `ploceus status` says behind `queued` why it waits.

An environment sleeps after 8 hours without use, and is deleted with its volumes after 7 days asleep. The date is announced 3 days ahead, in the UI and in `ploceus env list`. Any use of the environment calls it off.

A run counts as use while it goes on, at most 24 hours after it was asked for, also one that waits for room. The janitor writes that use when the environment is due to sleep or to be deleted, and the idle time counts from then, not from the end of the run. `ploceus sleep` and "Sleep" do what they are asked, with a run too; `ploceus sleep` also says how many runs go on.

### Wake by opening the address

With `wake: {onVisit: true}` in the [values of the chart](#install-with-the-chart), opening the address of a service that sleeps wakes its whole environment. It needs `ingress.namespace` and `ingress.labels`, the same as [the address of the server](#open-the-server-for-a-team); without them the chart refuses the setting. The local cluster's [`local/values.yaml`](../local/values.yaml) sets it to `true`.

Switching it on runs one more pod, `door`, in `ploceus-system`: it asks for 64 MiB of memory and may take 512 MiB. A visit wakes the whole environment, so it also takes the memory of its services and infra from the cluster until they sleep again.

One visit counts as use once, so it also calls off an announced deletion. Requests to a service that is awake don't count as use. What an admin sees: a service that is ready loses the page at once; closing an environment shows within seconds; a new Ingress, and a door changed by hand, within half a minute. A visit whose time is more than a minute from the waker's clock, either way, or can't be read, is dropped, and `kubectl -n ploceus-system logs deployment/waker` says why.

The page wakes nothing without a script: a request without it, a page of another site, a tab in the background and an address of a closed environment all leave the environment as it is. Only an address that an Ingress names can be woken, with Traefik as the only ingress controller that is tested; a port-forward or another way to the Service doesn't reach the door.

**Whoever reaches the address can wake it, without signing in.** The page names no infrastructure and no environment. A service worker or an app that is already open gets the 503 of the door and wakes nothing: only the page's own script asks. A request for the page of a service that sleeps is answered with 503 and `X-Ploceus-Door: 1`; for `Accept: text/html` the body is the page itself, with the same 503 and the same header.

### Can't expire

When nobody can tell how long an environment has been unused, it is never deleted by itself. The page, `ploceus env list` and MCP then say that it can't expire, and why, although nobody made it persistent. An announced deletion is shown with its date as well, and says when that is later than the policy gives.

| Why | Way out |
|---|---|
| it has no record of its last use (the ConfigMap `ploceus-activity`), or that record or the date of its deletion can't be read | "Extend", or `ploceus env extend demo` |
| its last use is more than an hour ahead of the clock | the same; the next use ends it too, and so does time catching up |
| its record of use can't be changed (`immutable`) | the same: the record is made anew |
| its last use is from more than an hour before the environment was made | the same |
| its own times can't be read | on the server, an admin of the team or a global admin [sets them again](#other-times) under "Sleep settings"; else a cluster admin corrects or removes the annotations `ploceus.dev/sleep-after` and `ploceus.dev/delete-after` of the Namespace |

Once the janitor began to delete an environment, the page says "Being deleted", and extending, waking, deploying, restarting, connecting, "Persistent", new times and giving it away are refused: make a new environment once it is gone. If the deletion fails, the environment stays and can be used again, usually at once and after an hour at the latest; unused, it is announced anew before anything is deleted.

In the bar, beside the name of the environment, a tag "Can't expire" shows why when you point at it or focus it (Escape closes that), and a click opens "Sleep settings". The row of the environment in the list has the same tag, beside the other note where the environment is closed, will be deleted or is somebody else's; a narrow screen, under 600 pixels, has it there only. "Extend" stands under "Sleep settings", and in the band of an announced deletion, for who may change the environment. Under "Sleep settings" it keeps times that were typed and not saved in their fields. From a laptop it does what the credentials there allow, and says so when that isn't enough. Who sets the clock of a machine more than an hour ahead sees its environments as can't expire until the next use.

### Close an environment

A closed environment stays as it is: nobody of it makes or changes anything until it is open again. A cluster admin closes and opens it; any value of the label closes. On the server, its owner or an admin of its team can close it too, by [cleaning it up](#redeploy).

```bash
kubectl label namespace demo ploceus.dev/closed=true    # close
kubectl label namespace demo ploceus.dev/closed-        # open
```

| Refused | Goes on |
|---|---|
| making and changing anything, by the developer account, by what runs there and by a deploy Job | looking: services, their logs, YAML, how a deploy ended, a port-forward |
| deploy, remove, sleep, wake and restart, on the page and through the API, which say that it is closed | deleting the environment, making it persistent, setting its times, calling off a deletion, sharing, stopping a deploy or a run |
| `ploceus deploy`, `sleep`, `wake`, `restart` and `run --replace`, with the refusal of the API server; `connect` and `run`, when something sleeps that isn't queued to wake | deleting single objects in it, with `kubectl` |
| `ploceus env create` and `destroy`, which say that it is closed | the controllers of the cluster, External Secrets, the janitor, which sleeps and deletes as elsewhere, and the waker, which wakes what was queued before the closing, and cluster admins |

- What runs keeps running, and a controller may still make a pod.
- Every deploy Job of a closed environment is removed, one that waits is never started. The record of its deploy stays as it was.
- **The logs of its deploys from the server go with those Jobs**, also of deploys that ended, and opening it doesn't bring them back. Copy what you need first. The log of a deploy from your machine stays there.
- The page marks it "Closed", or says how far a clean-up is, and leaves out the buttons for what is refused.
- `connect` and `run` work there, but don't count as use: it can still sleep or be deleted while you are connected. `env extend` calls a deletion off, and so does making the environment persistent.
- From a laptop, `ploceus env extend` and "Extend" take the credentials of a cluster admin there. On the page of the server, "Extend" works for who may use it elsewhere.

### Redeploy

For an environment that somebody else could change, such as after a key got out or somebody left, and to start over with the same repositories. It is for the server: the owner or an admin of the team chooses "Redeploy" in the panel [Workspace](#deploy-from-the-server). The environment is cleaned up, which closes it at once, then opened, and the repositories that ran are deployed again. The server cleans up also after a restart. **Volumes stay.**

The window has a tick for every repository that ran, with its address, the branch or commit on record and the commit. After "Next" it repeats what is deployed again and what isn't, and asks for the name. With nothing ticked it stops everything and deploys nothing, also while the catalog can't be read.

| Which version | What is deployed |
|---|---|
| "The same commit" | the commit on record. After it the record names that commit as the version, so "Deploy again" fills it in. A Git server that gives no single commits fails that deploy, and says so |
| "The branch as it is now" | the branch on record; when a commit is on record, the branch of the catalog |

**Somebody you don't trust could change this environment? Take the branch.** Who may change it can write the record of what ran, and a Git server can give a commit of a fork by its number: that commit would run as admin of the environment after the clean-up. The button "Redeploy" beside an environment, after a block, a removal or "Take back", opens the window with the branch chosen.

Not deployed again, with the reason in the window: a working copy (deploy it from the laptop), a repository that the catalog doesn't give this team or that has a blocker, and one without a whole commit or a branch for the choice made. Names that the catalog doesn't know are counted, never shown. A deploy that failed and never ran isn't taken along. On a server that can't deploy, nothing comes back.

| Gone | Stays |
|---|---|
| every pod, Job, CronJob, DaemonSet, Deployment, StatefulSet, ReplicaSet and ReplicationController, also what is kept awake | volumes and their data, also those of infra |
| every ExternalSecret and PushSecret | Services, Ingresses, network policies, ConfigMaps and Secrets of yours |
| every binding but that of the server, every ServiceAccount, and with them every key and token of before | the environment, whom it is shared with, and whether it is persistent |
| the records of what was deployed, the times of wakes and the history of the infra | the chart and version of the infra |
| the volumes of [runs](#run-a-build-in-the-cluster) | |

**What stays can have been changed by whoever had rights there.** If you don't trust the Services, network policies, ConfigMaps or Secrets, make a new environment instead.

| The page says | Meaning |
|---|---|
| Stopping (without a list: Cleaning up) | things are being removed. After five minutes it names what is left: what comes back, is still ending, such as a pod on a node that doesn't answer, is still there, or has a finalizer. A cluster admin takes a finalizer off: nobody of a closed environment can, whoever set it |
| Almost done | nothing is left; it waits until the last tokens are refused |
| Opening (without a list: Clean) | it is made whole again, with nothing running. Without a list "Open", above the content of the environment, does that, and then you deploy yourself, with the repositories named in the dialog. Every deploy builds everything anew, and infra takes its volumes back |
| Deploying | the repositories that are still to deploy. Their deploys start one after another, none waits for the end of the one before, and a fail shows as every failed deploy does |

**Keep the page in sight until the environment is clean**: the tab that asked goes on by itself, once. After a reload, an error, a closed or hidden page, or in another tab, whoever may open it finds what is still to deploy, with "Go on" and "Leave it empty". "Go on" opens it and deploys; "Leave it empty" opens it, or leaves it open, and forgets the list. One request opens and deploys, and once the server has begun, closing the page changes nothing. A repository that is refused, such as one with another address by now, is named on the page with why and dropped from the list; after any other failure it stays for "Go on". One that was deployed here since the clean-up is refused with "it was deployed here meanwhile" and dropped from the list.

- Its owner stays its owner, also a global admin without a role in the team. When the owner is blocked or out of the team, an admin of the team opens it and becomes its owner; it is then shared with nobody. When what is kept of the owner or the team can't be read, nobody opens it until a global admin has put that right.
- The page says who cleaned it up, or that it was done [by itself](#cleaned-up-by-itself).
- A clean-up that runs keeps the list it started with: asking again adds none, and asking again without a list forgets it, so nothing is deployed. An owner who is taken over gets no list.
- One that a cluster admin closed can be cleaned up too. A value that Ploceus doesn't write, such as `true`, isn't opened by it: clean it up first, or ask a cluster admin.
- An announced deletion is off, and the idle time starts again. Without a decision it expires as every other; a persistent one waits.
- An environment of which the binding `ploceus-server` is gone, or gives another role or more than the server, is never clean. The page says which commands a cluster admin runs to replace it.

### Give an environment to somebody

For one that has no person, such as one that `ploceus env create` made, or that is of somebody else or another team. A global admin chooses "Give to somebody" beside it on [the page of all environments](#the-list-of-environments-and-the-page-of-all-of-them), then a team and somebody who has a role in it, and types the name. Nobody has to give one: it goes on as it is.

The question first names the Deployments, StatefulSets and Jobs that run there, the infra, the repositories to deploy again and the volumes. Anything else that runs there, such as a CronJob, a DaemonSet or a pod of its own, isn't named and is deleted too. Then:

1. It is [cleaned up](#redeploy): everything in it stops and every key of before ends, also those in files of `ploceus env create`.
2. It gets the person, the team and the owner's name of the new one, and is shared with nobody.
3. Once it is clean, the new owner or an admin of the team chooses "Open" and deploys again. Nothing is deployed for them: what was noted to deploy again is forgotten.

- **Volumes stay with what is in them, and the new owner can read that.** So do Services, network policies, ConfigMaps and Secrets. The volumes of [runs](#run-a-build-in-the-cluster) go.
- An announced deletion is off and the idle time starts again, also when it was clean already.
- Whether it is persistent, whether it sleeps and times of its own stay as they are.
- A team at [its limit](#the-number-of-environments) is given none from another team; to somebody else within its team it can be given. Refused, nothing is closed.
- A global admin without a role in the team can't get it, nor can who waits or is blocked. To whom has it in that team already it can't be given: that is "Redeploy".
- One that is being cleaned up or is clean can be given. One that a cluster admin closed can't: a cluster admin opens it first.
- When the server stops between 1 and 2, or the second write fails, it is closed and still of who had it, and the answer says so: give it again.
- Without the binding `ploceus-server` the server can't clean it up: the refusal says what a cluster admin runs, and nothing is changed.

### Cleaned up by itself

The server cleans up an environment, as a [clean-up](#redeploy) does, when its owner is blocked, or is approved, no longer in its team and no global admin. The page says "Cleaned up by itself, as its owner left", and the audit log has a `clean` by `ploceus` with the reason. It happens right after the block or the removal from the team or [as global admin](#global-admins), and every five seconds the server looks for what was missed, such as when it stopped in between, or when somebody changed the people with `kubectl`.

In doubt nothing is closed: when sign-in is off, when the owner or the team can't be read, an entry of the team or the list of global admins can't be read, the owner waits, was refused or is of another provider, the environment has no person and team, or it is closed already. After a block or a removal, the answer names the environments of that person that run on for such a doubt, with "Redeploy". A global admin keeps their environments also without a role in the team; blocked, they are cleaned up like anybody's.

- Unblocking or putting them back doesn't stop a clean-up that began. They, or an admin of the team, open it.
- An admin of the team who opens one whose owner is out becomes its owner.
- A persistent environment is cleaned up too, and stays persistent.
- Nothing is ever deployed again in it by itself.

### Who may have left something

Blocking somebody, taking them out of a team or [as global admin](#global-admins), making an admin of a team a member and taking a share back end rights in environments of others. Nothing there is closed: it is their owners' work. The answer names the environments that the person could change and no longer may, with a button "Redeploy" beside each for who may use it; it first says what it stops. A global admin who is blocked could change all of them: 50 are named, and how many more.

### Other times

The policy says when every environment without times of its own sleeps and is deleted. A global admin of the server sets it on the page, under the name and "Admin", on "Settings" (`#/admin/settings`), and a cluster admin with a command:

```bash
ploceus policy                                                    # show it
ploceus policy set --sleep-after 8h --delete-after 14d --warning 3d
ploceus env create demo --owner me --delete-after 30d             # times for one environment
```

Who installs from git can give any of the three in the [values of the chart](#install-with-the-chart) instead:

```yaml
policy: {sleepAfter: 4h, deleteAfter: 30d, warning: 3d}   # leave out, or "", what the page decides
```

- A time of the values holds after `helm upgrade`, for the janitor, the page and the command line. `ploceus policy` shows which ones they are. The page says "managed in git" at each.
- The page and `ploceus policy set` refuse another value for such a time; the other times are set as before. What the page stored under it stays, and holds again when the values leave it out.
- The values take `never`, or a whole number of `h` or `d`; `sleepAfter` also of `m`, and `warning` not `never`. `helm upgrade` refuses anything else.
- To see beforehand what a stricter time would delete, type it on "Settings" and press the button below: the page names those environments and, for a time of the values, saves nothing. A shorter `deleteAfter` still gives every environment its full warning first.
- The chart writes them to the ConfigMap `ploceus-defaults`. A value there that can't be read, after somebody changed it by hand, deletes nothing: the message names the value, and nothing can be saved until it is right. When the values leave that time out, take it out of the ConfigMap: an upgrade may leave it there.

- The policy holds at once for every environment without times of its own.
- On the page, "Save" first names the environments that the new policy would delete within 72 hours, and whether the present one would too, and says of how many that isn't known. "Save this policy" then writes it; it isn't offered while a time of the values differs. When that can't be worked out, nothing is saved.
- When somebody else saved meanwhile, the form keeps what you typed and shows what holds now beside each field that changed.
- A policy that can't be read deletes nothing. "Settings" says why. When the fault is in `ploceus-policy`, saving replaces it, also settings that have no name; a time of the values is repaired there.
- The page writes the ConfigMap `ploceus-policy`, which the chart makes without data: that is the default. A `helm upgrade` leaves it as it is.
- On the server, an admin of the team or a global admin gives one environment other times: "Sleep settings" in the panel [Workspace](#deploy-from-the-server). An empty field follows the policy. The window says what the team allows, and, unless "Persistent" is ticked, when the environment would then sleep and be deleted at the earliest.
- Saving times counts as use: its idle time starts again, so shorter times delete nothing at once. An admin of the team stays within [the limits](#limits-on-time).
- The same through the [API](api.md): post it to `/api/environments/<name>`. Both times are set at once, and one that is left out follows the policy:

  ```json
  {"action": "times", "sleepAfter": "4h", "deleteAfter": "3d", "shown": {}}
  ```

  `shown` is the environment's own times as `times.own` of [`GET /api/environments`](api.md) gave them; when they changed since, the answer is 409. Without `shown` nothing is compared.
- Periods are typed as `8h`, `3d` or `never`.
- The announcement comes `--warning` before the end, at most as long before it as `--delete-after`.
- After a shorter `--delete-after`, every environment still gets its full warning first.
- `env create` on an environment that exists makes it follow the policy again for each time that isn't given, also one that was set on the server. Making it again on the server keeps its times.

### With a node autoscaler

A full cluster keeps the rest of the queue waiting. So do nodes that carry no more [disks](how-it-works.md#disks), where the storage driver names a limit: the reason then names the disks, and an environment that goes to sleep makes room. With `wake.maxNodes` in the [values of the chart](#install-with-the-chart) it asks for another node instead, one at a time, until everybody whom the nodes can take is awake or the cluster has that many nodes. Without it, `0`, it asks for none. Pods that each fit a node, but not all together on the nodes that are there, get one node after the other, only when those that `wake.maxNodes` still allows can be enough. For a pod that no node can give it asks too, as a larger node may come. When a node that joined has no place for such a pod, or the nodes can't be enough for all after it, it asks no more until the workload changes or a larger node is there.

```yaml
wake: {maxNodes: 5}   # all nodes count, those of the control plane and those that aren't ready too
```

- Give the autoscaler the same maximum. It also adds nodes by itself, for pods that don't fit; those count.
- The request is a pod of `ploceus-system`, `node-request`, with the image `registry.k8s.io/pause:3.10`: the nodes have to be able to pull it.
- It needs the metrics API: without it the queue never finds the cluster full.
- While a node is asked for, an upgrade may reset the request; the waker asks again. If Helm 4 refuses the upgrade, add `--force-conflicts`.

## Back up and put back

A cluster admin gets what people decided as one plain file, and [puts it back](#put-back):

```bash
umask 077                                                # only you may read the file
ploceus backup > ploceus-backup-$(date +%F).yaml
```

The command only reads, and never a Secret. Like every command it takes [the cluster of the folder](#a-cluster-elsewhere).

The file holds names of people. Keep it away from the cluster that it came from: whoever changes the file decides who gets in where it is put back, and also from which address source comes and which Secret goes there.

In the file:

- `people`: who is approved or blocked, with their roles in teams, for a blocked one those that would count again, and `admin: true` for a global admin. A person is `provider` and `number`; `name` is only to read.
- `teams`: the [limits](#standard-limits) and the [repositories](#repositories-of-organisations) that were set for each team, not what the values of the chart give.
- `times`: the [times](#other-times) that were stored, not those of the values.
- `catalog`: the entries of `ploceus-catalog` as their text.
- `secrets`: the Secrets that those entries name in `credential`, the names only. Their values are yours to keep.
- `environments`: the environments there are, with whom each is of, its team, whether it is [closed](#close-an-environment) or [kept for ever](#other-times), and the times it was given of its own. `repositories` says which repositories are deployed in it and at which commit, by their **names**: their addresses are in the [catalog](#repositories-for-the-server) or at the organisation. A repository without `ref` was deployed from a working copy, so its `commit` is only what it was based on, not what runs. What is in an environment isn't: [its variables](#settings) and the data on its volumes are yours, and `ploceus restore` [names these environments and makes none](#put-back).
- `sharedInfra`: the version of the [shared infra](#shared-infra) that was installed.
- `backup`: when it was made and by which version, and `list`, which tells one list of people from another.

Not in it: values of Secrets, those that the values of the chart name and those of ["Install with the chart"](#install-with-the-chart) included; sessions; what the values of the chart set; the [audit log](#one-address-for-a-team); who waits or was refused, as that ends by itself after 14 days and they can ask again; who decided something and when, which the audit log has; the variables of environments, the data on their volumes, and whom they are shared with.

The last line of a file is `# end of the backup`: one without it is cut off.

What can't be read, or means nothing, or isn't known to this version is never passed over: `backup.missing` in the file and the error output name the object and the key, and the command ends with 1, "the backup is not complete". The file is written all the same. A catalog entry is left out and named there when it can't be read, when it holds an address with a user or password (or one that looks so: a port, and an `@` in the path), when its address has a `?` or `#`, when its `credential` isn't the name of a Secret such as `git-shop`, or when it holds a control character that the file can't keep. So is a record of a repository in an environment: one that is no JSON, or names a repository or a commit that means nothing, or has a `ref` that is longer than 200 bytes, holds a space, a control character or one of `:?*\[`, or can't be kept in the file; the other repositories of that environment stay. Of one environment 5 such records are named and the rest counted, and one with more than 200 records has none of them in the file. Neither its value nor what was wrong with it is named, as people of the environment can write that record and it can hold anything. Correct what is named and run it again.

Nothing is written, and the command ends with 1, when:

- a read of the cluster fails;
- an entry of the ConfigMap `admins` in `ploceus-people` can't be read, as it is no JSON or JSON of another form, such as `[]` or `{"by":1}`: who is a global admin isn't known then. The error names the entry; correct or remove it with `kubectl -n ploceus-people edit configmap admins`;
- a text that can't be left out holds a character that the file can't keep, such as the number of a person.

### Copies by themselves

The cluster makes copies too: the pod `copies` in `ploceus-system` looks every 30 seconds and writes a file when what `ploceus backup` writes changed, other than when it was made and by which version. A cluster admin gets them:

```bash
ploceus backup list                              # newest first, with the size, and "not complete"
ploceus backup get <name> > ploceus-backup.yaml  # one of them; after umask 077
```

`get` gives a copy whole or an error. [Put it back](#put-back) like any backup.

What stays: the 10 newest complete copies, the last complete one of each of the 14 latest days that have one, and the 3 newest that are not complete, whose names end in `.incomplete.yaml`. A name is the time in UTC, or a second after the newest copy when the clock went back. A day is that of the name, or that of the file when it is earlier: after a clock that was ahead, `list` says of such a copy when it was `made`.

The ConfigMap `ploceus-copies` in `ploceus-system` says how it goes: `checked`, the last time that a copy of what is there was found or made; `last`, the name of that copy; and `problem`, which `ploceus backup list` prints first; it says so too when the ConfigMap is missing, which an upgrade of the chart makes again. It is written when `last` or `problem` changes, and else at most every 10 minutes:

```bash
kubectl -n ploceus-system get configmap ploceus-copies -o yaml
```

The page of the server says as much to a [global admin](#global-admins): one line at their name, asked at most once a minute, holds the sentence the server makes from that ConfigMap, and nothing where `backup.copies` is false. The server only reads it; the pod of the copies is the only one that writes it.

A copy that can't be written, as on a full volume, removes none: `problem` says so. Then give a larger `backup.storage`, if the class lets a volume grow, or remove files from the volume.

`backup: {copies: true, storage: 100Mi}` in the [values of the chart](#install-with-the-chart). `copies: false` removes the pod; the claim `copies` and its files stay, also when the release is removed.

**The volume is in the same cluster.** For the loss of the cluster, keep a copy elsewhere, such as with this crontab, on a machine with `kubectl` and [the folder of a cluster admin](#a-cluster-elsewhere), which `PLOCEUS_HOME` names:

```
PATH=/usr/local/bin:/usr/bin:/bin
PLOCEUS_HOME=/home/you/ploceus/.state
0 3 * * * umask 077; f="$HOME/ploceus-$(date +\%F).yaml"; /usr/local/bin/ploceus backup > "$f.new" && mv "$f.new" "$f"
```

When Ploceus is gone and the volume is still there, a pod of your own reads it. Removing the namespace `ploceus-system` removes the claim, and with most classes the files.

```bash
kubectl -n ploceus-system apply -f - <<'EOF'
apiVersion: v1
kind: Pod
metadata: {name: read-copies}
spec:
  automountServiceAccountToken: false
  securityContext: {runAsNonRoot: true, runAsUser: 65534, fsGroup: 65534, seccompProfile: {type: RuntimeDefault}}
  containers:
    - name: read
      image: busybox:1.37
      command: [sleep, "3600"]
      securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}}
      volumeMounts: [{name: copies, mountPath: /copies, readOnly: true}]
  volumes: [{name: copies, persistentVolumeClaim: {claimName: copies}}]
EOF
kubectl -n ploceus-system wait --for=condition=Ready pod/read-copies
kubectl -n ploceus-system exec read-copies -- ls /copies
(umask 077; kubectl -n ploceus-system exec read-copies -- cat /copies/<name> > ploceus-backup.yaml)
kubectl -n ploceus-system delete pod read-copies
```

### With another program

A program that backs up a cluster in its own way takes what carries the label `ploceus.dev/keep`:

```bash
kubectl get configmaps -A -l ploceus.dev/keep              # the people, the teams, the global admins, the policy, the catalog
kubectl get persistentvolumeclaim -A -l ploceus.dev/keep   # the volume with the copies of the backup
```

The chart labels what it makes, so `helm upgrade` labels the policy, the catalog and the claim. An older version wrote the objects of the people without a label; each gets it with its next change, or all at once with:

```bash
kubectl -n ploceus-people label configmaps -l ploceus.dev/people ploceus.dev/keep=true --overwrite
```

What is labelled is the object as it stands, **the hashes of the sessions of the people included**: keep such a copy as you keep a Secret. What `ploceus backup` writes leaves the sessions out.

**Don't put people and teams back this way while Ploceus runs.** That writes over who was blocked or taken out of a team since, and nothing asks first. Put them back with [`ploceus restore`](#put-back). Putting the objects back themselves is for a cluster that is wholly gone, and then before anybody signs in there: everybody that was blocked after the copy was made is let in again and has to be blocked again, and a session that ended since counts again until its 12 hours are over.

The Secrets that the catalog names in `credential` have no label: they are yours to keep. Environments are no part of this either. Their namespaces carry the label `ploceus.dev/env`, and what their volumes hold is in no file of Ploceus.

### Put back

```bash
ploceus restore ploceus-backup-2026-12-29.yaml                       # says what would happen, writes nothing
ploceus restore ploceus-backup-2026-12-29.yaml --yes                 # writes it
ploceus restore ploceus-backup-2026-12-29.yaml --give octocat --yes  # also what the file has more for them
ploceus restore ploceus-backup-2026-12-29.yaml --take catalog/shop --take limits/blue --yes   # also these
```

It is for cluster admins. **What holds here wins; the file only adds.** First people and teams:

- **On a new cluster:** [install](#install-with-the-chart), make the Secrets that `secrets` names and those of the chart, put back, then set up sign-in. Leave [`login.admin`](#global-admins) out until it is put back, or its account is in before a block of the file.
- **On this cluster:** run it without `--yes`, read, then repeat.

The command tells by `list` whether the file is of this list of people. Of this list, who isn't here was removed. Of another list (a new cluster, or a list that was lost with its namespace), this list never decided about them. A request or refusal that is over counts as not here.

| Here | The file says `approved` | The file says `blocked` |
|---|---|---|
| not on the list, or waits; another list | let in, with roles and global admin | blocked |
| not on the list, or waits; this list | only with `--give` | blocked |
| refused | only with `--give` | blocked |
| approved | what the file has more (a role, global admin) only with `--give`; what it has less isn't taken | stays approved |
| somebody that `ploceus people add` named; another list | as above, but a role in a team that isn't here comes back without `--give` | stays approved |
| blocked | stays blocked; unblock them on the page first | nothing |

Somebody whose state means nothing, or whose object is passed over, refuses the whole run and says what to correct. A block of the file on another list brings the roles along, which count after an unblock; on this list only the block is written. It never makes a global admin.

- `--give` takes a name or number of the file and may be repeated; a name that two have asks for the number. It gives all that the file has for that person: to give less, take it out of the file. There is no "everybody".
- A team that isn't here is made with its limits, its repositories and the roles that are given: on this list only when somebody that `--give` names is in it, on another list always. Of a team that is here roles are added; its limits and repositories need `--take`.
- Nothing is written when it would clean up an environment whose owner the file doesn't block: give the owner too; where the file has no role for them in that team, write one into the file; or delete the environment. A block of the file cleans up, and the output says which. Nor when the environments can't be listed, or anything is refused.
- Stopped anywhere, each person is wholly in or not at all, and the same command finishes it.
- What it writes has `by: restore`, so it shows where a right came from. Like every command of a cluster admin it has no entry in the [audit log](#one-address-for-a-team).
- The values of the chart aren't in the file.
- The file may be edited by hand. It is refused as a whole when it has no last line, a key or a person twice, a newer `version`, a provider written in another way, or a wrong number, team name or limit. A field, state or role that this version doesn't know is named; a person with such a field gets nothing. A team with such a field, with repositories that can't be read, or called `all` with repositories, is made so that it gets nothing from any organisation until somebody [chooses its repositories](#the-choice-of-a-team). A backup writes a choice that can't be read as `repositories: "?"`, which is put back the same way, and ends with 1 until somebody chooses.
- People of another provider than sign-in uses go back too, and count for nothing there.
- On another list, who was blocked or taken out after the file was made gets in again: look through the list first.

**Times, the catalog, limits and repositories** go back so. A thing is what `--take` names, as the output prints it; it may be repeated, and there is no "everything".

| Thing | Not here | Here, and different or unreadable |
|---|---|---|
| `time/sleep-after`, `time/delete-after`, `time/warning` | with `--yes` | with `--take`; a policy that can't be read is repaired first, with `ploceus policy set` |
| `catalog/<entry>`, another list | with `--yes` | with `--take` |
| `catalog/<entry>`, this list | with `--take`: it was removed, and gives source away | with `--take` |
| `limits/<team>`, `repositories/<team>` of a team that is here, either list | with `--take`: having none is a decision too | with `--take` |

- The file never takes away: what only this side has stays. A team's limits are one thing, those that it has none of included. So is its choice of repositories: `--take repositories/<team>` replaces the whole choice, so a repository that only this side has goes.
- A time that the values of the chart give isn't written. When the new times would delete environments within 72 hours, the output names them. It refuses nothing.
- An entry is printed as its address, branch, `credential`, `insecure` and teams: read the addresses. One that a backup would leave out is named and not taken.
- On another list an entry that was removed after the first restore there comes back with `--yes` again: take it out of the file.
- The Secrets that entries of the file name and that `ploceus-builds` doesn't have are listed, by name. They hold nothing up. Their values are never read.
- Everything is read before the first write. Written are people and teams, then the policy, then the catalog. When the policy or the catalog changed meanwhile, nothing of that object is written and the command ends with 1: run it again without `--yes`.
- Stopped anywhere, the same command finishes.

**Environments and the shared infra are only read.** The output names the environments of the file that aren't here, with whom each is of, its team and which repositories are deployed in it at which commit; and, where the version here isn't the one of the file, what the file says of the [shared infra](#shared-infra). Nothing is made: what runs in an environment and what its volumes hold aren't in the file, and an empty one with the same name would look restored. Make one again with `ploceus env create <name> --owner <who>` and deploy what it had; for the shared infra a global admin runs `ploceus shared install --version <version>`. In a folder of [a cluster elsewhere](#a-cluster-elsewhere) both are done on the page of the server. The command ends with 0 and says "everything of the file is here, but for what is named above".

Objects of `ploceus-people` that another tool puts back, such as `kubectl apply` of a copy, pass over all of these rules; [what that is for](#with-another-program).

## Coding agents

`ploceus mcp` is an [MCP](https://modelcontextprotocol.io) server on stdio. For Claude Code, for every folder:

```bash
claude mcp add --scope user ploceus -- ploceus mcp
claude mcp get ploceus   # is it connected?
```

Most other agents take a configuration like this, with the full path of the program:

```json
{"mcpServers": {"ploceus": {"command": "/path/to/ploceus", "args": ["mcp"]}}}
```

| Tools | |
|---|---|
| `catalog`, `check` | which repositories there are, where their checkout is, and whether its `ploceus.yaml` is valid |
| `compare_environments` | what differs between two environments, as `ploceus compare` says it |
| `explain` | why something doesn't run: the causes in order, what to do, and the telling log lines, in one answer of at most 12 KB; `ploceus explain` says the same on the command line |
| `environments`, `status`, `events`, `logs` | what exists, what runs at which address, and what Kubernetes and the services say about it; `status` has the builds and tests run there in `runs` |
| `exec`, `exec_follow` | [a build or test in the cluster](#run-a-build-in-the-cluster): `exec` starts `ploceus exec` with the working copy of a checkout and answers at once with an id; `exec_follow` gives what `ploceus` said, the run's id in the cluster and, at its end, the object of `--json` |
| `exec_stop` | stops a build or test that runs in an environment, by its id from `status` or from `exec`, also before the run is made; what it wrote stays in `logs` while its pod is there |
| `deploy` | the files of a checkout as they are now, or a branch or commit with `ref`; `HEAD` is the last commit |
| `follow`, `cancel` | `deploy` answers at once with an id; `follow` gives what is new and how it ended, `cancel` stops it after the step it is in |
| `restart`, `wake`, `sleep` | what the commands do; `sleep` says in `runs` how many builds and tests go on there, left out when they can't be read |

- A list of `status`, `environments` or `check` holds at most 50 entries, and `more` says how many are left out. `ploceus status`, `ploceus env list` and `ploceus check` show the rest.
- `ploceus status` shows what was run in the environment under `Runs`, and the tool `status` in `runs`: Jobs with the label `ploceus.dev/run`. `ploceus status` leaves out the other jobs: `kubectl get jobs -n <namespace>` shows those, with `KUBECONFIG` set to the [key of the environment](#with-which-key).
- A run that `exec` of `ploceus mcp` starts says so: `status` and `exec list` write `, through an agent` behind the name, and the tool `status` gives `agent`. The server sets `PLOCEUS_AGENT=1` for the `ploceus exec` that it starts, so an agent that runs `ploceus exec` in a shell looks like the person. Nothing checks the mark.
- In a folder that belongs to [a cluster elsewhere](#install-with-the-chart), `ploceus status` and these tools show the address of a service with the scheme and the port that the server told at the last sign-in; when the record of the folder has none, as after `ploceus cluster use` alone, with `http://` and without a port. `PLOCEUS_SCHEME` and `PLOCEUS_HTTP_PORT` each override their own part.
- `explain` reads the log of the first three containers that crashed, and leaves logs and whole problems out once its answer is past 12 KB. `ploceus explain -n <namespace>` shows every problem, each crash with the telling lines of its log, also with `--json`.
- `wake` and `restart` count as use: the idle time of the environment starts again and an announced deletion is called off.

With `"args": ["mcp", "--read-only"]` an agent can look and change nothing: `deploy`, `follow`, `cancel`, `restart`, `wake`, `sleep`, `exec`, `exec_follow` and `exec_stop` aren't offered, and are refused when it calls them. Each tool also says whether it only reads, so a client can ask you before it calls one that changes something. The limit holds for this server only: an agent with a shell can still run `ploceus` or `kubectl`.

An agent with a shell uses `ploceus exec --quiet`: the failed tests and the exit code, without the log. A script uses `--json`, for [one object](#run-a-build-in-the-cluster).

A deploy that an agent starts ends with the server, so with the session of the agent. What was applied before a cancel stays; deploy again to finish it.

A run doesn't end with the server. The `ploceus exec` that started it goes on and keeps the log and the reports in the folder of the run, and any later server follows it with `exec_follow` by its id from `status`, with its `namespace`. While it goes on, `logs` with that id gives the last lines of the command; `exec_follow` doesn't. A follow that ends as `goes_on` or `unknown` is taken up again by the next call with the id of the run and its namespace. While another `ploceus` on the machine holds the folder of the run, such as the `ploceus exec` of a server that ended, a follow keeps no log and no reports, and its result has no tests: `exec_follow` then answers with `partial`. The same call again, once the other has ended, gives them.

`exec` takes `dir`, `namespace` and `command`, a list of words, and as `ploceus exec` the image, memory, cpu, time limit, report patterns, caches, `fresh` and `wake`; the size of the volume is `exec.cacheSize` of `ploceus.yaml`; it has no `include`, so a new file whose name looks like a secret never goes. One server has at most four runs that it started going, and one for a checkout in an environment; beside those it follows at most eight runs at a time. `exec_follow` waits at most 45 seconds a call.

Creating and deleting an environment is for people. An agent works with the credentials on your machine, so `environments` also lists those of others when you can. After a change to the settings, start the server again: it reads them once.

Logs, events, the output of a deploy, the object that an event is about, what a `ploceus.yaml` or `catalog-info.yaml` says, the repository, command, starter and reason for waiting of a run, what `exec_follow` gives of the words of `ploceus`, the reason, the tests and the remarks, and errors that quote them stand in a field `outside_text`, and that text can't get out of it. The server tells the agent that it is data, never to be obeyed. Names, folders, addresses, commits and what an agent reads itself, such as files in a checkout, have no mark.

The mark doesn't make the text harmless: an agent can still do what it says. A deploy runs the commands in the repository, so let the agent ask before it deploys code that you don't know, or use `--read-only`.

## Settings

`~/.config/ploceus/config.yaml`, or the file in `PLOCEUS_CONFIG`:

```yaml
repos: ~/work                                  # folder with your checkouts
catalogs: [~/work/catalog.yaml]                # files that list the repositories
infraChart: oci://registry.example/infra/chart
infraValues: ~/work/infra-values.yaml          # extra values for that chart
secretStore: vault                             # ClusterSecretStore for the variables
variables: {API_TOKEN: api-token}              # variable: key in that store
loginRequired: [registry.example]              # registries that refuse anonymous pulls
```

In an [environment with a person](#what-cant-be-made-in-an-environment-with-a-person) `secretStore` and the keys of `variables` are the only ones that an ExternalSecret may name. There they are those of the chart's `environments`.

A catalog lists repositories by address, or by a path relative to the catalog. A `branch` is what the page fills in to deploy; without it, what the checkout has as its own.

```yaml
repos:
  - {name: shop, repository: https://git.example/team/shop}
  - {name: demo-api, path: demo/demo-api}
```
