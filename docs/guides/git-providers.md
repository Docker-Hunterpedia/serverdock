# Deploy on a push from GitLab, Gitea, Forgejo or Bitbucket

A push to your branch can build and deploy an app, and the result can show beside the commit ([plan 0038](../plans/0038-operator-tools.md)). You set it up on the app's **Deploys > Builds** page. GitHub has its own app: see **All settings > Builds**. ServerDock's tests follow the providers' documents; a delivery from the real services was not tested yet.

A **webhook** is a message the git host sends to ServerDock after a push. A **token** is a password made for one purpose.

**You need:** to be an administrator, a service in ServerDock, a repository with a Dockerfile (or use [Railpack](#without-a-dockerfile-railpack)), and a panel that the provider can reach at a public address with a valid certificate ([give the panel a domain](first-deploy.md#give-the-panel-a-domain-recommended)).

**It takes** about 10 minutes.

## Set it up, step by step

### 1. Open the Builds page of the app

Open the app from its project. Press **Deploys** (1), then **Builds** (2), then **Build from a git repository** (3). An app that already builds from git shows **Edit source** instead.

![The Builds page of an app that runs from an image. Highlighted: 1, Deploys; 2, Builds; 3, Build from a git repository.](images/git-providers-1-builds.webp)

A public repository needs no token: go to step 4.

### 2. For a private repository, add a token

First make a token at your git host that may only **read** the repositories you build. The Dockerfile of the repository can read this token, so give it nothing more. Then press **All settings** in the menu, **Builds**, and under **Git tokens** press **Add token**.

![The card Git tokens. Highlighted: Add token.](images/git-providers-2-token.webp)

### 3. Save the token

Give a **Name**, the **Git host** (1) with no `https://` and no path, such as `gitlab.example.com`, a **User name** (`oauth2` for GitLab personal tokens, `x-access-token` for GitHub tokens, or the deploy token's user name) and the **Token** (2). Press **Add token** (3). The token is sealed and never shown again.

![The form to add a git token. Highlighted: 1, Git host; 2, Token; 3, Add token.](images/git-providers-3-token-form.webp)

### 4. Name the repository and the branch

Go back to the Builds page of step 1. Type the **Repository address** (1), only `https`, such as `https://gitlab.example.com/shop/web.git`, and the **Branch** (2). Never put a token in the address.

![The card Source with its form. Highlighted: 1, Repository address; 2, Branch.](images/git-providers-4-source.webp)

The other fields may stay empty: **Dockerfile** (empty means `Dockerfile`) and **Context folder** (empty means the root of the repository).

### 5. Choose the access and save

For a private repository choose **A stored git token** and pick it in **Git token** (1). To see the result beside each commit, choose your provider under **Commit statuses** and a **Status token** (2): see [Commit statuses](#commit-statuses). Keep **Build automatically** ticked, then press **Save and build from git** (3).

![The access part of the form. Highlighted: 1, Git token; 2, Status token; 3, Save and build from git.](images/git-providers-5-access.webp)

A new source also reads `serverdock.toml` from the repository: whoever can push can then change the port, the command and more. See [serverdock.toml](config-file.md).

### 6. Create the webhook

Under **Webhook**, choose your provider in **Who calls it** (1) and press **Create webhook** (2).

![The card Webhook. Highlighted: 1, Who calls it set to GitLab; 2, Create webhook.](images/git-providers-6-webhook.webp)

### 7. Copy the address and the secret

The card shows the **URL** (1) and the **Signing secret** (2). Copy both now: press **Copy secret** (3). **The secret is shown once.** To get a new one, press **Replace webhook**; the old address and secret then stop working at once.

![The new webhook with an example address and secret. Highlighted: 1, the URL; 2, the secret; 3, Copy secret.](images/git-providers-7-secret.webp)

### 8. Add the webhook at the provider

Add it for **push events** only, as **JSON**:

| Provider | Where to add it | Where the secret goes | Good to know |
|---|---|---|---|
| GitLab | In the project, **Settings**, **Webhooks**, choose **Push events** | **Secret token** | GitLab 17.4 or newer. It sends the secret itself with each delivery, inside TLS. Changing the provider makes a new secret |
| Gitea, Forgejo | In the repository, **Settings**, **Webhooks**, add a Gitea (or Forgejo) webhook with content type `application/json` and push events | **Secret** | The delivery is signed with it |
| Bitbucket Cloud | In the repository, **Repository settings**, **Webhooks**, with the **Repository push** trigger | **Secret** | The delivery is signed with it. Without a secret Bitbucket signs nothing and ServerDock refuses it |

### 9. Push, and look at the builds

Push a commit to the branch. The build appears under **Builds** on the same page. You can also press **Build now** to build the newest commit of the branch. A build that succeeds queues a deploy.

![The list of builds. Highlighted: Build now.](images/git-providers-8-builds-list.webp)

## What starts a build

- Only a push to the app's own repository and branch builds. Other branches, tags and events are answered and ignored.
- `[skip ci]`, `[ci skip]`, `[no ci]` or `[skip deploy]` in the newest commit's message skips the build.
- The same delivery sent again within 72 hours starts nothing, unless the first one could not queue a build (that works 20 times an hour for one app). If a build is missing, start it by hand on the app's page. (GitLab: a branch moved back to an older commit and then forward again within that time can look like a repeat.)

For a push that arrives while ServerDock is down, ServerDock [catches it up or shows it after the next start](missed-pushes.md).

A [locked](deploy-lock.md) app builds nothing and deploys nothing on a push. The push is noted on the app's page. Your provider's webhook log shows how ServerDock answered.

## Previews and private repositories

A preview builds what anyone who may push a branch has written, and that can name other repositories as submodules. Use a token limited to this repository.

A branch whose name has a `+` gets no preview.

## Commit statuses

A commit status is the small result mark that your git host shows beside a commit. Save a second token under **All settings > Builds**, then choose it as the **Status token** of the app's source (step 5). Give it only the right to write commit statuses, and give the token that fetches the code read rights only: a Dockerfile can read the fetch token, never the status token.

- The status is sent only to the repository's own host (for Bitbucket, its API).
- Bitbucket needs a link, so a panel domain must be set.
- A git server on a private address gets no status.
- A git server of your own needs a certificate from a public authority, such as Let's Encrypt. With one from your own certificate authority the build fails with "unable to get local issuer certificate".

## If something goes wrong

| What you see | What to do |
|---|---|
| A push starts no build | Check the branch, that **Build automatically** is on, and the delivery list of the webhook at your provider. The card **Webhook** shows **Last used**. |
| The build fails | Press the build number to read its log and **Why it failed**. See [why a deploy failed](why-a-deploy-failed.md). |
| A git token shows **Lost: save it again** | The master key was lost. Save the token again under **All settings > Builds**. |

## Apps on a connected server

An app built from Git, or from a folder you send, can run on a connected server. It is built on the panel's server; the image is checked and passed on to the other server, and is not kept on the panel. The two servers need the same processor, and the other server needs room for the unpacked image. A connected server can also be made a builder on its own console (`serverdock-agent builder on`, with its own limits `--memory`, `--cpus` and `--cache`) and then chosen under Settings › Builds for its processor, by a signed-in administrator ([builds on another machine](builds-elsewhere.md)). A build for a server runs on the builder chosen for that server's processor; with none chosen it runs on the panel's server, when that has the processor, and is refused otherwise. A folder you send is always built on the panel's server, and the build time limit is the panel's.

What a builder server can read: the source, the Git credential it is given (a stored one may cover more than one repository) and **all** variables of the apps built there, because the app's `serverdock.toml` says which of them the build gets. Its caches keep source code until `builder off`, also after the server was removed from the panel.

## The processor

An image is built for the processor of the server that runs it. A `FROM` line with `--platform` that names another processor makes the build fail. Remove the `--platform`.

## Without a Dockerfile: Railpack

A service built from Git can be built by [Railpack](https://railpack.com) instead, which works out from the files how to build and start the app. Choose **Build with: Railpack (no Dockerfile needed)** in the source on the app's Builds page (step 4), or `"method": "railpack"` in `services.set_git_source`. ServerDock never switches by itself. It has been run against real Railpack and BuildKit only with a minimal shell-script app, **not yet with a Node.js app or a static site**.

![The choice Build with. Highlighted: Railpack (no Dockerfile needed).](images/git-providers-railpack.webp)

- **Port.** The app has to listen on the port in `PORT`. When you switch, ServerDock adds that variable with the service's port, unless you have one; deploy or build to apply it. A preview gets only the variables listed for previews, and `PORT` with the service's port besides. If `PORT` and the app's port differ, the build log and the answer to a change of the port say so; ServerDock does not change the variable.
- **Build secrets.** `[build] secrets` in `serverdock.toml` work, and every build step sees each of them as a variable, so also the install scripts of all your dependencies (with a Dockerfile, only the steps that ask for a secret get it). The planning step is told the names only. A name starting with `RAILPACK_` is refused.
- **Settings of Railpack** go into a `railpack.json` in the folder that is built. `[build] args` and `[build] dockerfile` are for a Dockerfile, and both are refused.
- **Not for** a static site that serves a folder of the repository, or for a folder you send with `serverdock up`, which is refused for such an app. Building in GitHub Actions needs a Dockerfile.
- **Your command.** A start command of the service or of a process type is run word for word, without a shell, so write it as separate words. On a connected server this needs an up-to-date agent. Without one, the app starts as Railpack planned it.
- **What it downloads.** The images it builds with are pinned by digest; the language versions and packages your app asks for are not. The first build downloads about 500 MB of base images and needs about 2 GB of free disk for them, plus your app's language and packages. A fork's pull request downloads them again every time. On a 1 GB server, build on a builder server or in CI. In that one run the builder used at most about 330 MB of memory and kept about 860 MB of cache, the image was 151 MB, and a build took about a minute, then 50 seconds the second time, not counting any download (the base images came from a local copy). An app that installs a language and packages needs more.
- **Disk.** While Railpack builds, the free space of Docker's disk is watched: the build is refused or stopped when less than 5% of the disk is free (at least 1 GB, at most 5 GB). Outside previews, **Clear build cache** frees what earlier builds kept. If the disk runs low while Docker loads the finished image, Docker may keep what it had unpacked for up to a day. From Docker 29.9, `docker image prune` on that server frees it at once; that command also stops image downloads that are still running there.
- A passing download fault is tried once more. A build's time limit covers planning and building together, and a failure says which of the two it was. The repository may be at most 1 GB.

