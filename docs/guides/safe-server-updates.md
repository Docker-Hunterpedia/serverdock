# Safely update the server

ServerDock runs your apps on a server you own. That server needs updates too. This guide shows how to install them without surprises, and what ServerDock tells you along the way.

## 1. What ServerDock does and does not do

ServerDock can run the updates for you: **Servers › This server › Updates** checks, installs and restarts the server from the panel. It needs a signed-in administrator, and a code from your authenticator for an install or a restart. Nothing runs until you ask.

- **Panel path (first choice).** Click **Check for updates**, read the list, then **Install N updates**. If a restart is needed, the page says so with a **Restart server** button. The panel shows the live output. After a restart it reconnects by itself and never says "done" until the server answers.

  ![The Updates tab with four waiting updates and the note that a restart is needed.](images/safe-server-updates-card.webp)

- **SSH path.** Use sections 2 to 5 below. This is also the way when the panel path is turned off (under **Settings** of the server, or with `sudo serverdock host-updates disable`), not set up (run `sudo serverdock upgrade`) or not available (containers, and distributions other than Debian and Ubuntu).
- **If the server does not come back** after a restart, use your provider's console.

ServerDock also tells you:

- what is pending (**System updates** on ShieldDock);
- when a restart is needed (**Restart needed**);
- whether your services came back after Docker or the server restarted.

A warning on ShieldDock, or under **Needs attention** on the Projects page, has a button: **Install updates** or **Restart server**. It opens the **Updates** tab of the server, where you confirm. When the panel cannot do it, the warning says why and shows the command instead.

## 2. Before you start

- Open the panel. Check that **Needs attention** on the Projects page is empty, or that you understand what is in it.
- Check that recent database backups exist (**Databases**) and that a state backup ran (**Settings › Backups**).
- Pick a quiet time. Your apps may be unreachable for a minute or two.

## 3. Update the packages

```
sudo apt update
apt list --upgradable
sudo apt upgrade
```

Read the list before you answer yes. Automatic security updates (`unattended-upgrades`) may already have installed some of them.

## 4. If Docker is in the list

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
- **ServerDock keeps running.** It is a system service, not a container, and its unit only wants Docker. The panel stays reachable.
  - ServerDock notices the restart, starts any service that did not come back by itself, records "Docker restarted" in Recent activity, and checks every service two minutes later. You get a quiet message when all came back, and a loud one naming any that did not.
  - Deploys started during the restart wait or fail honestly.
- Optional: to upgrade Docker separately, run `sudo apt-mark hold docker-ce docker-ce-cli containerd.io`, and later `sudo apt-mark unhold docker-ce docker-ce-cli containerd.io`. Do not leave it held: Docker's security fixes come through these packages.

Sources: Docker's live-restore and restart-policy docs, and the docker-ce and containerd.io packaging, as of 2026-12-11 (research note 07).

## 5. Check ServerDock

```
sudo serverdock status
```

It shows that the service is running, that the installed program is the running one, and a **Host** line: whether a restart is needed. Then look at the panel: **Needs attention** on the Projects page, and **Recent activity** under **Infrastructure › Monitoring**.

## 6. If "Restart needed" shows

Choose **Restart server** on the **Updates** tab of the server when server updates from the panel are on. Otherwise run `sudo reboot` (or use your provider's console). Your apps stop, usually for a minute or two. After the boot, Docker starts the containers that have a restart policy, ServerDock starts the rest, records "Server restarted", and checks every service two minutes later.

## 7. Confirm the services are healthy

- Read the restart check's message (in your notification channels, and under Settings › Notifications).
- Open **Services**: every service should be Running, never Unknown.
- Open the page of any service that is marked. Open its logs first, then use Restart or Roll back.

## 8. Troubleshooting

- **"An update was interrupted".** Some packages are half installed. Choose **Repair update**, or run `sudo dpkg --configure -a` on the server.
- **"Restart needed" says "Not checked on this system".** ServerDock runs in a container, the system is not Ubuntu or Debian, or the restart flag cannot be read. Check yourself with `ls /run/reboot-required`.
- **Docker restarts are not detected** (snap or rootless Docker). ServerDock still sees the connection drop and says "Docker connection lost and restored".
