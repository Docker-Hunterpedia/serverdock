# When a deploy fails

The page of a failed deploy says why in plain words, under **Why it failed**. Where ServerDock can fix it, there is a button. A failed build on the **Builds** page has the same card.

![The card Why it failed, with the reason, the fix and the question for your AI.](images/why-a-deploy-failed-card.webp)

## The reasons and what to do

| What the page says | What you can do |
|---|---|
| The app reached its memory limit | **Raise the limit** to double, or find out why the app uses so much memory |
| The server ran out of memory while the app started | Open the server's page and see what uses the memory |
| It did not answer its health check in time | Open the health check in the app's **Settings** |
| The app stopped by itself | Read the log of the deploy |
| The image could not be downloaded | Check the image's name and the registry's sign-in, then **Deploy again** |
| The download stopped, it took too long, or ServerDock stopped | **Deploy again** |
| The disk is full | Free space on the server, then deploy again ([Manage your server](your-server.md)) |
| The image is for another kind of processor | Use an image built for your server's processor |
| The app's variables are missing | Open **Environment** and set them again |
| The command before or after the deploy failed | Read its output on the same page |
| The server was not connected, or too old | Open **Servers** |
| A build ran out of memory or time | Open **Settings › Builds** |

For any other reason the page shows ServerDock's own words for it.

## Deploy again

**Deploy again** runs the version that failed, not the old one that is still live. A dialog says first what will run and what happens to your app.

- An image: the image that is saved for the app.
- An uploaded folder: the newest upload.
- A git repository: the commit that failed. For a member it is the newest commit of the branch, which may differ.

There is no button when a newer deploy exists, or for a failed rollback or automatic update. Go on from the app's page.

## Raise the limit

The button saves twice the memory limit and deploys again. Your CPU limit and other settings stay as they are. For a git app it starts a build, and the deploy follows when the build succeeds.

Only an administrator sees it. It is not offered when the limit comes from `serverdock.toml`, when the app runs more than one container or runs on another server, or when the server has too little memory. The page then says what to do.

If the limit was saved but the deploy could not start, the page says so.

## Ask your AI

**Ask your AI** copies a question you can paste into your own AI client. You see the text on the page too. It holds the names of the app, the deploy number, where it stopped, the reason in fixed words and the memory limit. It holds no log text, no image name, no address, no variable and no secret.

To let your AI look at your server, [connect it with MCP](mcp.md). It sees the reason and which settings changed. It reads logs only if its token may. It changes nothing without your approval in the panel.
