# When an app is not available

When your app cannot answer, during maintenance, a deploy or after a Stop, visitors get a short page from ServerDock. In most browsers it reloads by itself, so they are back on your app without doing anything. You can also show the page yourself, with your own message: the maintenance page is on the service's **Domains** page.

**You need:** to be signed in as an administrator to turn the maintenance page on or off, and a service that visitors reach through a domain or a public port. The pages that appear by themselves need nothing.

**It takes** a minute.

## Show the maintenance page, step by step

### 1. Open your project

In the menu, press **Projects** (1). Then press the name on the card of your project (2), here **shop**.

![The page Your projects. Highlighted: 1, Projects in the menu; 2, the card of the project shop.](images/when-an-app-is-not-available-1-open.webp)

### 2. Open your service

Press the name on the card of your service, here **web**.

![The canvas of the project shop with the card of web highlighted.](images/stop-and-start-2-service.webp)

### 3. Open Domains

On the **General** tab, press **Domains**.

![The top of the page of web with Domains highlighted under the General tab.](images/when-an-app-is-not-available-2-domains.webp)

### 4. Write your message and press Turn on

Scroll down to the card **Maintenance page**. Write what visitors should read in **Message (optional)** (1), then press **Turn on…** (2). The message is shown as plain text. If you leave it empty, visitors read "We're doing some maintenance and will be back soon."

![The card Maintenance page. Highlighted: 1, the field Message with a message in it; 2, Turn on.](images/when-an-app-is-not-available-3-message.webp)

### 5. Confirm

Press **Show the page**. Visitors now see your message instead of the app, on every domain and on its public port. The app keeps running behind it.

![The question Show the maintenance page on shop/web, with the button Show the page highlighted.](images/when-an-app-is-not-available-4-confirm.webp)

### 6. See what visitors see

Open your app's address in a browser. The page is headed **Down for maintenance**, shows your message and says that it reloads by itself.

![The maintenance page as a visitor sees it, with the message and the link Stop reloading highlighted.](images/when-an-app-is-not-available-6-visitor.webp)

### 7. Know what Stop reloading does

A visitor who does not want the page to reload presses **Stop reloading**. A page opens that stays as it is and repeats why the app is away, here your message. **Try again** on it goes back to the address they asked for.

When an app runs but does not answer, that page says "Use Back to read the message again."

![The page that does not reload by itself. It repeats the maintenance message. Highlighted: the link Try again.](images/when-an-app-is-not-available-7-stopped.webp)

### 8. Turn it off

Back in the card **Maintenance page**, press **Turn off**. Visitors who left the page open come back to your app within about 90 seconds.

![The card Maintenance page while it is on, with the button Turn off highlighted.](images/when-an-app-is-not-available-5-on.webp)

## Change the message while the page is up

1. In the card **Maintenance page**, write the new text in **Message (optional)** (1).
2. Press **Save message** (2). The button appears as soon as the text differs. There is no question to confirm.

   ![The card Maintenance page while it is on, with a new message. Highlighted: 1, the field Message; 2, Save message.](images/when-an-app-is-not-available-save.webp)

## What visitors see in each case

| When | Heading and text | Status | Reloads after |
|---|---|---|---|
| You turned the maintenance page on | **Down for maintenance** and your message | 503 | 30 to 90 seconds |
| The service is [stopped](stop-and-start.md) | **Down for maintenance**, "This service is stopped" | 503 | 30 to 90 seconds |
| A deploy that stops the old version first | **Back in a moment**, "This app is being updated." | 503 | 20 to 35 seconds |
| No version of the app is running | **Not available**, "This app is not running at the moment." | 503 | 30 to 90 seconds |
| The app runs but does not answer | **Not available**, "This app is not answering right now." | 502 or 504 | 30 to 90 seconds |

- The number of seconds is drawn anew for each page, so that many visitors do not all come back in the same second.
- The page goes on reloading as long as it is open and the app is away.
- An error page that your app sends itself is passed on unchanged, also a 502.

## When the page does not reload by itself

- **An app on a public port without HTTPS never reloads by itself.** Browsers do not send, over plain HTTP, the information ServerDock needs to be sure that a person opened the page. Visitors get the same page with "Reload this page to try again." Give the app a domain for the reload.
- **Old browsers** get the same page without the reload.
- **A form that was sent** while the app was away is not reloaded, because a reload would lose what was typed. The page says: "What you sent may not have arrived. Go back in your browser: your text is often still there. Then try again." It says *may*, because when an app stops answering, nobody knows whether it got the form.
- **Programs**, such as `curl`, an app's own requests or an API client, get the same short plain text and the same headers as before. When the app does not answer they get an empty 502 or 504.
- **Pictures, frames and requests made by a page** never reload.

## If something goes wrong

| What you see | What to do |
|---|---|
| **This app is not answering right now** stays | The container runs but does not reply. [Read its output](app-logs.md), and check that the app listens on the port set for the service. |
| **This app is not running at the moment** stays | Deploy the service, or [start it](stop-and-start.md) if you stopped it. If a deploy failed, see [why](why-a-deploy-failed.md). |
| The page does not reload by itself | See the list above. Reload it by hand. |
| You turned the page off and one browser still shows it | Reload the page. If it stays, check that the card says **Off**. |
| A connected server still shows plain text | Its agent is older. Update ServerDock on that server. |

## Good to know

- The page is ServerDock's. It has no script, names no server and shows no reason for the fault. Your own text is only the maintenance message.
- The app is not asked while the page is shown.
- Search engines see status 503, 502 or 504, which means "come back later". An app that answers so for days can lose places in search results.
- The address `/.well-known/serverdock/wait` on every domain and public port belongs to ServerDock. Your app does not receive it.
- The other pages ServerDock can show, such as the browser check, a blocked visitor or a sign-in, do not change.
