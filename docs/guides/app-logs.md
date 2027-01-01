# Read an app's output

A service's **Logs** tab shows what the app prints: as it comes, or from a time that has passed. Use it to find out why an app behaves as it does. Open it from **Projects** in the menu, then your project, your service and **Logs**.

The app's secret values are removed from the lines it shows. ServerDock collects nothing in the background: it reads when you ask.

**You need:** to be signed in, and a service that was deployed. A static site has no output, so it has no Logs tab.

**It takes** a minute or two.

## Watch the output, step by step

### 1. Open your project

In the menu, press **Projects** (1). Then press the name on the card of your project (2), here **shop**.

![The page Your projects. Highlighted: 1, Projects in the menu; 2, the card of the project shop.](images/app-logs-1-open.webp)

### 2. Open your service

Press the name on the card of your service, here **web**.

![The canvas of the project shop with the card of web highlighted.](images/app-logs-2-service.webp)

### 3. Open the Logs tab

Press **Logs**.

![The page of the service web with the Logs tab highlighted.](images/app-logs-3-tab.webp)

### 4. Start the live output

Nothing is read until you ask. Press **Start live output**.

![The card Live output with the button Start live output highlighted.](images/app-logs-4-start.webp)

### 5. Read the lines

The newest lines are shown as they arrive (2), the newest last, and the page keeps the last 1,000. The text above the box says which app you are reading. Press **Stop live output** (1) when you have seen enough. Nothing is read while nobody watches.

- Untick **Follow the newest line** to read without the output scrolling.
- A line that has no end when the output stops is not shown, and of a very long line only the start.
- With several containers, choose one in **Container to read**.

![The card Live output while it runs. Highlighted: 1, Stop live output; 2, the lines of the app.](images/app-logs-5-live.webp)

## Search what was printed

### 6. Type what to look for

Scroll to **Read or search output**. Type a text in **Look for** (1) and press **Search** (2).

- It looks at the newest lines of the live version. Choose how many in **Lines to read from each service**: the last 200, 1,000 or 5,000.
- Case is ignored. Untick **Plain text** to use a regular expression (a search pattern, here of the kind called RE2).
- Tick **Search every service, not only** (the name of yours) to look in all of them.

![The card Read or search output. Highlighted: 1, Look for, with the word import; 2, Search.](images/app-logs-6-search.webp)

### 7. Read what was found

The line under the buttons says how many lines matched. They are listed below it, oldest first.

![The result of a search: the line that counts the matches is highlighted, with four lines below it.](images/app-logs-7-found.webp)

## Read the output of a time

### 8. Fill in the time

Give **From (UTC)** (1), **To (UTC)** (2), or both. With a time the text may stay empty: then every line is shown, and the button is called **Read** (3). **Clear times** empties both fields.

- The fields are in **UTC**, the world's standard time, by the clock of the server the app runs on. Under them the page says what that is in your own time. It also says when that server's clock differs by more than 10 seconds.
- **To** includes the second it names.
- With only **From**, you get the newest lines from that time on. With **To**, you get the last 1,000 lines (at most 1 MiB) before it. With only **To**, they are looked for in the 15 minutes before it.

![The two time fields filled in. Highlighted: 1, From; 2, To; 3, Read.](images/app-logs-8-time.webp)

### 9. Read the lines of that time

The line under the buttons says how many lines were read, and for which time. Each line has its time. One answer holds at most 500 lines; with a time these are the newest.

![The lines of the chosen time in a table. The line that says what was read is highlighted.](images/app-logs-9-by-time.webp)

## After a crash

On the page **Projects**, the card **Needs attention** links to the output.

1. For an app that has exited or keeps restarting, press **Open its output**. It opens the Logs tab. Press **Start live output** to see the newest lines. A last line without a line end is not shown there: set **To** under **Read or search output** to read it. ServerDock does not know the time of that crash.

   ![The card Needs attention with the link Open its output highlighted.](images/app-logs-10-crash.webp)

2. For an app that ran out of memory, press **See the output before it**. It opens the Logs tab with the five minutes before the kill filled in and read. When the clock of the app's server differs too much, the link is **Open its output** instead.

   ![The card Needs attention with the link See the output before it highlighted.](images/app-logs-11-memory.webp)

3. On a failed deploy, **Go to its last output** moves to the log lower on the same page.

   ![The page of a failed deploy with the link Go to its last output highlighted.](images/app-logs-12-failed.webp)

## If something goes wrong

ServerDock says what it left out under the form.

| It says | What it means and what to do |
| --- | --- |
| **Cut** | A limit of lines was reached. Set **To** to the time it names to see older lines. |
| **Read in part** | The newest lines were not reached, because there was too much to read in time. Set a time in **To**, or read fewer lines. |
| **Not read: too much output before that time** | Choose a later **From**. |
| **A line was left out** | It was too long, had no end yet, or could have been half of a longer line. Live output shows it if it is among the newest 1,000 lines. Live output does not show a last line without a line end: set **To** to read it, if the app stopped there. |
| **The oldest line in this time is from …** | The app wrote nothing before that, or the lines are no longer kept. |
| **Deploy … went live at …** | A newer version is running. The output of the one before is on its deploy's page. |
| **Only one of 3 containers was read** | Choose another one in **Container to search**. |
| **Enter a text or a time.** | Fill **Look for**, **From** or **To**. |
| **The live output could not be opened** | Try again in a moment. At most 4 live outputs can be open at once. |

## Good to know

**How long output is kept.** Docker keeps about 30 MB for each container, and the oldest lines go first. A restart keeps them. A new deploy makes a new container, so the lines of the version before are gone from here. ServerDock keeps the last 2,000 lines of each deploy's own container on the deploy's page.

**Older agents.** An agent is the part of ServerDock on a connected server. A connected server whose ServerDock is too old cannot read by time. The page says so and does not show other lines instead. Update the server, or leave both times empty.

**Long lines.** In a line longer than 16 KiB a secret can stay visible in part when the line was cut: update connected servers. The first line of live output can be the second half of such a line.

**For AI clients.** An AI client connected with MCP can ask for a time too. See [Connect an AI client](mcp.md).
