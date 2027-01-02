# Use ServerDock from a terminal or a CI job

`serverdock app` works on your apps from any Linux computer (amd64 or arm64): deploy, roll back, read logs, run a command. A CI job (a script that runs by itself after a change, for example in GitHub Actions) can use it too. There is no macOS or Windows build yet. It is the same binary as the server and talks to the dashboard's API with an API token ([plan 0038](../plans/0038-operator-tools.md)). It needs no access to the server itself.

**You need:** the `serverdock` program on a Linux computer, and an account in the dashboard.

**It takes** five minutes.

## Sign in, step by step

An API token is a long password made for a program. You make it in the dashboard and give it to `serverdock app` once.

### 1. Open API tokens

In the menu, press the heading **Settings** (1), then the card **API tokens** (2).

![The Settings page. Highlighted: 1, the heading Settings in the menu; 2, the card API tokens.](images/cli-1-settings.webp)

### 2. Start a new token

Press **Create a token…**.

![The API tokens page with the button Create a token highlighted.](images/cli-2-create.webp)

### 3. Fill in the form

Type a **Name** that says what the token is for (1). Choose the **Access** (2) and how long it lasts under **Expires**; pick a short time. Press **Create token…** (3).

| Access | What the token can do with `serverdock app` |
|---|---|
| **Read** | Lists apps. |
| **Write** | Also deploys and reads logs. |
| **Admin** | Also runs commands. Only an administrator can make one. |

![The form Create a token. Highlighted: 1, Name; 2, the access Write; 3, Create token.](images/cli-3-form.webp)

### 4. Copy the token

The token is shown only once. Press **Copy token** (1), keep it somewhere safe until you have signed in, then press **I have copied it** (2).

![The new token with an example value. Highlighted: 1, Copy token; 2, I have copied it.](images/cli-4-token.webp)

### 5. Sign in from your computer

Run this, with your dashboard's address. The token is asked for; it is never an argument, so it does not land in your shell's history.

```sh
serverdock app login https://panel.example.com
```

Paste the token at `API token:` and press Enter. What you paste is not shown. Then you see:

```text
Signed in to https://panel.example.com. The token is in /home/you/.config/serverdock/cli.json, for you only.
```

The token is kept in `~/.config/serverdock/cli.json`, readable by you alone. `serverdock app logout` deletes it from this computer; it still works until you revoke it in the dashboard.

### 6. Try it

```sh
serverdock app list
```

You see your apps.

## A dashboard without a domain

It has its own certificate, which your computer does not know. The sign-in shows its fingerprint. Compare it with the one on the server and type `yes` only if they are the same:

```sh
sudo journalctl -u serverdock | grep 'panel certificate'
```

From then on only that certificate is accepted. There is no switch that skips the check.

## In a CI job

Give the token on standard input and, if the dashboard has its own certificate, the fingerprint:

```sh
printf '%s\n' "$SERVERDOCK_TOKEN" | serverdock app login https://203.0.113.7 --fingerprint AB:CD:...
```

## Revoke a token

Do this when a computer is lost or a token is no longer needed.

1. Open **API tokens**. Press **Revoke** next to the token.

   ![The list of API tokens with the button Revoke highlighted.](images/cli-8-revoke.webp)

2. Confirm with **Revoke token**. Anything using it stops working at once. This cannot be undone.

   ![The window Revoke this token, with its button highlighted.](images/cli-9-confirm.webp)

## Commands

| Command | What it does |
|---|---|
| `list`, `info shop/web` | The apps, or one |
| `deploy shop/web [--image nginx:1.29]` | Deploys and waits until the new version is live. An app from git is built first (`--commit SHA` for one commit) |
| `redeploy shop/web`, `rollback shop/web --to 12` | The live version again, or an earlier one |
| `restart shop/web` | Restarts the container, with a short outage |
| `previews shop`, `previews shop rebuild 12` | The [previews](previews.md) of a project's pull requests; builds one again |
| `logs shop/web [--tail 200] [--grep error]` | The newest output |
| `run shop/web -- npm run migrate` | Runs a command once, in its own copy of the live version |
| `jobs shop/web` | The scheduled jobs |
| `promote shop-staging/web [--to shop/web]` | Runs on another app what this one runs, by default the one in production |
| `envs shop` | A project's environments, side by side |
| `adopt list`, `adopt status PROJECT` | Apps taken over from containers that already ran (admin token) |
| `call deploys.list '{"service":"shop/web"}'` | Any action of the [API](../api/openapi.json) that the token may run; `-` reads the input from standard input |

`--json` prints the dashboard's answer as JSON. `--no-wait` returns as soon as a deploy is queued.

**A stopped app** (see [Stop and start](stop-and-start.md)) is not deployed by `deploy`, `redeploy`, `rollback`, `promote` or `up` unless you add `--start`, which starts it too:

```sh
serverdock app deploy shop/web --start
```

An app that an administrator stopped needs an admin token. A token that may only upload to one app cannot start it.

**A locked app** (see [Lock deploys](deploy-lock.md)) refuses `deploy`, `redeploy`, `rollback` without an administrator, `promote` to it and `up`, with exit code 1. The message says who locked it, since when and why; in a CI job (where `CI` is set) it leaves out the name and the reason. A lock is set and lifted in the dashboard only.

## Run a command

`run` waits for the end, prints what the command wrote (the last 32 KiB, with the app's saved secrets removed) and ends with the command's own exit code:

| Exit code | Meaning |
|---|---|
| the command's own | It ran and ended |
| 124 | It took longer than `--timeout` (default `1h`) and was stopped |
| 125 | ServerDock could not run it, or its end is not known; the message says which |
| 130 | It was stopped |

- There is no shell and no terminal. For `&&`, `|` or `$NAME` use `-- /bin/sh -c 'your line'`.
- An app that uses folders of the server (a bind mount) refuses `run`: such a command needs a signed-in administrator, so run it on the app's page, under **Jobs**: type it in **Command to run** and press **Run command**.

  ![The card Run a command once with the button Run command highlighted.](images/cli-6-jobs.webp)

- On such an app, a variable that can run code (`PATH`, `LD_PRELOAD`, `NODE_OPTIONS` and the like, or one a command uses as `$(NAME)`) cannot be added or changed with a token, also not with `serverdock app call services.env_set` in a CI job, nor by rolling back to a version with another value. A person has to do it in the dashboard.
- Ctrl-C stops the command. A second Ctrl-C leaves it running and says so. If your connection drops, it goes on.
- Revoking a token does not stop a command it started: stop that one on the service's page, under **Jobs**.
- One command at a time per app, and two on the whole installation. Another one is refused, not queued.
- The audit log keeps the program's name and the number of arguments, not the arguments.

The other commands end with 0 only when the work is done: `deploy` when the new version is live.

## Send a folder from your computer (`serverdock up`)

`serverdock up` sends a folder to an app, builds it on the server and deploys it. It needs no git repository and no registry. The folder needs a Dockerfile. It is built with the builder's own Dockerfile frontend: a `# syntax=` line in it is not followed, and `up` says so. Its `ADD` cannot take a Git repository (`git@…`, or a URL ending in `.git`): put those files in the folder, or build the app from Git.

```sh
serverdock up --service shop/web
```

It first shows what goes and what stays, and asks before it sends. The app is remembered for the folder on your computer, never in the folder.

| Flag | What it does |
|---|---|
| `--service shop/web` | The app. Asked for the first time if you leave it out |
| `--create`, `--port 3000` | Makes the app first. Needs an admin token |
| `--yes` | Does not ask; needs `--service` |
| `--start` | If the app is stopped, starts it with this version (not with an upload-only token) |
| `--dry-run` | Lists what would be sent and left out, and sends nothing. Signed in and with a known app, it uses that app's settings; otherwise it says that it assumed `./Dockerfile` |
| `--include-env`, `--include PATH` | Sends a file that was left out because it may hold a secret |

**Which folder to give:** for an app with no git repository, the folder that holds the Dockerfile. For an app that is built from git, the **root of the repository**, as a git build sees it: the app's Dockerfile and context folder settings apply. With a context folder set, only that folder is sent (and `serverdock.toml`, where it is read), and its own `.dockerignore` counts.

**Left behind:** what `.dockerignore` names (or `<Dockerfile>.dockerignore`), `.git`, `.env` files, private keys and password files. **`.gitignore` is not read:** without a `.dockerignore`, everything git ignores is sent too, except names that look secret. A link that leads out of the folder stops the command. The limits are 100 MB to send, 512 MB of files and 50,000 entries.

**Who may:** an administrator's admin token, or a token that may only upload to one app. Make the latter in **Settings › API tokens**: choose **Write** and fill in **Only upload to one app** as `project/name`. It can send to that app and read its builds and deploys, and nothing else in the dashboard, so it is the one to give a CI job. But what it sends **runs as the app**: whoever holds the token can read the app's variables and secrets, its volumes and the databases it uses.

![The form Create a token with the field Only upload to one app highlighted.](images/cli-5-upload.webp)

It does not work for databases, static sites, Compose projects, or apps on another server. On an app that builds from git, the next push replaces what you sent.

**`serverdock.toml`** in the folder is read by the build and changes the app's settings, as it does for a git build. An app that is built from git reads it only when that is switched on for it.

**Deploying again:** an app made with `--create` has no image to pull. **Deploy** and `serverdock app deploy` run the image of the newest upload that built, and **Redeploy** and rollback work as for any app. When that image has been removed, run `serverdock up` again. The same after [restoring ServerDock on another machine](restore-from-s3.md): the backup holds no images, so send each such app again from its folder.

**Stopping and exit codes:** Ctrl-C while the folder is being sent stops it, and nothing is built. After that the build and the deploy are queued on the server and **Ctrl-C does not stop them**; it only stops the waiting. To stop a build, use **Cancel build** under the app's **Deploys > Builds**: press the build in the list first. The command ends with 0 when the new version is live, 1 when it is not or when that is not known (the last line says which), 2 when it was called wrongly, and 130 after Ctrl-C.

![A running build with the button Cancel build highlighted.](images/cli-7-cancel.webp)

## If something goes wrong

| What you see | What to do |
|---|---|
| `that is not an API token: it starts with sd_` | Copy the whole token. It starts with `sd_`. |
| `not signed in: the certificate was not accepted` | Compare the fingerprint with the server's, then sign in again and type `yes`. |
| `--commit is for an app that is built from git` | Leave out `--commit`, or use `--image` for an app that runs an image. |
| A stopped app is not deployed | Add `--start`. |
