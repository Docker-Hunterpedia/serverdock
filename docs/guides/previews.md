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
