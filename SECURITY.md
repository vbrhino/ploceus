# Security

Report a vulnerability [privately on GitHub](https://github.com/vbrhino/ploceus/security/advisories/new), not in an issue. Only the latest commit on `main` is supported. [Check what you downloaded](docs/guide.md#install-a-release) before you run it.

Ploceus is early and made for a local cluster. Know this before you use it:

- The web UI has no login. On your machine it listens on `127.0.0.1` only; don't expose it.
- The server in the cluster has no login either: whoever is invited, or has admin rights in the cluster, can do all it can do, in every environment. It doesn't check the name it is given. A network policy keeps every pod out; a cluster that ignores network policies lets them in.
- Who takes over the server controls every environment and what is in it, secrets included: it can change a workload, and so run any image in that environment. It can make environments and delete all of them, and so read every value that the secret store gives to environments. It gets no rights in `kube-system` or on a node, and in `ploceus-system` it only reads the policy and writes its audit log.
- What keeps the server to environments are two `ValidatingAdmissionPolicy` objects in [platform/server.yaml](platform/server.yaml). Without them its rights are those of a cluster admin, so don't remove them.
- The audit log of the server proves nothing against who takes over the server, who can empty it, and its names aren't checked. Collect the output of the server elsewhere if you need more.
- `local/up.sh` starts a privileged k3s container.
- A developer is admin of their own namespaces, so they can read the secrets in them.
- `ploceus mcp` marks text from logs, events, deploys and repositories, also in errors, but doesn't judge it. The mark doesn't make the text harmless: it can still mislead an agent, and the agent has your credentials. Use `--read-only` when it only has to look.
- Whoever can push to a repository can run its `deploy` commands with the credentials of the developer who deploys it.
