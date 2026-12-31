# Pushes missed while ServerDock was down

A push that arrives while ServerDock is down, for example during its own update, is lost unless the Git host sends it again. After each start ServerDock looks once for what it may have missed and tells you. **It builds and deploys nothing by itself.**

## What you see

Two to three minutes after a start, ServerDock asks each Git host for the newest commit of the branches it watches. When a branch has a commit that was never built here, the app's page says so:

![A notice on the app's page: there is a newer commit on main, with a Deploy button.](images/missed-pushes-line.webp)

**Deploy** builds the newest commit of the branch and deploys it, like a push would. Its question says what runs now. If the version that runs was rolled back to, or is an image you set, deploying replaces it. The Services list marks these apps with **Newer commit**, **Commits not checked** or, when there is a warning about the repository, **Check the source**.

Use **Deploy**, or send the delivery again from the webhook's page at the Git host, not both: an old delivery that is sent after a newer deploy puts the older commit live again.

"Not built here" does not always mean missed. The commit may ask for no build (`[skip ci]`), or the branch may have been moved back.

The Overview tells administrators how many apps have a newer commit and how many could not be checked. **Dismiss** closes that notice until the next start.

## Which apps are looked at

Apps that are live, have automatic builds on, and are built from the GitHub App or have a GitLab, Gitea, Forgejo or Bitbucket webhook. A stopped app is looked at too. Previews are not.

## Is it still the same repository?

A repository's name can pass to somebody else. ServerDock therefore keeps the repository's fixed ID, which it learns from a push your webhook's secret or the GitHub App has verified, and compares it where the host shows it.

| What the page says | What it means | What to do |
|---|---|---|
| It learns that with the next push | No push has arrived since this version of ServerDock | Look at the commit at your Git host, then deploy |
| Your Git host did not say | The host did not show the ID, often because the repository is private and there is no status token | The same. A [status token](git-providers.md#commit-statuses) lets ServerDock ask |
| The repository at this address is not the one that pushed before | The ID or the name changed. No Deploy button is offered | Check the **Source** on the Builds page |
| The repository has moved | The host sends the address elsewhere. No Deploy button is offered | Set the new address as the **Source** |

A warning stays until the address is changed, a verified push arrives, or a later check finds the right ID, also while automatic builds are off. The dashboard shows it and asks before a build; a build started with an API token, the command line or an AI client is not stopped, and `services.get` shows them the warning.

## When the host could not be asked

The page says so and why: no answer, the host is limiting requests, the token was refused, the repository or the branch is not there. ServerDock does not try again by itself until its next start. The repositories are asked one after another, for at most four minutes in all; what was not reached is asked first the next time.
