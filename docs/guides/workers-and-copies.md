# Workers and several copies of an app

By default an app runs in one container. Under the service's **Settings > Copies and workers** you can add:

- **Copies:** more containers of the same app. They share the visitors, and if one stops, the others keep answering. Up to 10.
- **Workers:** other programs from the same image that run beside the app, for example to work through a queue. A worker has its own command and limits, and gets no visitors. Up to 5, each with up to 10 copies.

All copies run on the same server. They help when one container stops or is restarted, not when the server fails.

Changes count from the next deploy.

## Before you add copies

- **Files.** An app that writes to a volume can have one copy only, and so can its workers: two containers must not write to the same files. Keep uploads and sessions in a database or an object store if you need more.
- **Memory.** Each container has its own limit. During a blue-green deploy the old and the new version run side by side, so everything counts twice for a moment. ServerDock warns when the limits add up to more than the server has.
- **Work that must happen once.** Every copy runs the same code, so a timer inside your app runs in each. Use a scheduled job of ServerDock instead.
- **A worker that must never run twice** needs the stop-first strategy: with blue-green, the old and the new one overlap.

A service can have 20 containers at most, a project 80 and a server 150. Databases always run one.

## Deploys, restarts and rollbacks

- A deploy goes live only when **all** containers pass their checks. A worker passes when it keeps running.
- **Restart** takes one container at a time. With two or more copies, visitors through your domain are not interrupted. Another app that calls this one directly by its service name can still reach a copy that is restarting.
- **A rollback** uses the old image with **today's** copies and workers. If the old image does not know a worker's command, remove that worker first.
- **A copy that runs but does not answer keeps getting visitors:** ServerDock notices containers that stopped, not ones that hang. Restart the app then.

## What you see

The service page shows one row for each container, such as `web.2` or `worker.1`, with its state, restarts and last exit code. "2 of 3 running" means that one is down. The live log and the log search let you choose a container.

## Rights

Copies and workers are changed by an administrator, or with an API token of admin scope. If the app uses a folder of the server (a bind mount), a new or changed worker command needs a signed-in administrator with a fresh two-factor code, like the start command.
