# Use ServerDock from a terminal or a CI job

`serverdock app` works on your apps from any computer: deploy, roll back, read logs, run a command. It is the same binary as the server and talks to the panel's API with an API token ([plan 0038](../plans/0038-operator-tools.md)). It needs no access to the server itself.

## Sign in

1. In **Settings › Security › API tokens**, create a token with a short expiry. **Read** scope lists apps. **Write** also deploys and reads logs. Only **admin** can run commands.
2. Sign in. The token is asked for; it is never an argument, so it does not land in your shell's history.

   ```sh
   serverdock app login https://panel.example.com
   ```

The token is kept in `~/.config/serverdock/cli.json` (`~/Library/Application Support/serverdock` on macOS), readable by you alone. `serverdock app logout` deletes it from this computer; it still works until you revoke it in the panel.

**A panel without a domain** has its own certificate, which your computer does not know. The sign-in shows its fingerprint. Compare it with the one on the server and type `yes` only if they are the same:

```sh
sudo journalctl -u serverdock | grep 'panel certificate'
```

From then on only that certificate is accepted. There is no switch that skips the check.

**In a CI job**, give the token on standard input and, if the panel has its own certificate, the fingerprint:

```sh
printf '%s\n' "$SERVERDOCK_TOKEN" | serverdock app login https://203.0.113.7 --fingerprint sha256:...
```

## Commands

| Command | What it does |
|---|---|
| `list`, `info shop/web` | The apps, or one |
| `deploy shop/web [--image nginx:1.29]` | Deploys and waits until the new version is live. An app from git is built first (`--commit SHA` for one commit) |
| `redeploy shop/web`, `rollback shop/web --to 12` | The live version again, or an earlier one |
| `restart shop/web` | Restarts the container, with a short outage |
| `logs shop/web [--tail 200] [--grep error]` | The newest output |
| `run shop/web -- npm run migrate` | Runs a command once, in its own copy of the live version |
| `jobs shop/web` | The scheduled jobs |
| `call deploys.list '{"service":"shop/web"}'` | Any action of the [API](../api/openapi.json) that the token may run; `-` reads the input from standard input |

`--json` prints the panel's answer as JSON. `--no-wait` returns as soon as a deploy is queued.

## Run a command

`run` waits for the end, prints what the command wrote (the last 32 KiB, with the app's saved secrets removed) and ends with the command's own exit code:

| Exit code | Meaning |
|---|---|
| the command's own | It ran and ended |
| 124 | It took longer than `--timeout` (default `1h`) and was stopped |
| 125 | ServerDock could not run it, or its end is not known; the message says which |
| 130 | It was stopped |

- There is no shell and no terminal. For `&&`, `|` or `$NAME` use `-- /bin/sh -c 'your line'`.
- An app that uses folders of the server (a bind mount) refuses `run`: such a command needs a fresh two-factor code, so run it on the app's **Jobs** tab.
- Ctrl-C stops the command. A second Ctrl-C leaves it running and says so. If your connection drops, it goes on.
- Revoking a token does not stop a command it started: stop that one on the service's Jobs tab.
- One command at a time per app, and two on the whole installation. Another one is refused, not queued.
- The audit log keeps the program's name and the number of arguments, not the arguments.

The other commands end with 0 only when the work is done: `deploy` when the new version is live.
