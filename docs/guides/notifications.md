# Get alerts in chat and e-mail

ServerDock can tell you when something needs you: in Telegram, Discord, Slack, ntfy, Gotify or Pushover, by e-mail, or with a signed webhook to a system of your own. For notifications on a phone or in a browser without any of these, see [alerts on a phone](phone-app.md).

## Add a channel

Open **Settings > Notifications** and press **Add channel**. Only an administrator who is signed in can do this; an API token or an AI client cannot.

![The form for a new channel, with its kind, its name and its address.](images/notifications-form.webp)

1. Choose the kind and give the channel a short name, for example `ops`.
2. Type what the kind asks for, such as a webhook address or a bot token. It is stored encrypted and never shown again.
3. Save, then press **Send test** and check that the message arrived.

There can be 10 channels. **Edit** keeps the saved secret unless you type a new one. **Paused** keeps a channel and sends nothing to it. If a change would make alerts stop arriving (a channel removed, paused, pointed elsewhere or limited to fewer apps), ServerDock first tells every channel, including the old address.

![The list of channels with their kind, destination, state and last delivery.](images/notifications-list.webp)

## Choose projects and apps

A channel gets every alert until you tick projects or apps in its form. Then it gets theirs, and the alerts about no app, such as a full disk or a sign-in alert. The daily digest and the list of image updates go only to channels with nothing ticked.

## What is sent

A failed deploy, a failed backup or scheduled job, a service that stopped or keeps restarting, high memory or processor use, low disk space, a certificate close to its end, and changes that matter for security. The page lists the recent alerts and whether each one was delivered.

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

Secrets, log lines and error text from your apps are never sent. A failed delivery shows its reason beside the channel.
