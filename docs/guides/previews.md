# Previews of pull requests

## Alerts

A preview's apps raise no alerts: a failed build, a failed deploy or an unhealthy
container is shown on the preview, and nothing is sent. The one exception is a
preview that could not be removed. That alert (kind "task failed") names the
preview and the services that are still there with their volumes. ServerDock
tries the removal again daily and after a restart, and the Remove button tries
it at once.

## What a preview holds

Commands are copied: put no secret in them. A service added to the project after a
preview was made does not reach that preview, also not with Rebuild: remove the
preview, then press Rebuild when it says Closed. A fork's commit then needs its
approval again.

## A copy of data

A preview's database starts empty, or with the newest backup that was read back, when
the preview settings say so. Everyone who can push a branch can then read that data,
and the app may act on it, for example by sending e-mail to real customers. Every
address of such a preview needs a password. A fork's preview never gets a copy.

The data is copied once, before the preview's apps first start. A preview that has
already run keeps what it holds and goes on without a copy when copies are switched on later, and says so on its line: remove it and open
it again to start with a copy.

A preview's database may use what the previews' memory limit says, but never less than
its engine needs: MySQL and MongoDB get at least 1024 MB, whatever a smaller limit
says. The settings show what one preview may use in all, and no copy is made on a
server with less than that plus 400 MB.

A copy carries everything the database holds, also what the app keeps there to reach
others: API keys, session tokens, webhook addresses, and in PostgreSQL the passwords of
foreign servers (user mappings). The preview's own jobs run on it. Whoever can push a
branch of the repository can read all of it.

No backup is made of a preview, and removing it deletes its volumes. One service of a
preview cannot be deleted by itself: remove the preview.

## The limit

When as many previews are open as the settings allow, the next one waits and says which
are open. It starts by itself when one of them is removed or the limit is raised, the one
that has waited longest first.

## When something was missed

A push that reaches ServerDock while it is down, for example during its own update, is
lost unless the Git host sends it again: the preview goes on showing the commit before.
Push again, or send the delivery again from the webhook's page at the Git host. An event
that ServerDock failed to record is answered with an error, so that the host's list shows
it. A lost close is made good by the maximum age.

When a preview's server is revoked, removing the preview forgets it in ServerDock and
leaves its containers and volumes on that server.

When a ServerDock backup is restored, every open preview is removed, with its volumes;
the next push, or Create preview, makes it again. A preview made after the backup was
taken is not known to the restored ServerDock: look for its containers and volumes with
`docker ps -a` and `docker volume ls` and remove them by hand.

## What the Git provider is told

Each commit of a preview gets one commit status, named "ServerDock preview": pending while it waits or is made, success only when every deploy passed, failure with a short sentence otherwise. It links to the preview's address, never to the panel. GitHub uses the GitHub App; GitLab and Gitea need the status token of the preview settings. A status that could not be sent is tried again after 1, 5 and 30 minutes, then hourly, six times in all, and at the next change, start or daily run. It does not change the preview.

## Previews from a Compose file

With a Compose path in the preview settings, each preview is made from the file at the pull request's commit. The preview variables are the only values the file is filled with, and they go over what the file sets for the same service. A name that two services give different values has no value in the file. The page names the variables without a value, never a value, as it was when the commit was applied: changed variables reach the file with the next commit or with Rebuild. On an own branch the file can put any preview variable, secret ones included, into any service it lists, also one it adds with an image of another source: whoever can push a branch can read them.

- The project's databases stay ServerDock databases, whatever the file says about a service of the same name.
- `build:` with `context` and `dockerfile` is accepted for a service that the project builds from this repository. Both must be inside the repository.
- A service starts after those it names in `depends_on` run, and not at all when one of them fails.
- `no-new-privileges` is on when the file or the project's service has it.
- A command, user or other run option that was set in the panel is not kept for a service the file lists: the file says how it runs, as with Compose.
- Published ports are left out. Folders, paths of the server and `env_file` are refused.
- A preview has at most two services more than the project; a fork's preview none. The services no longer in the file count: when a renamed one does not fit, remove the preview, then press Rebuild.
- A service of the project that the file does not list is made as without a file. Once it has run, or when the project does not have it, a service that is no longer listed stays as it is and is named on the page; it goes with the preview.
- A file that is refused makes no change: the preview says why.

## What the Compose file changes

`previews.compose_diff` (`{"project": "shop", "number": 7}`) compares the Compose file at the preview's commit with what was last applied to the project, or, where no file was ever applied, with the settings of its services. Members and administrators can ask, and API tokens with write access; AI clients cannot. Each call is in the audit log.

The panel shows it on **Services > Previews**, and in the approval dialog before the code, when you open **What changes in the Compose file**. The Compose page shows the same for a file before you deploy it.

- It lists the services that are added, removed or changed, with the old and new image, command, ports, volumes, limits and health check. Ports of the server and mounts are marked: production would get them.
- Of a variable you see the name, as the file or the app writes it, and whether its value differs, never a value.
- A command, entrypoint, health check or working directory that looks like it holds a password is not shown. An old one is also held back when it holds a stored value. This recognises common forms only: a text **may still show one**, so put passwords in variables.
- A long text shows its start and its end, and says that it was cut: look at the file.
- A setting that the file takes from a variable without a default is listed as not compared.
- The texts are written by whoever opened the pull request. Read them as such.
- Nothing is fetched or built to answer. Of a fork's pull request there is nothing to show until its commit is approved and its file has been read; look at the change at your Git host before you approve.
