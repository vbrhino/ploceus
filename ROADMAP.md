# Roadmap

Big lines, no dates. The order can change; an [issue](https://github.com/vbrhino/ploceus/issues) with your use case helps to decide.

## Now

- **Replace a service from an IDE.** `ploceus run --replace` needs a command today. It should also work with a service that is started from an IDE.
- **Wake queue and cluster autoscaler.** The queue holds workloads back until a node has room, so an autoscaler doesn't see that a node is needed. The queue has to ask for one.
- **Code in packages.** All Go code is in one package in the root. It moves to packages with borders that the compiler guards, step by step.

## Next

- **Login, roles and shared clusters.** Sign in with OpenID Connect, share an environment, and run against more than a local cluster. This is what a team needs before it can use Ploceus.
- **File sync.** Uncommitted code to a development container in the cluster, on an existing open source component.
- **Clear failures.** Pod events and the last failed deploy in the UI.

## Later

- **Tests in an environment**, as a job that goes through the same queue.
- **An environment per pull request**, started from CI, with a short life and a maximum number.
- **Environments for coding agents**, with credentials for one namespace and an end time.
- **Wake on visit.** Opening the address of a sleeping service puts it in the queue.
- **Releases** with binaries and images, once Ploceus runs without a checkout of this repository.

## Not planned

A browser IDE, a VPN or daemon on the laptop, a service mesh, a CI system, production deployments. Good tools exist for those.
