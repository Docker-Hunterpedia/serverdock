# When a deploy fails

The page of a failed deploy says why in plain words, under **Why it failed**. Where ServerDock can fix it, there is a button. A failed build on the **Builds** page has the same card, with links only.

**You need:** nothing to read the reason. An administrator to raise the memory limit with the button.

**It takes** a few minutes.

## Find out why, step by step

### 1. Open the failed deploy

The first page, **Projects**, lists what needs attention. Press the name of the app (highlighted).

![The page Your projects with the box Needs attention. Highlighted: the app monitoring/grafana, whose last deploy failed.](images/why-a-deploy-failed-1-home.webp)

You can also open the app, then the **Deploys** tab, and press **Details** on the failed deploy. The failed deploy did not have to stop your app: the line **Your app** under **What happened** says whether the old version kept serving.

### 2. Read Why it failed

The first line (1) is the reason in plain words. The line under it is what ServerDock recorded. When the app reached its memory limit, you also see the most it used in the last 7 days. Where there is a button (2), it fixes the cause.

![The card Why it failed. Highlighted: 1, the reason; 2, the button Raise the limit to 1,024 MB.](images/why-a-deploy-failed-2-card.webp)

### 3. Find your reason

| What the page says | What you can do |
|---|---|
| The app stopped because it reached its memory limit | **Raise the limit** to double, or find out why the app uses so much memory |
| The server ran out of memory while the app started | **Open the server's page** and see what uses the memory |
| It did not answer its health check in time | **Open the health check**, on the app's page under **Deploy** |
| The app stopped by itself | Read the log of the deploy |
| The image could not be downloaded | Check the image's name and the registry's sign-in (**Open Registries**), then **Deploy again** |
| The download stopped, it took too long, or ServerDock stopped | **Deploy again** |
| The disk is full | Free space on the server, then deploy again ([Manage your server](your-server.md)) |
| The image is for another kind of processor | Use an image built for your server's processor |
| The app's variables are missing | **Open Environment** and set them again |
| The command before or after the deploy failed | **Go to the command's output** |
| The server was not connected, or too old | **Open Servers** |
| A build ran out of memory or time | **Open the build settings** (**All settings**, then **Builds**) |

For any other reason the page shows ServerDock's own words for it.

### 4. Read the app's last output

A failed deploy's container is removed, and its log is kept on the deploy's page. When the app ran out of memory, stopped by itself or did not answer its health check, press **Go to its last output**.

![The card Why it failed with the link Go to its last output highlighted.](images/why-a-deploy-failed-4-link.webp)

The page moves to **Container log**. Press **Show full log** (highlighted) for more than the last 40 lines. The output is shown exactly as the app printed it and can contain secrets: do not share it. To read a running app's output around a time, see [Read an app's output](app-logs.md).

![The card Container log with the button Show full log highlighted.](images/why-a-deploy-failed-5-output.webp)

## Raise the limit

1. Press **Raise the limit to … MB** in the card **Why it failed**.
2. Read the question and press the button with the same words.

![The question Raise the limit of monitoring/grafana to 1,024 MB, with its confirm button highlighted.](images/why-a-deploy-failed-3-confirm.webp)

The button saves twice the memory limit and deploys again. Your CPU limit and other settings stay as they are. For a git app it starts a build, and the deploy follows when the build succeeds. If `serverdock.toml` asks for more memory than the panel allowed, the button goes no higher than the file's number.

Only an administrator sees it. It is not offered when the limit comes from `serverdock.toml`, when the app runs more than one container or runs on another server, when the server has too little memory, or when there would be no **Deploy again**. The page then says what to do.

If the limit was saved but the server refused the deploy, ServerDock puts the old limit back and says so.

## Deploy again

**Deploy again** runs the version that failed, not the old one that is still live. A question says first what will run and what happens to your app.

![The card Why it failed after a stopped download, with the button Deploy again highlighted.](images/why-a-deploy-failed-7-again.webp)

- An image: the image that is saved for the app.
- An uploaded folder: the newest upload.
- A git repository: the commit that failed. If a newer build is waiting or running, the question says so: going on cancels it, and the older commit goes live.
- A failed redeploy: the version that is live.

There is a button only when ServerDock is sure it runs the version that failed. There is none:

- when a newer deploy exists;
- for a failed rollback or automatic update;
- for a failed upgrade, restore, volume switch or move: start it again from where you started it;
- for a failed promotion: promote the version again;
- on a preview: use **Rebuild** on the project's **Previews** tab;
- when the saved image, or the newest upload, is not the one that failed;
- on a git app when ServerDock does not know the commit, or the app now builds another branch: start a build on the **Builds** page;
- for a member on a git app, because only an administrator can choose a commit: a member can still build the newest commit on the **Builds** page.

The page says which of these it is, and where to go.

## Ask your AI

Press **Ask your AI** (1). It copies a question you can paste into your own AI client, and the page shows the text too (2).

![The card Why it failed with the question for your AI. Highlighted: 1, Ask your AI; 2, the question.](images/why-a-deploy-failed-6-ai.webp)

The question holds the names of the app, the deploy number, where it stopped, the reason in fixed words and the memory limit. It holds no log text, no image name, no address, no variable and no secret.

To let your AI look at your server, [connect it with MCP](mcp.md). It sees the reason and which settings changed. It reads logs only if its token may. It changes nothing without your approval in the panel.

## A limit below what the app used

ServerDock warns when you set a memory limit that is lower than what the app used in the last 7 days:

> The limit is 256 MB, and this app used up to 412 MB on 28 December. With this limit it may be stopped for using too much memory.

You see it on the app's page under **Resources and copies**, above the field **Memory limit (MB)** (1), where the warning is (2), and in the dialogs for **Deploy**, **Build and deploy** and **Redeploy**. A deploy by an API token, the CLI, a webhook or an automatic update has no dialog: it gets a line in its **Check** step and a warning on its page.

![The Resources form. Highlighted: 1, Memory limit; 2, the warning that the limit is below what the app used.](images/why-a-deploy-failed-memory.webp)

It is a warning, never a stop. The limit is saved as you typed it and the deploy runs. Some programs use less when they get less, so "may" is meant. The dialogs know only the limit saved in the panel. A lower limit in `serverdock.toml` is judged by the deploy, not by the dialog.

### Where the number comes from

ServerDock reads each container's memory every 15 seconds. The number is the highest one reading of **one** container of the app, without the file cache, which the server can take back when memory is short.

That is why it differs from the graph. The graph can include file cache the app is using, adds up all containers of the app, and over 30 days shows averages of 10 minutes. Extra processes are not part of the number, because they have their own limits.

On an older server with cgroup v1, the memory the kernel uses for file names cannot be told apart. An app with very many small files can be warned there without need.

### When nothing is said

- Less than one hour of running was measured in the last 7 days. This is also so right after the update that brought this warning.
- The app runs on another server, or is a static site.
- The server has more than 64 apps, and this one is not measured.
- There is no memory limit, or the limit is at or above what was used.

No warning does not mean the limit is enough: an app can need more tomorrow. An app that already runs into its limit is measured below it, so the number cannot say how much it would like to have.

When a deploy failed because the app reached its limit, the card **Why it failed** also says the most that was measured in the last 7 days. It can be far below the limit: the container that was stopped may never have been measured.
