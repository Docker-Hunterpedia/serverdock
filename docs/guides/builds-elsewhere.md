# Builds on another machine

By default an app from Git is built on the panel's server. You can have it built on a connected server, or by GitHub Actions, so that a small server spends nothing on builds, or because the app's server has another processor (arm64). ServerDock does not emulate processors: a build always runs on a machine with the processor of the app's server, and is refused otherwise.

A **builder** is a server that builds images for other servers. You choose it under **All settings > Builds**. GitHub Actions is set up on an app's **Deploys > Builds** page.

**You need:** to be a signed-in administrator. For a builder: a [connected server](add-a-server.md) with the right processor and its root console. For GitHub Actions: a repository on GitHub and a panel that GitHub can reach.

**It takes** about 15 minutes.

## A builder server

### 1. Switch the builder on

On the connected server's **own console**, as root, run:

```sh
serverdock-agent builder on --memory 4096 --cpus 2000 --cache 10240
```

Memory and cache are in MB, `--cpus` in thousandths of a processor. Without flags it takes half of the machine's memory and processors and 5 GB of cache. These limits are its own; the limits under **All settings > Builds** count for the panel's server.

### 2. Choose it in the panel

Press **All settings**, then **Builds**. On the card **Builder servers**, choose the server for its processor (1) and press **Save builders** (2).

![The card Builder servers with the server web1 chosen for amd64. Highlighted: 1, Builder for amd64; 2, Save builders.](images/builds-elsewhere-1-builds-card.webp)

Choosing a builder needs a signed-in administrator; an API token cannot do it. A server that is enrolled again under the same name is no longer the builder until you choose it again.

**Trust it like the panel for everything built there.** Root on a builder can read the source, the git credential it is given (a stored one may cover more than one repository) and all variables of the apps built there, and it controls every image it builds. Its caches keep source code until `builder off`, also after the server was removed from the panel. See the [threat model](../security.md).

### What to expect

- A builder that is offline or too old **fails the build**. It does not fall back to the panel's server.
- The image passes through the panel to the app's server and is checked there; it is not kept on the panel. The other server needs room for the unpacked image.
- A folder you send with `serverdock up` is always built on the panel's server.
- `serverdock-agent builder off` removes the builder's containers, network and caches.

## GitHub Actions

GitHub builds the image, puts it in GitHub's registry `ghcr.io` and calls your panel, which deploys it. ServerDock writes nothing to GitHub; you save the file.

### 1. Start

Open the app, press **Deploys**, then **Builds**, then **Build in GitHub Actions**.

![The Builds page of an app. Highlighted: Build in GitHub Actions.](images/builds-elsewhere-2-open.webp)

### 2. Name the image

This step shows for an app whose image is not on `ghcr.io` yet. Type the **Image** (1), such as `ghcr.io/OWNER/REPO` in lower case, and press **Save image** (2). A private package needs a registry credential for `ghcr.io`.

![Step 1 of the card. Highlighted: 1, Image; 2, Save image.](images/builds-elsewhere-3-image.webp)

### 3. Make the deploy hook

A **deploy hook** is an address that GitHub calls after a build. Press **Make hook**.

![Step 2 of the card. Highlighted: Make hook.](images/builds-elsewhere-4-hook.webp)

### 4. Copy the secret

**The secret is shown once.** Press **Copy secret** and keep it for step 6.

![The new hook with an example secret. Highlighted: Copy secret.](images/builds-elsewhere-5-secret.webp)

### 5. Say what to build

Type the **Branch** (1). **Folder to build**, **Dockerfile** and **Processor of the app's server** may keep their values if they fit. Press **Write the workflow** (2).

![Step 3 of the card. Highlighted: 1, Branch; 2, Write the workflow.](images/builds-elsewhere-6-what.webp)

### 6. Make the environment at GitHub and add the secrets

In the GitHub repository, open **Settings**, then **Environments**, and make the environment the card names. Under **Deployment branches and tags** choose **Selected branches and tags** and add only your branch. Then add two secrets to this environment, `SERVERDOCK_HOOK_URL` (press **Copy address**) and `SERVERDOCK_HOOK_SECRET` (from step 4).

**Limit the environment to the deploy branch.** Without that limit everyone who can push to the repository can deploy, and ServerDock cannot see whether it is set. Whoever can push to that branch can deploy and read both secrets, so protect the branch too.

![Steps 4 and 5 of the card with an example address. Highlighted: Copy address.](images/builds-elsewhere-7-secrets.webp)

### 7. Save the workflow file

Press **Download the file** (1) or **Copy the text** (2), and save it in your repository at the path the card shows. Commit and push. GitHub then builds, and the deploy appears on the app's **Deploys** page.

![Step 6 of the card. Highlighted: 1, Download the file; 2, Copy the text.](images/builds-elsewhere-8-file.webp)

### What the hook accepts

The hook takes only a digest of the app's own image repository, then deploys it like any other version, with the health check. A digest that was live before is refused: use a rollback in the panel. The workflow needs to reach the panel from the internet, with a certificate GitHub trusts.

## If something goes wrong

| What you see | What to do |
|---|---|
| The build fails because the builder is offline or too old | Bring the server back or update its agent, or choose **None chosen** under **All settings > Builds**. |
| A build is refused because of the processor | Choose a builder with the processor of the app's server. |
| The workflow cannot reach the panel | The panel needs a domain with a certificate GitHub trusts: [give the panel a domain](first-deploy.md#give-the-panel-a-domain-recommended). |
| The hook refuses the deploy | The card on the **Builds** page shows when a call was last refused and why. Check that the image is the app's own repository and new. |
