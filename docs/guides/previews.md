# Previews of pull requests

A preview is a copy of a project made for one pull request (GitLab calls it a merge request), at an address of its own. It is built from the pull request's commit, runs beside production with its own variables and its own databases (empty, or a copy where you ask for one), and is removed when the pull request is closed or too old. You find it under **Projects**, then your project, then the **Previews** tab.

Previews are off until an administrator switches them on for a project ([ADR 0048](../decisions/0048-previews.md)). GitHub, GitLab and Gitea or Forgejo are supported; **Bitbucket is not**. Forgejo is treated as Gitea and was not confirmed; none of the three was tried against the real service.

**You need:**

- A signed-in administrator, to save the settings.
- A project with a service that ServerDock builds from a Git repository. A project made from a template cannot have previews.
- A domain for previews, and access to its DNS settings.
- For GitHub, the GitHub App ([Git hosts](git-providers.md)). For GitLab and Gitea, two git tokens.

**It takes** about 20 minutes, plus the builds.

## Switch previews on, step by step

### 1. Open your project

In the menu, press **Projects** (1). Then press the card of your project (2), here **shop**.

![The page Your projects. Highlighted: 1, Projects in the menu; 2, the card of the project shop.](images/previews-1-open.webp)

### 2. Open the Previews tab

Press **Previews** (1), then **Set up previews** (2). The settings form appears below. Nothing is saved or switched on yet.

![The project shop. Highlighted: 1, the tab Previews; 2, the button Set up previews.](images/previews-2-tab.webp)

### 3. Choose the repository

1. In **Git host** (1), choose **GitHub**, **GitLab** or **Gitea or Forgejo**.
2. In **Repository** (2), write the address of the repository, such as `https://github.com/example/shop`. For GitHub, `example/shop` works too.

Leave **Compose file (optional)** empty to preview the project's services as they are. See [previews from a Compose file](#previews-from-a-compose-file).

![The part Repository of the preview settings. Highlighted: 1, Git host; 2, Repository.](images/previews-3-repository.webp)

### 4. Give ServerDock access at your Git host

**GitHub** uses the GitHub App (**Settings**, then **Builds**). An app made before previews existed needs two more things. At github.com, open **Settings**, **Developer settings**, **GitHub Apps**, then your app, then **Permissions & events**:

1. Under repository permissions, set **Pull requests** to **Read-only**.
2. Under subscribe to events, tick **Pull request**.
3. Save, and accept the change for each installation.

**GitLab and Gitea** need two git tokens that are stored in ServerDock first, under **Settings**, then **Builds** ([Git hosts](git-providers.md)). Then choose:

- **Token that fetches** (1): it reads the repository.
- **Token that sends commit statuses (another one)** (2): it writes the result on the commit.

![The part Repository with GitLab chosen. Highlighted: 1, Token that fetches; 2, Token that sends commit statuses.](images/previews-4-tokens.webp)

GitLab and Gitea do not recognise a bot with an ordinary user name as a bot.

### 5. Choose the server and the address

1. In **Server** (1), keep **This server**, or choose a connected server. A project with a database can only be previewed on this server.
2. In **Domain for previews** (2), write a name such as `preview.example.com`.

![The part Where and at which address. Highlighted: 1, Server; 2, Domain for previews.](images/previews-5-address.webp)

Leave the tick boxes empty unless you need them:

| Tick box | What it does |
|---|---|
| **Previews for pull requests from forks and bots, each approved by an administrator** | See [forks and bots](#pull-requests-from-forks-and-bots) first. |
| **Use the stored wildcard certificate of that domain** | Without it each preview name gets its own certificate, which counts toward Let's Encrypt's weekly limit. |
| **I accept that code in a preview can read and set cookies of the panel or an app under the same domain** | Only needed when the domain for previews shares its registrable domain (`example.com`) with the panel or an app. A separate domain avoids it. Not possible together with forks. |

### 6. Add the DNS record

At your DNS provider, add a **wildcard record** for the domain: type `A`, name `*.preview.example.com`, value the IP address of the server the previews run on. Check it from a terminal:

```
dig +short test.preview.example.com
```

It must print the server's address.

### 7. Give the previews their variables

A preview gets **only** the variables listed in this part. No value is copied from the project, and a variable you leave empty is not set.

- Type a value for each variable the app needs, such as `DATABASE_URL` (highlighted).
- `{{db.NAME}}` stands for the variable `NAME` of the preview's own database service that is called `db`. Put your database service's name there.
- Leave **Secret** ticked for passwords and keys. A secret reaches a build only when you tick **Also for builds**, and never reaches a fork.
- For another variable, choose the service under **Another variable, for**, write **Its name** and press **Add variable**.

![The part Variables of previews. Highlighted: the field Value of DATABASE_URL.](images/previews-6-variables.webp)

Config files, cron jobs, domains, ports and backup schedules are not copied. Site logins and protection settings are. Commands are copied, so put no secret in them.

If the project has a database, the part **Database data** appears below. A preview's database starts empty. You can tick **Start db with the newest backup that was read back**, but read [a copy of data](#a-copy-of-data) first.

### 8. Set a login

Where a service has no site login of its own, set one here: a **User name** (1) and a **Password** (2). Without a login, everyone who knows the address can open the preview, and the page says so.

![The part Login. Highlighted: 1, User name; 2, Password.](images/previews-7-login.webp)

### 9. Check the limits

| Field | Default | Allowed |
|---|---|---|
| **Previews open at once** | 3 per project | 1 to 20; a server has at most 10 |
| **Days after the last push before removal** | 7 | 1 to 90 |
| **Memory per container, MB** | 512 | 64 to 65536; a MySQL or MongoDB database gets at least 1024 MB |
| **Processor per container, thousandths of a core** | 500 (half a processor) | 50 to 64000, in steps of 50 |

The line below the fields (highlighted) adds up what these mean for the server. It says so when that is more memory than the server has.

![The part Limits with the line that adds up the memory of all previews highlighted.](images/previews-8-limits.webp)

### 10. Save

Keep **Previews are on** ticked at the top of the form and press **Save settings** (1). The page says **Saved. Previews are on.** The button **Switch previews off** (2) is there once previews are on.

![The bottom of the preview settings. Highlighted: 1, Save settings; 2, Switch previews off.](images/previews-9-save.webp)

### 11. Add the webhook (GitLab and Gitea only)

A webhook is the message your Git host sends to ServerDock when something happens. GitHub users skip this step: the GitHub App sends it. After the first save, the page shows a **Webhook secret** (1) **once**, and the webhook's address (2). Copy both now.

![The webhook secret and the webhook address after saving. Highlighted: 1, the secret; 2, the address.](images/previews-10-webhook.webp)

At your Git host, add a webhook to the repository:

1. **GitLab:** the project's **Settings**, **Webhooks**. Paste the secret into **Secret token** (not a signing token) and choose merge request events.
2. **Gitea or Forgejo:** the repository's **Settings**, **Webhooks**. Paste the secret into **Secret** and choose pull request events, new commits included.
3. Use the `https` address and keep certificate checks (SSL verification) on: the secret travels in every delivery.

If you lost the secret, press **Replace secret**. The old one stops working at once.

### 12. Open a pull request and look at the preview

Open a pull request at your Git host, or push a commit to one. Then press **Refresh** (the button with two arrows) on the Previews tab: the page does not update by itself. A preview that is made shows **Being made**, then **Ready**. Press **Open preview** (1) to open the app in a new tab. The button beside the address copies it (2).

![Three previews. Highlighted: 1, Open preview of the ready one; 2, its address with the copy button.](images/previews-11-list.webp)

| State | What it means |
|---|---|
| **Waiting for approval** | From a fork or a bot. An administrator must approve it. |
| **Being made** | Building or deploying. |
| **Ready** | It runs. |
| **Failed** | The build or deploy failed. The reason is on the line below. |
| **Not started: limit reached** | See [the limit](#the-limit). |
| **Being removed**, **Closed** | It is going away, or gone. |

A preview with several addresses shows them in a small menu. On the preview's own project page, the address on a service's card opens it too.

## Approve a pull request from a fork or a bot

Forks must be switched on first: see [forks and bots](#pull-requests-from-forks-and-bots). **Every commit needs an administrator's approval.**

1. Press **Approve** on the preview's line.
2. Read what the code can reach, and press the link to look at the commit at your Git host.
3. Press **Approve this commit**.

![The question Approve this commit, with the list of what a stranger's code can reach and the button Approve this commit highlighted.](images/previews-12-approve.webp)

Approving starts the build; it is not built yet when the window closes. If a newer commit arrived while you were reading, nothing is approved and the window shows the newer one.

## Rebuild or remove a preview

A push builds the new commit; a close or merge removes the preview. You can also act by hand:

- **Rebuild** (1) builds the same commit again. It is on a failed or ready preview, and on one that ended by its age, by hand or by a restore.
- **Remove** (2) takes the preview and its volumes away.

![A failed preview. Highlighted: 1, Rebuild; 2, Remove.](images/previews-14-rebuild.webp)

Remove asks first. Press **Remove preview**. The data of the preview is deleted and cannot be brought back. A push does not bring the preview back: only reopening the pull request, or **Rebuild**. The preview is gone when the page says **Closed**.

![The question Remove the preview, with the button Remove preview highlighted.](images/previews-15-remove.webp)

## Switch previews off

Press **Switch previews off** (the picture in step 10). Nothing new is built. Open previews run until their pull request is closed or they reach their age. To remove them all now, press **Remove all previews** under the list.

## From a terminal

```
serverdock app previews shop
serverdock app previews shop rebuild 12
```

More in [the command line](cli.md). Approving is only possible in the panel. A push to production can wait for one running preview build or deploy.

## Previews from a Compose file

A project that deploys a Compose file from Git needs no extra setup: the file at the pull request's commit is read, `build:` is accepted for the pull request's own repository, host ports are left out and folder mounts are refused.

With a Compose path in the preview settings, each preview is made from the file at the pull request's commit. The preview variables are the only values the file is filled with, and they go over what the file sets for the same service. A name that two services give different values has no value in the file. The page names the variables without a value, never a value, as it was when the commit was applied: changed variables reach the file with the next commit or with **Rebuild**. On an own branch the file can put any preview variable, secret ones included, into any service it lists, also one it adds with an image of another source: whoever can push a branch can read them.

- The project's databases stay ServerDock databases, whatever the file says about a service of the same name.
- `build:` with `context` and `dockerfile` is accepted for a service that the project builds from this repository. Both must be inside the repository.
- A service starts after those it names in `depends_on` run, and not at all when one of them fails.
- `no-new-privileges` is on when the file or the project's service has it.
- A command, user or other run option that was set in the panel is not kept for a service the file lists: the file says how it runs, as with Compose.
- Published ports are left out. Folders, paths of the server and `env_file` are refused.
- A preview has at most two services more than the project; a fork's preview none. The services no longer in the file count: when a renamed one does not fit, remove the preview, then press **Rebuild**.
- A service of the project that the file does not list is made as without a file. Once it has run, or when the project does not have it, a service that is no longer listed stays as it is and is named on the page; it goes with the preview.
- A file that is refused makes no change: the preview says why.

### See what the Compose file changes

On a preview's line, open **What changes in the Compose file**. The page compares the file at the preview's commit with what was last applied to the project, or, where no file was ever applied, with the settings of its services. The approval window has the same list, before the code. The Compose page shows it for a file before you deploy it.

![The list of previews with the line What changes in the Compose file highlighted.](images/previews-13-compose.webp)

- It lists the services that are added, removed or changed, with the old and new image, command, ports, volumes, limits and health check. Ports of the server and mounts are marked: production would get them.
- Of a variable you see the name, as the file or the app writes it, and whether its value differs, never a value.
- A command, entrypoint, health check or working directory that looks like it holds a password is not shown. An old one is also held back when it holds a stored value. This recognises common forms only: a text **may still show one**, so put passwords in variables.
- A long text shows its start and its end, and says that it was cut: look at the file.
- A setting that the file takes from a variable without a default is listed as not compared.
- The texts are written by whoever opened the pull request. Read them as such.
- Nothing is fetched or built to answer. Of a fork's pull request there is nothing to show until its commit is approved and its file has been read; look at the change at your Git host before you approve.

The same list is the API action `previews.compose_diff` (`{"project": "shop", "number": 7}`). Members and administrators can ask, and API tokens with write access; AI clients cannot. Each call is in the audit log.

## Pull requests from forks and bots

Off by default. When on, they run only on a connected server that is kept for them: it must be a builder (`serverdock-agent builder on`, see [builds elsewhere](builds-elsewhere.md)), hold no other project, not be the default builder and not be the same machine as the panel or another server. ServerDock cannot see containers there that it did not start, so use a machine with nothing else on it.

**Every commit needs an administrator's approval.** The window links to the changes and says what the code can reach: the preview's plain variables, the images or start commands of its services, the other previews on that server, the internet, that server's local network and its metadata address, its processor and memory. It gets no secret variable, no git or registry credential and no copy of a database, and its build cache is thrown away. Look at the changes at your Git host before you approve: you also approve whatever the commit downloads while it builds and runs.

## A copy of data

A preview's database starts empty, or with the newest backup that was read back, when the preview settings say so. Everyone who can push a branch can then read that data, and the app may act on it, for example by sending e-mail to real customers. Every address of such a preview needs a password. A fork's preview never gets a copy.

The data is copied once, before the preview's apps first start. A preview that has already run keeps what it holds and goes on without a copy when copies are switched on later, and says so on its line: remove it and open it again to start with a copy.

A preview's database may use what the previews' memory limit says, but never less than its engine needs: MySQL and MongoDB get at least 1024 MB, whatever a smaller limit says. The settings show what one preview may use in all, and no copy is made on a server with less than that plus 400 MB.

A copy carries everything the database holds, also what the app keeps there to reach others: API keys, session tokens, webhook addresses, and in PostgreSQL the passwords of foreign servers (user mappings). The preview's own jobs run on it. Whoever can push a branch of the repository can read all of it.

No backup is made of a preview, and removing it deletes its volumes. One service of a preview cannot be deleted by itself: remove the preview.

## The limit

When as many previews are open as the settings allow, the next one waits and says which are open. It starts by itself when one of them is removed or the limit is raised, the one that has waited longest first.

## If something goes wrong

| What you see | What to do |
|---|---|
| **The settings were not saved. Check the marked fields.** | Each wrong field says what is wrong. Fix it and save again. |
| **Status unknown: the previews could not be read.** | Press **Refresh**. |
| No preview appears after a pull request | Press **Refresh**. Check the webhook (GitLab, Gitea: the page shows the last delivery) or the GitHub App permission and event. |
| A push while ServerDock was down did not arrive, for example during its own update | The preview goes on showing the commit before. Push again, or send the delivery again from the webhook's page at the Git host. (For an app's own branch ServerDock [catches up or shows a newer commit after a start](missed-pushes.md); previews are not looked at.) |
| An event that ServerDock failed to record | It is answered with an error, so the host's delivery list shows it. A lost close is made good by the maximum age. |
| A preview could not be removed | ServerDock sends an alert (kind "task failed") that names the preview and the services still there with their volumes. It tries again daily and after a restart; **Remove** tries at once. |

## What a preview holds

Commands are copied: put no secret in them. A service added to the project after a preview was made does not reach that preview, also not with **Rebuild**: remove the preview, then press **Rebuild** when it says **Closed**. A fork's commit then needs its approval again.

## Good to know

- A preview's apps raise no alerts: a failed build, a failed deploy or an unhealthy container is shown on the preview, and nothing is sent. The one exception is a preview that could not be removed.
- When a preview's server is revoked, removing the preview forgets it in ServerDock and leaves its containers and volumes on that server.
- When a ServerDock backup is restored, every open preview is removed, with its volumes; the next push, or **Rebuild**, makes it again. A preview made after the backup was taken is not known to the restored ServerDock: look for its containers and volumes with `docker ps -a` and `docker volume ls` and remove them by hand.

## What the Git provider is told

Each commit of a preview gets one commit status, named "ServerDock preview": pending while it waits or is made, success only when every deploy passed, failure with a short sentence otherwise. It links to the preview's address, never to the panel. GitHub uses the GitHub App; GitLab and Gitea need the status token of the preview settings. A status that could not be sent is tried again after 1, 5 and 30 minutes, then hourly, six times in all, and at the next change, start or daily run. It does not change the preview.
