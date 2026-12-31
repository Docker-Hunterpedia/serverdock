# Read an app's output

A service's **Logs** tab shows what the app prints: as it comes, or from a time that has passed. The app's secret values are removed from the lines it shows. ServerDock collects nothing in the background: it reads when you ask.

## Live output

Press **Start live output**. The newest lines are shown as they arrive, and the page keeps the last 1,000. Nothing is read while nobody watches. A line that has no end when the output stops is not shown, and of a very long line only the start. Untick **Follow the newest line** to read without the output scrolling.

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
| **A line was left out** | It was too long, had no end yet, or could have been half of a longer line. Live output shows it if it is among the newest 1,000 lines. Live output does not show a last line without a line end: set **To** to read it, if the app stopped there. |
| **The oldest line in this time is from …** | The app wrote nothing before that, or the lines are no longer kept. |
| **Deploy … went live at …** | A newer version is running. The output of the one before is on its deploy's page. |
| **Only one of 3 containers was read** | Choose another one in **Container to search**. |

## How long output is kept

Docker keeps about 30 MB for each container, and the oldest lines go first. A restart keeps them. A new deploy makes a new container, so the lines of the version before are gone from here. ServerDock keeps the last 2,000 lines of each deploy's own container on the deploy's page.

## After a crash

On the Overview, under **Needs attention**:

- For an app that ran out of memory, **See the output before it** opens this page with the five minutes before the kill. When the clock of the app's server differs too much, **Open its output** opens the Logs tab.
- For an app that has exited or keeps restarting, **Open its output** opens the Logs tab. Press **Start live output** to see the newest lines. A last line without a line end is not shown there: set **To** under **Read or search output** to read it. ServerDock does not know the time of that crash.

On a failed deploy, **Go to its last output** moves to the log lower on the same page.

## Older agents

A connected server whose ServerDock is too old cannot read by time. The page says so and does not show other lines instead. Update the server, or leave both times empty.

In a line longer than 16 KiB a secret can stay visible in part when the line was cut: update connected servers. The first line of live output can be the second half of such a line.

## For AI clients

An AI client connected with MCP can ask for a time too. See [Connect an AI client](mcp.md).
