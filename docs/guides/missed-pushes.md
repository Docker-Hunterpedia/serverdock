# Pushes missed while ServerDock was down

A push that arrives while ServerDock is down, for example during its own update, is lost unless the Git host (GitHub, GitLab or the like) sends it again. After each start ServerDock looks once for what it may have missed and tells you. **It builds and deploys nothing by itself.** You find the notice on **Projects** in the menu, and on the app's page.

Two to three minutes after a start, ServerDock asks each Git host for the newest commit of the branches it watches. A commit is one saved change in Git.

**You need:** an app built from git with automatic builds on, and an administrator to see the notice on **Projects**.

**It takes** a minute for each app.

## See and deploy what was missed, step by step

### 1. Read the notice

In the menu, press **Projects** (1). Under **Needs attention**, administrators are told how many apps have a newer commit and how many could not be checked. Press **Open Services** (2). **Dismiss** (3) closes the notice until the next start.

![The page Your projects with a notice about a newer commit under Needs attention. Highlighted: 1, Projects in the menu; 2, Open Services; 3, Dismiss.](images/missed-pushes-1-notice.webp)

### 2. Find the app

The list of services marks the apps with **Newer commit**, **Commits not checked** or, when there is a warning about the repository, **Check the source**. Press the name of the app.

![The list of services of the project shop, with the mark Newer commit on web highlighted. api is marked Commits not checked.](images/missed-pushes-2-list.webp)

### 3. Press Deploy

The app's page says that there is a newer commit on the branch, and when it looked. Press **Deploy** in that line.

![A notice on the page of web: there is a newer commit on main. Its Deploy button is highlighted.](images/missed-pushes-3-line.webp)

"Not built here" does not always mean missed. The commit may ask for no build (`[skip ci]`), or the branch may have been moved back.

### 4. Read the question and confirm

It names the commit and says what runs now. If the version that runs was rolled back to, or is an image you set, deploying replaces it. Press **Build and deploy**.

It builds the newest commit of the branch and deploys it, like a push would. The build is queued: follow it under **Deploys › Builds**.

![The question Build and deploy shop/web, with the commit and what runs now. The button Build and deploy is highlighted.](images/missed-pushes-4-confirm.webp)

Use **Deploy**, or send the delivery again from the webhook's page at the Git host, not both: an old delivery that is sent after a newer deploy puts the older commit live again.

## Is it still the same repository?

A repository's name can pass to somebody else. ServerDock therefore keeps the repository's fixed ID, which it learns from a push that your webhook's secret or the GitHub App has verified, and compares it where the host shows it.

### When it could not check

The line then says so, under the commit. It says **it learns that with the next push** when no push has arrived since this version of ServerDock. It says **your Git host did not say** when the host did not show the ID, often because the repository is private and there is no status token. In both cases look at the commit at your Git host, then press **Deploy**. A [status token](git-providers.md#commit-statuses) lets ServerDock ask.

![The line about a newer commit, highlighted, with the sentence that ServerDock could not check that this is still the same repository.](images/missed-pushes-5-unsure.webp)

### When it warns you

| What the page says | What it means | What to do |
|---|---|---|
| **The repository at this address is not the one that pushed before.** | The ID or the name changed. No Deploy button is offered in the warning | Check the **Source** on the Builds page |
| **The repository has moved.** | The host sends the address elsewhere. No Deploy button is offered in the warning | Set the new address as the **Source** |

![A warning on the page of web, highlighted: the repository at this address is not the one that pushed before.](images/missed-pushes-6-warning.webp)

A warning stays until the address is changed, a verified push arrives, or a later check finds the right ID, also while automatic builds are off. The dashboard shows it and asks before a build. A build started with an API token, the command line or an AI client is not stopped, and `services.get` shows them the warning.

## Check the source

1. Open the app, then the **Deploys** tab (1), then **Builds** (2).
2. Look at **Repository** and **Branch** in the card **Source**.
3. If they are wrong, press **Edit source** (3), change **Repository address** or **Branch**, and press **Save source**.

![The Builds page of web. Highlighted: 1, the Deploys tab; 2, Builds; 3, Edit source.](images/missed-pushes-8-source.webp)

## If something goes wrong

The page says that the host could not be asked, and why: no answer, the host is limiting requests, the token was refused, the repository or the branch is not there.

![A line on the page of web, highlighted: ServerDock could not ask git.example.com about new commits, no answer.](images/missed-pushes-7-not-asked.webp)

ServerDock does not try again by itself until its next start. The repositories are asked one after another, for at most four minutes in all; what was not reached is asked first the next time.

| What you see | What to do |
|---|---|
| **no answer** or **it is limiting requests** | Look at your Git host. Press **Deploy** to build the newest commit yourself. |
| **the token was refused** | Save a new Git token under **All settings > Builds**. |
| **the repository was not found** or **There is no branch … any more.** | Check the source, as above. |

## Which apps are looked at

Apps that are live, have automatic builds on, and are built from the GitHub App or have a GitLab, Gitea, Forgejo or Bitbucket webhook. A stopped app is looked at too. Previews are not.
