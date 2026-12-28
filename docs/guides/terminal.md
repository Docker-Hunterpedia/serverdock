# The web terminal

A shell inside an app's container, in the browser. It runs as the app's own user, sees the
app's files and variables, and shares the app's memory limit.

## Open one

1. Open the app, then **Logs > Terminal**. You need to be an administrator, signed in to the panel.
2. If the app has several containers, choose one.
3. Select **Open terminal**.

   ![The Terminal page of an app before a terminal is opened, with the Open terminal button.](images/terminal-open.webp)

The image needs `/bin/sh` or `/bin/bash`. Images without a shell (distroless, for example) say
so. Terminals work for apps on the server ServerDock runs on, not on connected servers, and not
for static sites.

## Keys

- **Shift+F6** moves between the terminal and the buttons above it. Tab stays in the terminal.
- **Esc**, **Tab**, **Ctrl-C** and the arrows are also buttons, for phones.
- **Easier for screen readers** makes the terminal's text readable for a screen reader.

## Pasting

Text with line breaks is asked about before it reaches the shell, because each line may run as
it arrives. Control characters are removed from pasted text. One paste holds at most 64 KB; put
more into a file.

## In a database's terminal

Ending a terminal while a program still runs in it usually restarts a PostgreSQL database for a moment, and every connection to it drops. PostgreSQL is the first process of its container: when a process that was left to it ends by a signal, it restarts itself. **End terminal**, leaving the page and a lost connection end what runs. One ordinary program is enough: an open `psql`, a `sleep`, a script or a loop, and also a program left in the background.

Quit what you started before you leave (`\q` in `psql`). This is also so for a `postgres` image run as an ordinary app. Nothing of your line or script runs after the program that was running when the terminal ended.

## How it ends

- **End terminal**, `exit`, or leaving the page.
- 15 minutes without typing, and 1 hour at the latest. You are warned before.
- Signing out, a change of your role, removing your account, or the panel leaving the address
  you are on.
- A new deploy that replaces the container, the container stopping or restarting, and a restart or update of ServerDock.
- A lost connection. A phone that locks its screen or switches to another app can lose the terminal within about 40 seconds, and the programs started in it end with it.

When a terminal ends, the shell and what you started from it end too, also programs in the
background. If ServerDock cannot confirm that, it says that a process **may still run**: restart
the app to be sure. A program started as another user (with `su`, for example), or one that
cleared its environment and left the session, may go on.

When you remove an account because the person is no longer trusted, restart or redeploy the apps
whose terminal they could open. That ends processes somebody hid, whatever the page said. Files and
database changes they left are not undone.

At most two terminals per person and four in all are open at once.

## What is recorded

That a terminal was opened and ended: who, which app and container, when and why. **Not what you
type or what is printed.** The shell keeps its own history file in the container if it is
configured to; ServerDock does not remove it.

## When it does not work

- **The terminal could not be opened**: a proxy in front of the panel must pass WebSocket
  connections on.
- **The container is not running**: deploy or restart the app first.
