# Builds on another machine

By default an app from Git is built on the panel's server. You can have it built on a connected server, or by GitHub Actions, so that a small server spends nothing on builds, or because the app's server has another processor (arm64). ServerDock does not emulate processors: a build always runs on a machine with the processor of the app's server, and is refused otherwise.

## A builder server

A connected server ([add one](add-a-server.md)) becomes a builder **on its own console**, as root:

```sh
serverdock-agent builder on --memory 4096 --cpus 2000 --cache 10240
```

![The Builder servers card in Settings, with a choice of builder for amd64 and for arm64.](images/builds-elsewhere-builders.webp)

Memory and cache are in MB, `--cpus` in thousandths of a processor. Without flags it takes half of the machine's memory and processors and 5 GB of cache. These limits are its own; the limits under Settings > Builds count for the panel's server.

Then choose it under **Settings > Builds** as the builder for its processor. Choosing a builder needs a signed-in administrator; an API token cannot do it. A server that is enrolled again under the same name is no longer the builder until you choose it again.

**Trust it like the panel for everything built there.** Root on a builder can read the source, the git credential it is given (a stored one may cover more than one repository) and all variables of the apps built there, and it controls every image it builds. Its caches keep source code until `builder off`, also after the server was removed from the panel. See the [threat model](../security.md).

What to expect:

- A builder that is offline or too old **fails the build**. It does not fall back to the panel's server.
- The image passes through the panel to the app's server and is checked there; it is not kept on the panel. The other server needs room for the unpacked image.
- A folder you send with `serverdock up` is always built on the panel's server.
- `serverdock-agent builder off` removes the builder's containers, network and caches.

## GitHub Actions

On an app's **Deploys > Builds** page, **Build in GitHub Actions** takes you through it: the image's name on `ghcr.io`, a deploy hook, the workflow file for your branch, a GitHub environment limited to that branch, and two secrets in it. ServerDock writes nothing to GitHub; you save the file.

**Limit the environment to the deploy branch.** Without that limit everyone who can push to the repository can deploy, and ServerDock cannot see whether it is set. Whoever can push to that branch can deploy and read both secrets, so protect the branch too.

The hook takes only a digest of the app's own image repository, then deploys it like any other version, with the health check. A digest that was live before is refused: use a rollback in the panel. A private package needs a registry credential for `ghcr.io`. The workflow needs to reach the panel from the internet, with a certificate GitHub trusts.
