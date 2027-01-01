# Safely update the server

ServerDock runs your apps on a server you own. That server needs updates of Linux too. This guide shows how to install them without surprises under **Servers › This server › Updates**, and what ServerDock tells you along the way.

**You need:** to be signed in as an administrator, the code of your authenticator app for an install or a restart, and Debian or Ubuntu. Without the dashboard path, SSH access (a text login) to the server.

**It takes** 10 to 20 minutes, depending on the updates. Pick a quiet time: your apps may be unreachable for a minute or two.

Nothing is installed or restarted until you ask. (Automatic security updates are a separate setting, see [Manage your server](your-server.md).) If the server does not come back after a restart, use your provider's console.

## Update from the dashboard, step by step

This is the first choice.

### 1. See that something is waiting

ServerDock tells you what is pending (**System updates** on **ShieldDock**), when a restart is needed (**Restart needed**), and whether your services came back after Docker or the server restarted. On the **Projects** page (1), a line under **Needs attention** has the button **Install updates** (2) or **Restart server**. It opens the **Updates** tab of the server, where you confirm. When the dashboard cannot do it, the warning says why and shows the command instead.

![The page Your projects. Highlighted: 1, Projects in the menu; 2, Install updates.](images/safe-server-updates-1-warning.webp)

### 2. Before you start

Check that **Needs attention** on the Projects page is empty, or that you understand what is in it. Check that recent database backups exist (**Databases**) and that a state backup ran (**Settings › Backups**). To make one now, press **Back up now**.

![The Backups page with the button Back up now highlighted.](images/safe-server-updates-2-backup.webp)

### 3. Open the Updates tab

In the menu, press **Servers** (1), then **This server**, then the tab **Updates** (2).

![The page of this server. Highlighted: 1, Servers in the menu; 2, the tab Updates.](images/safe-server-updates-3-open.webp)

### 4. Check for updates

Press **Check for updates** and wait. The card shows how many there are, how many are security fixes, and the time of the last check. A check older than 24 hours has to be done again before you can install.

![The card Waiting updates with the button Check for updates highlighted.](images/safe-server-updates-4-check.webp)

### 5. Read the list, then install

Read the list: each package with the version you have and the new one. Is Docker in it? Then read [If Docker is in the list](#if-docker-is-in-the-list) first. Press **Install 4 updates** (the number is yours).

![The list of waiting updates with the button Install 4 updates highlighted.](images/safe-server-updates-5-install.webp)

### 6. Confirm

The window says what happens. The package lists are refreshed first: if the list changed, nothing is installed and you see the new list. Configuration files you edited are kept, and nothing is removed. ServerDock may ask for your 6-digit code.

![The window Install 4 updates, with its button highlighted.](images/safe-server-updates-6-confirm.webp)

### 7. Watch the output

The card **Latest run** shows what the server does, as **Update output**. **Copy output** copies it. The page never says done before the run has ended.

![The card Latest run with the live update output highlighted.](images/safe-server-updates-7-running.webp)

### 8. Restart if it says so

If a restart is needed, the page says **Restart needed** and shows **Restart server**. Press it. (When updates from the dashboard are on you can also use the **Server** menu. Otherwise run `sudo reboot`, or use your provider's console.)

![The notice Restart needed with the button Restart server highlighted.](images/safe-server-updates-8-restart-needed.webp)

### 9. Confirm the restart

Every app stops for 1 to 3 minutes, then starts again. No file, volume or database is changed. Press **Restart** with your server's name.

![The window Restart demo-server, with its button highlighted.](images/safe-server-updates-9-restart-confirm.webp)

### 10. Wait for it to come back

The page says **Restarting** and reconnects by itself. It never says "done" until the server answers. After 10 minutes without an answer it tells you to use your provider's console.

![The page with the notice Restarting demo-server highlighted.](images/safe-server-updates-10-restarting.webp)

After the start, Docker starts the containers that have a restart policy (a rule that says whether a container starts again by itself), ServerDock starts the rest, records "Server restarted", and checks every service two minutes later.

### 11. Read what happened

Open **Monitoring** in the menu and look at **Recent activity**. Read the message of the restart check too: it goes to your notification channels, set under **Settings › Notifications**.

![The card Recent activity on the Monitoring page.](images/safe-server-updates-11-activity.webp)

### 12. Check that your services run

Open **Projects** (1). Every service should be **Running**, never **Unknown**. The filter **Needs attention** (2) shows the projects with a problem. Open the page of any service that is marked: read its logs first, then use **Restart** or roll back.

![The page Your projects. Highlighted: 1, Projects in the menu; 2, the filter Needs attention.](images/safe-server-updates-12-services.webp)

## If an update was interrupted

Some packages are half installed. The page says **An update was interrupted**. Press **Repair update**, or run `sudo dpkg --configure -a` on the server.

![The notice An update was interrupted with the button Repair update highlighted.](images/safe-server-updates-13-interrupted.webp)

## If updates from the dashboard are off

The dashboard path can be turned off under **Settings** of the server, or with `sudo serverdock host-updates disable`.

1. Where the dashboard may turn it on again, the tab **Updates** shows **Turn on system updates**. Press it.

   ![The card Waiting updates with the button Turn on system updates highlighted.](images/safe-server-updates-14-turn-on.webp)

2. If it was turned off on the server, run `sudo serverdock host-updates enable` there. If it was not set up, run `sudo serverdock upgrade`.
3. It is not available in containers, and on distributions other than Debian and Ubuntu. Use SSH, below.

## Update over SSH

### Update the packages

```sh
sudo apt update
apt list --upgradable
sudo apt upgrade
```

Read the list before you answer yes. Automatic security updates (`unattended-upgrades`) may already have installed some of them.

### Check ServerDock

```sh
sudo serverdock status
```

It shows that the service is running, that the installed program is the running one, and a **Host** line: `Host:      no restart needed`, or `restart needed` with what asked for it. Then do steps 8 to 12 above. Without the dashboard path, restart with `sudo reboot`.

## If Docker is in the list

Look for `docker-ce` and `containerd.io`.

- **Upgrading `docker-ce` restarts the Docker daemon once and stops every container.** Your apps are unreachable until their containers start again. Expect tens of seconds.
- **What comes back by itself depends on the restart policy.**
  - `always` and `unless-stopped`: the container starts again when Docker is back. (`unless-stopped` stays down only if you stopped it by hand before the upgrade.)
  - `on-failure` and `no`: the container **stays down**.
- **ServerDock's services use `unless-stopped`.** ServerDock sets it on every container it creates for a service, its policy check refuses anything else, and a Compose file may say only `unless-stopped` or `always`. So your services come back, and ServerDock also starts any of them that did not.
  - The only ServerDock container with policy `no` is the temporary BuildKit builder. It stays down until the next git build starts it again. That is expected.
  - Containers that ServerDock did not create keep their own policies.
- **`live-restore`** (in `/etc/docker/daemon.json`) keeps containers running across a daemon restart **only between patch releases** (for example 28.3.1 to 28.3.3). Across a minor or major upgrade, plan for every container to stop.
- **Upgrading `containerd.io` restarts containerd.** Running containers are expected to keep running, but that is not guaranteed. When both packages upgrade together, as in a normal `apt upgrade`, the Docker restart above is what you will see.
- **ServerDock keeps running.** It is a system service, not a container, and its unit only wants Docker. The dashboard stays reachable.
  - ServerDock notices the restart, starts any service that did not come back by itself, records "Docker restarted" in Recent activity, and checks every service two minutes later. You get a quiet message when all came back, and a loud one naming any that did not.
  - Deploys started during the restart wait or fail honestly.
- Optional: to upgrade Docker separately, run `sudo apt-mark hold docker-ce docker-ce-cli containerd.io`, and later `sudo apt-mark unhold docker-ce docker-ce-cli containerd.io`. Do not leave it held: Docker's security fixes come through these packages.

Sources: Docker's live-restore and restart-policy docs, and the docker-ce and containerd.io packaging, as of 2026-12-11 (research note 07).

## If something goes wrong

| What you see | What to do |
|---|---|
| **An update was interrupted** | Press **Repair update**, or run `sudo dpkg --configure -a`. |
| **Restart needed** says **Not checked on this system** | ServerDock runs in a container, the system is not Ubuntu or Debian, or the restart flag cannot be read. Check yourself with `ls /run/reboot-required`. |
| **The list changed** after **Install** | Nothing was installed. Read the new list and install again. |
| The server does not come back | Use your provider's console. |
| Docker restarts are not detected (snap or rootless Docker) | ServerDock still sees the connection drop and says "Docker connection lost and restored". |
