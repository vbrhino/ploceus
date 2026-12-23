# Security

Report a vulnerability [privately on GitHub](https://github.com/vbrhino/ploceus/security/advisories/new), not in an issue. Only the latest commit on `main` is supported.

Ploceus is early and made for a local cluster. Know this before you use it:

- The web UI has no login. It listens on `127.0.0.1` only; don't expose it.
- `local/up.sh` starts a privileged k3s container.
- A developer is admin of their own namespaces, so they can read the secrets in them.
- `ploceus mcp` marks text from logs, events, deploys and repositories, also in errors, but doesn't judge it. The mark doesn't make the text harmless: it can still mislead an agent, and the agent has your credentials. Use `--read-only` when it only has to look.
- Whoever can push to a repository can run its `deploy` commands with the credentials of the developer who deploys it.
