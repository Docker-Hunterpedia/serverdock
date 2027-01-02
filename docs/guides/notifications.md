# Get alerts in chat and e-mail

ServerDock can tell you when something needs you: in Telegram, Discord, Slack, ntfy, Gotify or Pushover, by e-mail, or with a signed webhook to a system of your own. You set this up under **Settings > Notifications**. For notifications on a phone or in a browser without any of these, see [alerts on a phone](phone-app.md).

**You need** to be signed in as an administrator (an API token or an AI client cannot add channels), and the details of the service you want to use, such as a webhook address or a bot token. It takes about 5 minutes.

## Step by step

### 1. Open Notifications

In the menu on the left, under **Settings**, press **Server**, then **Notifications**.

![The Notifications page with the Notifications entry of the menu highlighted.](images/notifications-1-open.webp)

### 2. Press Add channel

A channel is one place that gets the alerts. There can be 10 channels.

![The Channels card with the Add channel button highlighted.](images/notifications-2-add.webp)

### 3. Choose the kind and give it a name

1. Choose the **Kind**. The pictures use Telegram.
2. Type a short **Name**, for example `ops`.

![The form with the kind Telegram marked 1 and the name field marked 2.](images/notifications-3-kind.webp)

### 4. Type what the kind asks for

For Telegram:

1. **Chat id**: a number (negative for a group) or an @channel name. Add the bot to the chat first.
2. **Bot token**: you get it from BotFather in Telegram.

![The chat id field marked 1 and the empty bot token field marked 2.](images/notifications-4-details.webp)

The other kinds ask for:

| Kind | What to type |
|---|---|
| Webhook (signed) | **Webhook URL** (https) and a **Signing key** of 16 characters or more. Each request carries the header `X-ServerDock-Signature`, `sha256=` followed by the HMAC of the timestamp, a dot and the body |
| E-mail | **SMTP server**, **Port** (587 uses STARTTLS, 465 uses TLS; mail is never sent without TLS), **Sender address**, 1 to 5 **Recipients** separated by commas, and if your provider needs them **User name** and **Password** |
| Discord | **Webhook URL** starting `https://discord.com/` |
| Slack | **Webhook URL** starting `https://hooks.slack.com/`. Slack has no silent messages |
| ntfy | **Server address** (a public one), **Topic** (use a long random one) and, if needed, an **Access token** |
| Gotify | **Server address** (a public one) and **Application token** |
| Pushover | **Application token** and **User or group key** |

Secrets are stored encrypted and never shown again.

### 5. Choose projects and apps, if you want fewer alerts

Skip this to get every alert. To narrow the channel, tick projects under **Only for these projects** or apps under **And for these apps**.

![The lists of projects and apps with the project shop ticked and highlighted.](images/notifications-5-apps.webp)

A narrowed channel gets the alerts of what you ticked, and the alerts about no app, such as a full disk or a sign-in alert. The daily digest and the list of image updates go only to channels with nothing ticked.

### 6. Save the channel

Press **Add channel** at the end of the form. Above it you can also tick [deploy messages](#deploys-starting-and-ending), or **Paused** to keep the channel and send nothing to it.

![The end of the form with the Add channel button highlighted.](images/notifications-6-save.webp)

### 7. Send a test

In the row of the new channel, press **Send test**.

![The list of channels with the Send test button highlighted.](images/notifications-7-test.webp)

### 8. Check that it arrived

The page says that the server of the service accepted the test. Then look in your chat or mailbox: the message should be there.

![The line saying the test was sent to team-chat and its server accepted it, highlighted.](images/notifications-8-sent.webp)

### 9. Read the recent alerts

The **Recent alerts** card on the same page lists what happened lately and whether each alert was delivered.

![The Recent alerts card with one open and one cleared alert.](images/notifications-9-recent.webp)

## Change or remove a channel

Press **Edit** in its row. The saved secret is kept unless you tick **Replace the saved ...** and type a new one. The name cannot be changed.

![The edit form with the box to replace the saved bot token highlighted.](images/notifications-edit.webp)

**Delete** removes a channel. If a change would make alerts stop arriving (a channel removed, paused, pointed elsewhere or limited to fewer apps), ServerDock first tells every channel, including the old address.

## What is sent

A failed deploy, a failed backup or scheduled job, a service that stopped or keeps restarting, high memory or processor use, low disk space, a certificate close to its end, and changes that matter for security.

## Deploys starting and ending

Tick **Also tell this channel when a deploy starts and how it ends** to follow releases. It is off for every channel until you tick it, and it follows the channel's projects and apps.

- When a deploy or a rollback starts, the channel hears "Deploy #18 started."
- It then hears how that deploy ended: it is live, it was replaced by a newer one, it was cancelled or it failed. A failure that already reached the channel as an alert is not said twice.
- These messages need no action. They are sent silently where the service allows it, and not to devices under Settings > Devices. A webhook receives them with the kinds `deploy_started` and `deploy_finished`.
- Previews and automatic image updates are not announced. Their failure alerts stay as they are.
- A message holds the names and the deploy's number only: no person, commit, image or log line.

For an app built from Git, the start is sent when the deploy begins, after the build. A build that fails therefore has no start message.

No end message does not mean that the deploy failed. A message that could not be delivered is not sent again, and none is sent if the channel was paused or narrowed meanwhile. Look at the deploy in the panel.

If ServerDock stops at the moment a deploy fails, that alert may not be sent; look at the deploy in the panel.

A project with several apps, for example from a Compose file, sends a start and an end for each app. To hear about fewer, choose the channel's projects and apps.

## Limits

- One alert about the same problem in an hour. A problem that stays open is said again after a day.
- A failed deploy is never counted as a repeat of another one. One app sends at most five such messages in an hour; the fifth says that the rest are only in the panel.
- At most 30 alerts an hour in all. Some places are kept for urgent ones.
- Deploys starting and ending have their own limit: 30 messages an hour, which is 15 deploys. Over it, neither the start nor the end of a deploy is sent. It never takes the place of an alert.

Secrets, log lines and error text from your apps are never sent.

## If something goes wrong

| What you see | Why | What to do |
|---|---|---|
| "The test to ... was not delivered" | The service refused the message or did not answer; the reason is in the line | Check the address, chat id or token, then **Edit** and test again |
| **Last send failed** in the list | The last message to this channel was not delivered | Read the reason beside the channel, then **Send test** |
| **Secret missing: save it again** | ServerDock has no usable secret for the channel | **Edit** it and type the secret again |
| **Not sent: no channels** in Recent alerts | No channel is switched on | Add a channel, or untick **Paused** |
| **Not sent: no channel covers it** | Every channel is narrowed to other projects or apps | Tick the project or app, or keep one channel with nothing ticked |
