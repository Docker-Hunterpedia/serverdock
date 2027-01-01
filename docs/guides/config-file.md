# serverdock.toml

A file in your repository that says how the app runs. It is read at each build of that version; redeploy, rollback and promotion use the file of the version they run. You switch it on or off on the app's page, under **Source and updates**.

**You need:** an app that is built from a git repository, on a branch.

**It takes** about 5 minutes.

## Use it, step by step

### 1. Add the file to your repository

Save this as `serverdock.toml` in the folder that ServerDock builds (the context folder). Keep only the lines you need:

```toml
version = 1

[app]
port     = 3000
command  = ["node", "server.js"]
memory   = "512MB"

[health]
path    = "/healthz"
timeout = "60s"

[deploy]
before = { command = ["node", "migrate.js"], timeout = "5m" }

[env]
LOG_LEVEL = "info"

[build]
args    = { NODE_ENV = "production" }
secrets = ["NPM_TOKEN"]     # names of the app's secret variables, never values

[require]
env = ["DATABASE_URL"]
```

### 2. Commit and push

A new Git source reads the file. The form that creates an app from a repository says so, and so does the form that switches an app to git.

![The form for an app from a git repository. Highlighted: the note that ServerDock reads serverdock.toml.](images/config-file-1-source.webp)

### 3. Check the switch

Open the app's page and go to the card **Config file (serverdock.toml)**. **Read the file at each build** (1) is on for a new Git source. If the file is not at the default place, type its **File path in the repository** (2) and press **Save config file** (3). It is used by the next build.

![The card Config file of an app. Highlighted: 1, the switch; 2, File path in the repository; 3, Save config file.](images/config-file-2-switch.webp)

Whoever can push to the branch can change the settings the file names. An administrator switches it off, or gives another path, on this card. A file switched off stays off for a Git source.

### 4. See what it set

After the next build, the card lists what the live version took from the file. **Show the file** shows the text.

![The settings the live version took from the file. Highlighted: the list of settings.](images/config-file-3-live.webp)

## Who wins

- A setting the file names wins over the one saved in the panel.
- Memory, CPUs, copies and the time limits (`health.timeout`, `deploy.before`, `deploy.after`): the smaller of the two is used. Without a command in the panel, a command of the file has at most 600 seconds.
- A variable saved in the panel wins over `[env]`.
- A process must already be on the Processes card.
- On a static site built from a folder of the repository, the build publishes the folder `static.dir` names.

A later ServerDock never reads `version = 1` more strictly: the file is read again each time its version is started.

A file needs a branch: with a tag as the branch, the build refuses a file it finds.

A wrong file fails the build and names the line. What is running is left alone.

## If something goes wrong

| What you see | What to do |
|---|---|
| The build fails and names a line | Fix that line and push again. What is running is left alone. |
| **The last build found no file** | Check the path on the card, and that the file is pushed to the branch. |
| A setting in the panel seems ignored | The file names it, and the file wins: see [Who wins](#who-wins). |
| A value is refused because it looks like a secret | Save it as a variable of the app and list its name under `[build] secrets` or `[require] env`. |

## Secrets

- Do not write secrets into the file. ServerDock refuses values that look like one, but it cannot find every secret.
- `[build] args` stay in the image: anyone with the image can read them. Use `secrets` for anything private.
- BuildKit reuses a cached `RUN` step when only the value of a build secret changed. To run it again with the new value, change something the step depends on, or empty the build cache.
- A build log hides the secrets it was given. A Dockerfile that prints one in a changed form is not caught.
