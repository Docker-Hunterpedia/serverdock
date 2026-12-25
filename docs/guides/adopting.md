# Adopting an app that already runs

ServerDock can take over containers that already run on this server: it stops them, copies their data into new volumes and makes a project of them. The old containers and their data are kept, so you can go back.

This version has no screen for it yet. The actions are `adopt.plan`, `adopt.start`, `adopt.go_back` and `adopt.close`; only a signed-in admin can run them.

## Before you start

- Run `adopt.plan`. It changes nothing and lists what would be taken over, what is refused and why, and what you have to confirm.
- The app is down from the first stop until the new one runs.
- Published ports are not carried over: nobody outside reaches the new app until you add a domain or a public port.
- A single mounted file that the app runs (its entrypoint, its command or its health check) is refused, because ServerDock mounts files that cannot be run: put the script into the image, or start it through its interpreter, like `["sh", "/entrypoint.sh"]`.
- A single mounted file inside another mounted folder or volume is refused: put the file into that folder or volume itself, remove the file's mount, and check again.
- No adopted app mounts a folder of the server: a folder is copied into a new volume. So the variables come over as they are, confirmed with your fresh code at the start. If you mount a folder into such an app later, its variables that can run code (such as `PATH` or `NODE_OPTIONS`) are a signed-in admin's to change, as for every app.

- Programs on this server that write into the old folders, such as cron jobs or rsync and deploy scripts, keep writing there, and the new app never sees it. Point them elsewhere.

## Passwords in commands

ServerDock keeps a command readable, as for every app: everybody who can read this app sees it, AI clients included. If one of these arguments is a password, move it into a variable. Parts that look like a secret must be moved; any other argument can be moved too.

## Afterwards

- **Go back** (`adopt.go_back`) stops the new app and starts the old containers again. They continue with their data as it was when they were stopped. What was written since then stays in the new volumes. ServerDock removes a new volume only when nothing can be in it alone: every old container is there and running again, no new app was ever started, and the record was not brought back by a state restore. Otherwise it keeps the volumes and names them; delete them when you no longer need their data. A container that was removed or made again is not started, and you are told which.
- **Finish** (`adopt.close`) ends the record and deletes nothing. Removing the old containers is up to you.
- If ServerDock is stopped during an adoption and does not start again, nobody starts the old app by itself: use the commands below.
- An adoption that needs attention raises one alert, and `adopt.list` says where it stands.
- If an adoption needs attention, the commands that start the old app by hand are in `adoptions/` in ServerDock's data directory. `serverdock state restore` prints them too.

## Before you go back to an older ServerDock

An older version does not know about adoptions, and restoring its copy of the database removes the containers of an adopted app as unknown ones while the old containers stay stopped. So go back first on open adoptions; for finished ones back up the volumes first.
