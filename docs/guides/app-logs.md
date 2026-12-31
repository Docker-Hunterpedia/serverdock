# Read an app's output

A service's **Logs** tab shows what the app prints: as it comes, or from a time that has passed. The app's secret values are removed from every line. ServerDock collects nothing in the background: it reads when you ask.

## Live output

Press **Start live output**. The newest lines are shown as they arrive, and the page keeps the last 1,000. Nothing is read while nobody watches. Untick **Follow the newest line** to read without the output scrolling.

## Read or search what was printed

Under **Read or search output**, type a text and press **Search**. It looks at the newest lines of the live version. Choose how many, and whether to search every service.

**From (UTC)** and **To (UTC)** choose a time. Both are optional, and with a time the text may stay empty: then every line is shown.

![The card Read or search output, with a time filled in and the lines of those minutes.](images/app-logs-by-time.webp)

- The fields are in **UTC**, by the clock of the server the app runs on. Under them the page says what that is in your own time. It also says when that server's clock differs by more than 10 seconds.
- **To** includes the second it names.
- With only **From**, you get the newest lines from that time on. With **To**, you get the last 1,000 lines (at most 1 MiB) before it. With only **To**, they are looked for in the 15 minutes before it.
- One answer holds at most 500 lines. With a time these are the newest, and each line has its time.

## When not everything was read

ServerDock says what it left out under the form.

| It says | What it means and what to do |
| --- | --- |
| **Cut** | A limit of lines was reached. Set **To** to the time it names to see older lines. |
| **Read in part** | The newest lines were not reached, because there was too much to read in time. Set a time in **To**, or read fewer lines. |
| **Not read: too much output before that time** | Choose a later **From**. |
| **A line was left out** | It was too long, had no end yet, or could have been half of a longer line. Live output shows it. |
| **The oldest line in this time is from …** | The app wrote nothing before that, or the lines are no longer kept. |
| **Deploy … went live at …** | A newer version is running. The output of the one before is on its deploy's page. |
| **Only one of 3 containers was read** | Choose another one in **Container to search**. |

## How long output is kept

Docker keeps about 30 MB for each container, and the oldest lines go first. A restart keeps them. A new deploy makes a new container, so the lines of the version before are gone from here. ServerDock keeps the last 2,000 lines of each deploy's own container on the deploy's page.

## After a crash

On the Overview, under **Needs attention**:

- For an app that ran out of memory, **See the output before it** opens this page with the five minutes before the kill. When the clock of the app's server differs too much, **Open its output** opens the newest lines.
- For an app that has exited or keeps restarting, **Open its output** opens the newest lines. ServerDock does not know the time of that crash.

On a failed deploy, **Go to its last output** moves to the log lower on the same page.

## Older agents

A connected server whose ServerDock is too old cannot read by time. The page says so and does not show other lines instead. Update the server, or leave both times empty.

## For AI clients

An AI client connected with MCP can ask for a time too. See [Connect an AI client](mcp.md).
