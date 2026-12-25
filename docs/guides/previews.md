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

## What the Git provider is told

Each commit of a preview gets one commit status, named "ServerDock preview": pending while it waits or is made, success only when every deploy passed, failure with a short sentence otherwise. It links to the preview's address, never to the panel. GitHub uses the GitHub App; GitLab and Gitea need the status token of the preview settings. A status that could not be sent is tried again at the next change or the daily run, and does not change the preview.
