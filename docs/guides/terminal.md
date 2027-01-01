# The web terminal

A terminal is a command line in your browser. This one runs inside an app's container (the box the app runs in): it runs as the app's own user, sees the app's files and variables, and shares the app's memory limit. Every app page has a **Terminal** button.

**You need:** to be signed in as an administrator, and an app that is running on the server ServerDock runs on. The app's image needs `/bin/sh` or `/bin/bash`.

**It takes** a minute.

## Open a terminal, step by step

### 1. Open the project

In the menu, press **Projects** (1). Press the card of the project (2).

![The page Your projects. Highlighted: 1, Projects in the menu; 2, the card of the project shop.](images/terminal-1-project.webp)

### 2. Open the app

Press the app. The picture shows the tab **Grid** of the project.

![The project Web shop with the card of the app web highlighted.](images/terminal-2-app.webp)

### 3. Press Terminal

The button is at the top of the app's page, next to **Deploy**.

![The page of the app web with the button Terminal highlighted.](images/terminal-3-button.webp)

### 4. Open it

If the app has several containers, choose one under **Container**. Press **Open terminal**.

![The card Terminal with the button Open terminal highlighted.](images/terminal-4-open.webp)

### 5. Type your commands

You now have a shell in the app's container. The name above the black area says which app you are in. Under it, you see what you type and what the program answers.

![An open terminal with example output. The name shop/web above it is highlighted.](images/terminal-5-typing.webp)

## Keys

The buttons above the terminal help when your keyboard or phone lacks a key.

- **Shift+F6** moves between the terminal and the buttons above it. Tab stays in the terminal.
- **Esc**, **Tab**, **Ctrl-C** and the arrows are also buttons, for phones.
- **Easier for screen readers** makes the terminal's text readable for a screen reader.

![The row of key buttons above the terminal, highlighted.](images/terminal-6-keys.webp)

## Paste text

Text with line breaks is asked about before it reaches the shell, because each line may run as it arrives.

1. Paste as you always do.
2. Read the first lines in the window. Press **Paste** to send them, or **Cancel**.

![The window Paste 2 lines into shop/web, with the button Paste highlighted.](images/terminal-7-paste.webp)

Control characters are removed from pasted text. One paste holds at most 64 KB; put more into a file.

## End a terminal

1. Press **End terminal**.

   ![The open terminal with the button End terminal highlighted.](images/terminal-8-end.webp)

2. Confirm with **End terminal**.

   ![The window End the terminal in shop/web, with its button highlighted.](images/terminal-9-confirm.webp)

3. The page says why it ended. Press **Open a new one** if you need another.

   ![The card says The terminal ended. The button Open a new one is highlighted.](images/terminal-10-ended.webp)

## In a database's terminal

Ending a terminal while a program still runs in it usually restarts a PostgreSQL database for a moment, and every connection to it drops. PostgreSQL is the first process of its container: when a process that was left to it ends by a signal, it restarts itself. **End terminal**, leaving the page and a lost connection end what runs. One ordinary program is enough: an open `psql`, a `sleep`, a script or a loop, and also a program left in the background.

Quit what you started before you leave (`\q` in `psql`). This is also so for a `postgres` image run as an ordinary app. Nothing of your line or script runs after the program that was running when the terminal ended.

## How it ends

- **End terminal**, `exit`, or leaving the page.
- 15 minutes without typing, and 1 hour at the latest. You are warned before.
- Signing out, a change of your role, removing your account, or the dashboard leaving the address you are on.
- A new deploy that replaces the container, the container stopping or restarting, and a restart or update of ServerDock.
- A lost connection. A phone that locks its screen or switches to another app can lose the terminal within about 40 seconds, and the programs started in it end with it.

When a terminal ends, the shell and what you started from it end too, also programs in the background. If ServerDock cannot confirm that, it says that a process **may still run**: restart the app to be sure. A program started as another user (with `su`, for example), or one that cleared its environment and left the session, may go on.

When you remove an account because the person is no longer trusted, restart or redeploy the apps whose terminal they could open. That ends processes somebody hid, whatever the page said. Files and database changes they left are not undone.

At most two terminals per person and four in all are open at once. An administrator can see all open terminals, and end one, under **Servers › This server › Terminal**.

## What is recorded

That a terminal was opened and ended: who, which app and container, when and why. **Not what you type or what is printed.** The shell keeps its own history file in the container if it is configured to; ServerDock does not remove it.

## If something goes wrong

| What you see | What to do |
|---|---|
| **The terminal could not be opened** | A proxy in front of the dashboard must pass WebSocket connections on. |
| **There is no running container** | Deploy or restart the app first. |
| **Terminals work on this server only** | The app runs on a connected server. Terminals are not offered there. |
| The app has no **Terminal** button | Only administrators see it, and static sites have none. |
| **This image has no shell** | Images without `/bin/sh` or `/bin/bash` (distroless images, for example) cannot have one. |
