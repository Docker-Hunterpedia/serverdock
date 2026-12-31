# Deploy on a push from GitLab, Gitea, Forgejo or Bitbucket

A push to your branch can build and deploy an app, and the result can show beside the commit ([plan 0038](../plans/0038-operator-tools.md)). GitHub has its own app: see Settings › Builds. ServerDock's tests follow the providers' documents; a delivery from the real services was not tested yet.

## The webhook

1. On the app's **Deploys > Builds** page, set the **Source** (repository and branch).

   ![The Source card of the Builds page, with the repository, branch, Dockerfile and automatic builds.](images/git-providers-source.webp)

2. On the same tab, choose the provider and create the webhook. The address and the secret are shown once.

   ![The Webhook card of the Builds page, with a list to choose who calls it and a Create webhook button.](images/git-providers-webhook.webp)

3. Add the webhook at the provider, for **push events** only, as **JSON**:

| Provider | Where the secret goes | Good to know |
|---|---|---|
| GitLab | **Secret token** | GitLab 17.4 or newer. It sends the secret itself with each delivery, inside TLS. Changing the provider makes a new secret |
| Gitea, Forgejo | **Secret** | The delivery is signed with it |
| Bitbucket Cloud | **Secret** | The delivery is signed with it. Without a secret Bitbucket signs nothing and ServerDock refuses it |

The provider must reach your panel at a public address with a valid certificate.

- Only a push to the app's own repository and branch builds. Other branches, tags and events are answered and ignored.
- `[skip ci]`, `[ci skip]`, `[no ci]` or `[skip deploy]` in the newest commit's message skips the build.
- The same delivery sent again within 72 hours starts nothing, unless the first one could not queue a build (that works 20 times an hour for one app). If a build is missing, start it by hand on the app's page. (GitLab: a branch moved back to an older commit and then forward again within that time can look like a repeat.)

A push that arrives while ServerDock is down is not lost from view: see [pushes missed while ServerDock was down](missed-pushes.md).

## Previews and private repositories

A preview builds what anyone who may push a branch has written, and that can name other repositories as submodules. Use a token limited to this repository.

A branch whose name has a `+` gets no preview.

## Commit statuses

Save a second token under Settings › Builds, then choose it as the **Status token** of the app's source. Give it only the right to write commit statuses, and give the token that fetches the code read rights only: a Dockerfile can read the fetch token, never the status token.

- The status is sent only to the repository's own host (for Bitbucket, its API).
- Bitbucket needs a link, so a panel domain must be set.
- A git server on a private address gets no status.

## Apps on a connected server

An app built from Git, or from a folder you send, can run on a connected server. It is built on the panel's server; the image is checked and passed on to the other server, and is not kept on the panel. The two servers need the same processor, and the other server needs room for the unpacked image. A connected server can also be made a builder on its own console (`serverdock-agent builder on`, with its own limits `--memory`, `--cpus` and `--cache`) and then chosen under Settings › Builds for its processor, by a signed-in administrator ([builds on another machine](builds-elsewhere.md)). A build for a server runs on the builder chosen for that server's processor; with none chosen it runs on the panel's server, when that has the processor, and is refused otherwise. A folder you send is always built on the panel's server, and the build time limit is the panel's.

What a builder server can read: the source, the Git credential it is given (a stored one may cover more than one repository) and **all** variables of the apps built there, because the app's `serverdock.toml` says which of them the build gets. Its caches keep source code until `builder off`, also after the server was removed from the panel.

## The processor

An image is built for the processor of the server that runs it. A `FROM` line with `--platform` that names another processor makes the build fail. Remove the `--platform`.

## Without a Dockerfile: Railpack

A service built from Git can be built by [Railpack](https://railpack.com) instead, which works out from the files how to build and start the app. Choose **Build with: Railpack (no Dockerfile needed)** in the source on the app's Builds page, or `"method": "railpack"` in `services.set_git_source`. ServerDock never switches by itself. It has been run against real Railpack and BuildKit only with a minimal shell-script app, **not yet with a Node.js app or a static site**.

- **Port.** The app has to listen on the port in `PORT`. When you switch, ServerDock adds that variable with the service's port, unless you have one; deploy or build to apply it. A preview gets only the variables listed for previews, and `PORT` with the service's port besides. If `PORT` and the app's port differ, the build log and the answer to a change of the port say so; ServerDock does not change the variable.
- **Build secrets.** `[build] secrets` in `serverdock.toml` work, and every build step sees each of them as a variable, so also the install scripts of all your dependencies (with a Dockerfile, only the steps that ask for a secret get it). The planning step is told the names only. A name starting with `RAILPACK_` is refused.
- **Settings of Railpack** go into a `railpack.json` in the folder that is built. `[build] args` and `[build] dockerfile` are for a Dockerfile, and both are refused.
- **Not for** a static site that serves a folder of the repository, or for a folder you send with `serverdock up`, which is refused for such an app. Building in GitHub Actions needs a Dockerfile.
- **Your command.** A start command of the service or of a process type is run word for word, without a shell, so write it as separate words. On a connected server this needs an up-to-date agent. Without one, the app starts as Railpack planned it.
- **What it downloads.** The images it builds with are pinned by digest; the language versions and packages your app asks for are not. The first build downloads about 500 MB of base images and needs about 2 GB of free disk for them, plus your app's language and packages. A fork's pull request downloads them again every time. On a 1 GB server, build on a builder server or in CI. In that one run the builder used at most about 330 MB of memory and kept about 860 MB of cache, the image was 151 MB, and a build took about a minute, then 50 seconds the second time, not counting any download (the base images came from a local copy). An app that installs a language and packages needs more.
- **Disk.** While Railpack builds, the free space of Docker's disk is watched: the build is refused or stopped when less than 5% of the disk is free (at least 1 GB, at most 5 GB). Outside previews, **Clear build cache** frees what earlier builds kept. If the disk runs low while Docker loads the finished image, Docker may keep what it had unpacked for up to a day. From Docker 29.9, `docker image prune` on that server frees it at once; that command also stops image downloads that are still running there.
- A passing download fault is tried once more. A build's time limit covers planning and building together, and a failure says which of the two it was. The repository may be at most 1 GB.

