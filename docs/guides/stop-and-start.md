# Stop and start a service

Stop a service when you do not want it to run for a while, without deleting it. Its settings, data, deploy history and domains stay. Open it from **Projects** in the menu, then your project and your service.

**You need:** to be signed in, and a service that has been deployed. Only an administrator stops or starts a database or a pooler (the helper that shares a database's connections).

**It takes** a minute.

## Stop a service, step by step

### 1. Open your project

In the menu, press **Projects** (1). Then press the name on the card of your project (2), here **shop**.

![The page Your projects. Highlighted: 1, Projects in the menu; 2, the card of the project shop.](images/stop-and-start-1-open.webp)

### 2. Open your service

Press the name on the card of your service, here **web**.

![The canvas of the project shop with the card of web highlighted.](images/stop-and-start-2-service.webp)

### 3. Press Stop

The button is at the top of the service's page. Nothing stops yet: a question opens first.

![The top of the page of web with the button Stop highlighted.](images/stop-and-start-3-stop.webp)

### 4. Read the question and confirm

It names what will stop answering and which other services use this one. Press **Stop**.

![The question Stop shop/web, with the addresses that will answer that the service is stopped. The button Stop is highlighted.](images/stop-and-start-4-dialog.webp)

### 5. Wait until it says Stopped

Stopping is queued work: it runs in the background. The page says **Stopping** until no container of the service runs, then **Stopped**.

- While Docker stops the containers it also shows how long that has taken and the longest it can take, such as **Stopping, 4 of 30 s**. The longest wait is the app's **Stop grace (seconds)** in its settings, once for every five containers. The number changes each time the page asks the server.
- If a backup is running, the Stop waits for it and the app keeps running meanwhile.

![The page of web while it stops, with the line Stopping, 4 of 30 s highlighted.](images/stop-and-start-5-stopping.webp)

## Start it again

### 6. Press Start

The page says **This service is stopped** (1). Press **Start** (2). ServerDock starts the same containers and checks the health as after a deploy. The state is **Running** when the check passes.

![The page of a stopped service. Highlighted: 1, the line This service is stopped; 2, Start.](images/stop-and-start-6-stopped.webp)

If the containers are gone, ServerDock deploys the live version again. On another server it does not: the page says **Failed to start** and asks you to use **Redeploy**: press the **⋯** button at the top of the page, then **Redeploy**.

### 7. Or deploy it

A **Deploy**, **Redeploy** or rollback by a person also starts a stopped service, and the question before it says so. If the deploy fails, the service stays stopped.

![The question Redeploy shop/web, with the line It is stopped: this also starts it highlighted.](images/stop-and-start-7-redeploy.webp)

## If Stop or Start fails

1. If Docker cannot stop a container, the page says **Failed to stop** with the reason (1). The app still runs. Press **Retry stop** (2).

   ![The page of web. Highlighted: 1, the line Failed to stop with its reason; 2, Retry stop.](images/stop-and-start-8-stop-failed.webp)

2. If the health check does not pass after a Start, the page says **Failed to start**. The service stays wanted running. Read its [output](app-logs.md), then press **Start** to try again.

   ![The page of web with the line Failed to start and its reason highlighted.](images/stop-and-start-9-start-failed.webp)

## Other places to stop or start

1. On the service's **General** tab, scroll to the bottom. The card **Danger zone** has **Stop service** (or **Start**).

   ![The card Danger zone with the button Stop service highlighted.](images/stop-and-start-10-danger.webp)

2. The list of all services has it too. On **Projects**, press the **List** button beside the filters.

   ![The page Your projects with the List button highlighted.](images/stop-and-start-11-list.webp)

3. Press **Stop** or **Start** at the end of the service's row. The **⋯** menu of a card on a project's page has the same two entries.

   ![The list of services with the button Stop at the end of the row of web highlighted.](images/stop-and-start-12-row.webp)

## While it is stopped

- Every domain of the service answers **503 "This service is stopped"**. Certificates are still renewed.
- In most browsers that page reloads by itself, so visitors are back once you start the service: see [When an app is not available](when-an-app-is-not-available.md).
- A public port stays reserved. A web port answers the same 503; database and other raw ports refuse connections.
- Nothing starts it by itself: not a restart of Docker or of the server, not a webhook or push, a CI job, an automatic update, a scheduled job or a scheduled backup. A refused push is shown on the service's page. Scheduled database backups are recorded as skipped. ServerDock does not send an alert about backups that have become old: while a database is stopped, it gets no new backup and nothing reminds you.
- A Compose file, a template or another feature that deploys several services saves the settings and leaves this one stopped, and says so.
- Maintenance mode is kept and applies again after a Start.
- It sends no alerts that it is down. One notice says who stopped it, if alerts are set up.

## Who may start

- What an **administrator** stopped, only an administrator starts, also by deploying. A member sees: "An administrator stopped this service; ask one to start it."
- What a member stopped, a member may start.
- Members cannot stop or start databases and poolers.
- An **API token** needs the write scope, and has to say `"start": true` to deploy a stopped service. A token without it is refused and nothing is queued.

## Stopped and locked

To keep new versions away from a service that keeps running, or while it is stopped, [lock its deploys](deploy-lock.md). A locked service can still be restarted, stopped and started. Only if its containers are gone must the lock be lifted before **Start**, because it would have to deploy.

## Not available

- After restoring a backup of ServerDock, a service that the backup says was stopped, but which runs, is left running. The page offers both **Start** (keep it running) and **Retry stop**.
- A static site that the backup says was stopped stays stopped after a restore, also if you had started it since. Press **Start**.
- A service that was never deployed, a preview, an app that was moved away, and a service while an unfinished deploy left two versions cannot be stopped or started.
- A static site whose earlier Stop or Start failed can show that failure again when the proxy later refuses a change, although the site already answers as wanted. It ends with the next change the proxy takes.
- A Stop is refused while a data restore or a scheduled job or command of the service runs.
- On a server that is offline, or with an agent too old to know Stop, the buttons are refused and the state shows **Unknown**.

## Going back to an earlier ServerDock

ServerDock 0.2.1 and older do not open a database that knows about stopped services. To go back you need a backup you made before the upgrade (**Settings › Backups**, **Back up now**). When you restore it, services you stopped are started again.
