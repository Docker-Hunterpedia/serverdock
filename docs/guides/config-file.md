# serverdock.toml

A file in your repository that says how the app runs. It is read at each build of that version; redeploy, rollback and promotion use the file of the version they run.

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

## Who wins

- A setting the file names wins over the one saved in the panel.
- Memory, CPUs, copies and the time limits (`health.timeout`, `deploy.before`, `deploy.after`): the smaller of the two is used. Without a command in the panel, a command of the file has at most 600 seconds.
- A variable saved in the panel wins over `[env]`.
- A process must already be on the Processes card.
- On a static site built from a folder of the repository, the build publishes the folder `static.dir` names.

A later ServerDock never reads `version = 1` more strictly: the file is read again each time its version is started.

A file needs a branch: with a tag as the branch, the build refuses a file it finds.

A wrong file fails the build and names the line. What is running is left alone.

## The switch

A new Git source reads the file, so whoever can push to the branch can change the settings above. An administrator switches it off, or gives another path, on the service's page, under **Source and updates**. A file switched off stays off for a Git source.

![The Config file card of a service: the switch that reads serverdock.toml, the file path, and the settings the live version took from the file.](images/config-file-switch.webp)

## Secrets

- Do not write secrets into the file. ServerDock refuses values that look like one, but it cannot find every secret.
- `[build] args` stay in the image: anyone with the image can read them. Use `secrets` for anything private.
- BuildKit reuses a cached `RUN` step when only the value of a build secret changed. To run it again with the new value, change something the step depends on, or empty the build cache.
- A build log hides the secrets it was given. A Dockerfile that prints one in a changed form is not caught.
