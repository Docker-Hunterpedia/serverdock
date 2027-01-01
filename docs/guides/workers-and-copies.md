# Workers and several copies of an app

By default an app runs in one container. You can make it run more of them, on the service's page under **Resources and copies**:

- **Copies:** more containers of the same app. They share the visitors. If one stops, new visitors go to the others; requests it was answering are lost. Up to 10.
- **Workers:** other programs from the same image that run beside the app, for example to work through a queue. A worker has its own command and limits, and gets no visitors. Up to 5, each with up to 10 copies.

All copies run on the same server. They help when one container stops or is restarted, not when the server fails. Changes are saved at once and used from the next deploy.

**You need:** an administrator, or an API token of admin scope, and an app that is not a database (databases always run one).

**It takes** about 5 minutes, plus the deploy.

## Before you add copies

- **Files.** With a volume it can write to, the app can have one copy only, and each worker one copy. **The app and its workers still share that volume, and all of them can write to it.** ServerDock does not keep them apart: make sure that they never change the same files. If you need more copies, keep uploads and sessions in a database or an object store.
- **Memory.** Each container has its own limit. During a blue-green deploy the old and the new version run side by side, so everything counts twice for a moment. ServerDock warns when the limits add up to more than the server has. Containers without a limit are not counted.
- **Work that must happen once.** Every copy runs the same code, so a timer inside your app runs in each. Use a scheduled job of ServerDock instead.
- **A worker that must never run twice** needs the stop-first strategy: with blue-green, the old and the new one overlap.

A service can have 20 containers at most, a project 80 and a server 150.

## Add copies and a worker, step by step

### 1. Open your app

In the menu, press **Projects**, then your project, then the card of the app. The picture shows the **Grid** tab of the project **shop**: press the card **web** (highlighted). On the **Canvas** tab, press the card too.

![The project shop with its services. Highlighted: the card of the app web.](images/workers-and-copies-1-open.webp)

### 2. Go to Resources and copies

On the app's page, press **Resources and copies** in the list at the right side. The page scrolls to that part.

![The page of the app web. Highlighted: the link Resources and copies.](images/workers-and-copies-2-part.webp)

### 3. Find the Copies and workers card

It is under **Resources**. **Copies of the app (web)** (1) says how many containers run the app, and **Add a worker** (2) adds another program.

![The card Copies and workers. Highlighted: 1, Copies of the app; 2, Add a worker.](images/workers-and-copies-3-copies.webp)

### 4. Write the number of copies and describe the worker

Write a number from 1 to 10 in **Copies of the app (web)**. For a worker, press **Add a worker** and fill in:

- **Name** (1): 1 to 20 lowercase letters, digits and `-`, starting with a letter. `web` is the app itself and cannot be used.
- **Command** (2): what the worker runs, such as `npm run queue`.
- **Copies**: 1 to 10.
- **Memory limit (MB)** and **CPU limit (CPUs)**: empty means no limit.

![The form of Worker 1 named queue. Highlighted: 1, Name; 2, Command.](images/workers-and-copies-4-worker.webp)

If the app uses a folder of the server (a bind mount), a new or changed worker command needs a signed-in administrator, like the start command.

### 5. Save

Press **Save copies and workers**. Nothing changes in what runs yet.

![The card with two copies and a worker. Highlighted: the button Save copies and workers.](images/workers-and-copies-5-save.webp)

### 6. Deploy

The card says the change is saved for the next deploy. Press **Redeploy now** to use it now. If the app has never been deployed, the first deploy uses it.

![The card after saving, with the button Redeploy now highlighted.](images/workers-and-copies-6-redeploy.webp)

### 7. Check what runs

On the app's page, the card **Containers** has one row for each container, such as `web.2` or `queue.1`, with its state, how long it is up, restarts and, when it does not run, its last exit code. The line at the top (highlighted) counts them. **2 of 3 running** means that one is down.

![The card Containers with three containers. Highlighted: the line 3 of 3 running.](images/workers-and-copies-7-containers.webp)

### 8. Read the logs of one container

Open the **Logs** tab. In **Container to read** (highlighted), choose the container. The log search has **Container to search**.

![The Logs tab with the list Container to read highlighted.](images/workers-and-copies-8-logs.webp)

## Remove a worker or copies

1. In **Resources and copies**, press **Remove worker** under the worker (highlighted). To have fewer copies, write a smaller number.
2. Press **Save copies and workers**.
3. Redeploy. The removed containers run until then.

![The form of a worker with the button Remove worker highlighted.](images/workers-and-copies-9-remove.webp)

## Deploys, restarts and rollbacks

- A deploy goes live only when **all** containers pass their checks. A worker passes when it keeps running.
- **Restart** takes one container at a time. With two or more running copies, the others take new visitors meanwhile. Requests that last longer than the drain time (10 seconds unless you changed it), such as large downloads and WebSockets, are cut. Use an HTTP or TCP health check: with "running" only, a copy gets visitors before your app is ready. Another app that calls this one directly by its service name can still reach a copy that is restarting.
- **A rollback** uses the old image with **today's** copies and workers. If the old image does not know a worker's command, remove that worker first.
- **A copy that runs but does not answer keeps getting visitors:** ServerDock notices containers that stopped, not ones that hang. Restart the app then.

## If something goes wrong

| What you see | What to do |
|---|---|
| **Nothing was saved.** and a list of fields | Fix each field in the list and save again. |
| **This app has a volume it writes to, so the app and each worker can have 1 copy only.** | Keep one copy, or move the files out of the volume. |
| A warning that the memory limits add up to more than the server has | Lower the limits or the number of copies. A stop-first deploy needs the memory only once. |
| Fewer containers running than set up | Open **Logs** and choose the container that is down. |
