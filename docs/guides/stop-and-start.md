# Stop and start a service

Stop a service when you do not want it to run for a while, without deleting it. Its settings, data, deploy history and domains stay.

## Stop

On the service's page choose **Stop** (also under **Settings > Move or delete**, and in the **⋯** menu of a row on the Services page). A question names what will stop answering and which other services use this one.

![The question before a Stop, with the addresses that will answer that the service is stopped.](images/stop-and-start-dialog.webp)

Stopping is queued work. The page says **Stopping** until no container of the service runs, then **Stopped**. While Docker stops the containers it also shows how long that has taken and the longest it can take, such as **Stopping, 11 of 30 s**. The longest wait is the app's stop time in Settings, once for every five containers. The number changes each time the page asks the server. If a backup is running, the Stop waits for it and the app keeps running meanwhile. If Docker cannot stop a container, the page says **Failed to stop** with the reason, and you can press **Retry stop**.

## While it is stopped

- Every domain of the service answers **503 "This service is stopped"**. Certificates are still renewed.
- A public port stays reserved. A web port answers the same 503; database and other raw ports refuse connections.
- Nothing starts it by itself: not a restart of Docker or of the server, not a webhook or push, a CI job, an automatic update, a scheduled job or a scheduled backup. A refused push is shown on the service's page. Scheduled database backups are recorded as skipped. ServerDock does not send an alert about backups that have become old: while a database is stopped, it gets no new backup and nothing reminds you.
- A Compose file, a template or another feature that deploys several services saves the settings and leaves this one stopped, and says so.
- Maintenance mode is kept and applies again after a Start.
- It sends no alerts that it is down. One notice says who stopped it, if alerts are set up.

## Start

Press **Start**. ServerDock starts the same containers and checks the health as after a deploy. If the check fails the page says **Failed to start**; the service stays wanted running. If the containers are gone, ServerDock deploys the live version again. On another server it does not: the page says **Failed to start** and asks you to use **Redeploy**; press it.

A **deploy**, redeploy or rollback by a person also starts a stopped service, and the question before it says so. If the deploy fails, the service stays stopped.

## Who may start

- What an **administrator** stopped, only an administrator starts, also by deploying. A member sees: "An administrator stopped this service; ask one to start it."
- What a member stopped, a member may start.
- Members cannot stop or start databases and poolers.
- An **API token** needs the write scope, and has to say `"start": true` to deploy a stopped service. A token without it is refused and nothing is queued.

## Not available

- After restoring a backup of ServerDock, a service that the backup says was stopped, but which runs, is left running. The page offers both **Start** (keep it running) and **Retry stop**.
- A static site that the backup says was stopped stays stopped after a restore, also if you had started it since. Press **Start**.
- A service that was never deployed, a preview, an app that was moved away, and a service while an unfinished deploy left two versions.
- A static site whose earlier Stop or Start failed can show that failure again when the proxy later refuses a change, although the site already answers as wanted. It ends with the next change the proxy takes.
- A Stop is refused while a data restore or a scheduled job or command of the service runs.
- On a server that is offline, or with an agent too old to know Stop, the buttons are refused and the state shows **Unknown**.

## Going back to an earlier ServerDock

ServerDock 0.2.1 and older do not open a database that knows about stopped services. To go back you need a backup you made before the upgrade (**Settings › Backups**, **Back up now**). When you restore it, services you stopped are started again.
