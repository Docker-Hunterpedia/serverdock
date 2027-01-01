# Adopting an app that already runs

ServerDock can take over containers that already run on this server: it stops them, copies their data into new volumes and makes a project of them. The old containers and their data are kept, so you can go back. You find it under **Docker**, then **Adopt running containers**.

A container is a running app in Docker. A volume is the place where it keeps data. A Compose stack is a group of containers that were started together.

**You need:** to be a signed-in administrator (only one can check, adopt, go back and finish; an API token cannot), and disk room for a second copy of the data plus 1 GB.

**It takes** about 10 minutes, plus the time to copy the data.

## Before you start

- Check first. It changes nothing.
- The data is copied, so it exists twice until you delete the old containers and their volumes and folders: the disk needs room for the copy and 1 GB more that stays free. The size of a mounted folder is not known in advance, so check that yourself.
- The app is down from the first stop until the new one runs.
- Published ports are not carried over: nobody outside reaches the new app until you add a domain or a public port.
- A single mounted file that the app runs (its entrypoint, its command or its health check) is refused, because ServerDock mounts files that cannot be run: put the script into the image, or start it through its interpreter, like `["sh", "/entrypoint.sh"]`.
- A single mounted file inside another mounted folder or volume is refused: put the file into that folder or volume itself, remove the file's mount, and check again.
- No adopted app mounts a folder of the server: a folder is copied into a new volume. So the variables come over as they are, confirmed by you at the start. If you mount a folder into such an app later, its variables that can run code (such as `PATH` or `NODE_OPTIONS`) are a signed-in admin's to change, as for every app.
- Programs on this server that write into the old folders, such as cron jobs or rsync and deploy scripts, keep writing there, and the new app never sees it. Point them elsewhere.

## Adopt an app, step by step

### 1. Open the adopt page

In the menu, press **Docker** (1), then **Adopt running containers** (2).

![The Docker page. Highlighted: 1, Docker in the menu; 2, Adopt running containers.](images/adopting-1-docker.webp)

### 2. Choose what to take over

Under **What runs here**, tick the app or the Compose project (1). **New project's name** may stay empty for now. **Longest time the app may be down** (2) is 30 minutes; you can set 1 to 360. Press **Check what would happen** (3). Nothing is changed.

![The card What runs here. Highlighted: 1, the tick beside the Compose project analytics; 2, the field for the longest downtime; 3, Check what would happen.](images/adopting-2-choose.webp)

### 3. Read how long it will be down

The page says **What adopting ... would do**. The line in bold says how long the app may be down and how much data is copied. If the page says **It cannot be adopted as it is**, read **What blocks it**, deal with it or tick **Leave ... alone**, and press **Check again**.

![The top of the result. Highlighted: the line that says how long the app is down.](images/adopting-3-plan.webp)

### 4. Look at the data that is copied

Each container has its own part. **Data that is copied** lists every volume and folder and the new volume it goes into. Variables are stored as secrets.

![The part for the container analytics. Highlighted: the volume that is copied into a new volume.](images/adopting-4-copied.webp)

### 5. Answer what the page asks

- For a hidden part of a command, type a variable name (1), such as `API_TOKEN`. The text then lives in a variable and not in the command.
- Tick that the command holds no secret (2). ServerDock keeps a command readable: everybody who can read this app sees it, AI clients included. If an argument is a password, move it into a variable. Parts that look like a secret must be moved; any other argument can be moved too.
- Tick each line about something the new container will not have (3).
- A variable under 8 characters is too short to be a secret: choose to store it in plain text or to leave it out.
- If a port of the app will get a domain, choose it under **Port of ... that a domain will reach**.

![The questions of the container. Highlighted: 1, the variable for the hidden text; 2, the tick that the command holds no secret; 3, the tick about a lost protection.](images/adopting-5-answers.webp)

### 6. Press Adopt

Read **What stays behind** and **The old app by hand**: these commands start the old containers again without ServerDock. Then press **Adopt ...**.

![The end of the result. Highlighted: Adopt analytics.](images/adopting-6-adopt.webp)

### 7. Type the name and confirm

Type the new project's name (1) and press **Stop the old app and adopt** (2). The app goes down now. If something changed on the server since the check, ServerDock says so: press **Check again**.

![The window Adopt analytics. Highlighted: 1, the field with the project name; 2, Stop the old app and adopt.](images/adopting-7-confirm.webp)

### 8. Wait

The next page says how far it is. You can leave it and come back from **Docker**, then **Adopt running containers**. If the new app does not run within the time you set, ServerDock goes back by itself.

![The page Adoption of analytics. Highlighted: Copying the data, 0 of 1 done.](images/adopting-8-progress.webp)

### 9. Check the new app

The page says **The new app runs; the old containers are stopped and kept**. Nobody outside reaches it yet. Use **Add a domain** or **Public port** beside the app, open the app and check your data. Then choose: **Go back to the old app** (1) or **Finish** (2).

![The adoption is done. Highlighted: 1, Go back to the old app; 2, Finish.](images/adopting-9-done.webp)

From a computer, `serverdock app adopt list` and `serverdock app adopt status PROJECT` show the same states.

## Go back to the old app

1. On the adoption's page, press **Go back to the old app…**.
2. Type the project's name and press **Go back**.

   ![The window Go back to the old app of analytics. Highlighted: Go back.](images/adopting-go-back.webp)

Going back stops the new app and starts the old containers again. They continue with their data as it was when they were stopped. What was written since then stays in the new volumes. ServerDock removes a new volume only when nothing can be in it alone: every old container is there and running again, no new app was ever started, and the record was not brought back by a state restore. Otherwise it keeps the volumes and names them; delete them when you no longer need their data. A container that was removed or made again is not started, and you are told which. The warning about it ends when you close the case on the adoption's page (**I have dealt with it…**), or when the same app is adopted later or is fully back.

## Finish

1. Press **Finish…**, type the project's name and press **Finish**.

   ![The window Finish the adoption of analytics. Highlighted: Finish.](images/adopting-finish.webp)

**Finish** ends the record and deletes nothing. You cannot go back from there afterwards. Removing the old containers is up to you.

## If something goes wrong

| What you see | What to do |
|---|---|
| **It cannot be adopted as it is** | Read **What blocks it**. Nothing was changed. |
| **Something changed since this check** | Press **Check again**. |
| **Waits for you: the old app may be stopped** | Choose **Go back to the old app** or **Keep the new apps**. The page names the file with the commands that start the old app by hand. |
| ServerDock was stopped during an adoption and does not start again | Nobody starts the old app by itself: use the commands below. |

If an adoption needs attention, the commands that start the old app by hand are in `adoptions/` in ServerDock's data directory. `serverdock state restore` prints them too. An adoption that needs attention raises one alert, and its page says where it stands.

## Before you go back to an older ServerDock

An older version does not know about adoptions, and restoring its copy of the database removes the containers of an adopted app as unknown ones while the old containers stay stopped. So go back first on open adoptions; for finished ones back up the volumes first.
