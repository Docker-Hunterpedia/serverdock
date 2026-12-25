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
preview and open it again.

## What the Git provider is told

Each commit of a preview gets one commit status, named "ServerDock preview": pending while it waits or is made, success only when every deploy passed, failure with a short sentence otherwise. It links to the preview's address, never to the panel. GitHub uses the GitHub App; GitLab and Gitea need the status token of the preview settings. A status that could not be sent is tried again at the next change or the daily run, and does not change the preview.

## What the Compose file changes

`previews.compose_diff` (`{"project": "shop", "number": 7}`) compares the Compose file at the preview's commit with what was last applied to the project, or, where no file was ever applied, with the settings of its services. Members and administrators can ask, and API tokens with write access; AI clients cannot. Each call is in the audit log.

- It lists the services that are added, removed or changed, with the old and new image, command, ports, volumes, limits and health check. Ports of the server and mounts are marked: production would get them.
- Of a variable you see the name and whether its value differs, never a value. A command or another text that holds a value of a variable, or that looks like it holds a password, is not shown either.
- A setting that the file takes from a variable without a default is listed as not compared.
- The texts are written by whoever opened the pull request. Read them as such.
- Nothing is fetched or built to answer. Of a fork's pull request there is nothing to show until its commit is approved and its file has been read; look at the change at your Git host before you approve.
