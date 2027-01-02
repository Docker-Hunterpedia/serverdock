# Alerts on a phone or in a browser

ServerDock can send its urgent alerts to your phone or computer, as notifications. There is no app to download from a store. You switch it on under **Settings > Devices**, on the device itself.

**You need** the panel on a domain with a certificate your browser trusts, and a person who can sign in to it on that phone or computer. It takes about 5 minutes.

## Step by step

### 1. Give the panel a domain

With the self-signed certificate of a new install, browsers do not allow notifications. If your panel already opens at its own domain without a warning, go on to step 2.

Otherwise, an administrator opens **Settings > Panel address**, points a name at the server, types it in **Panel domain** and presses **Save panel domain**. Wait until HTTPS says **Secure**, then open the panel at that name and sign in.

![The Panel domain card with the domain field marked 1 and the Save panel domain button marked 2.](images/phone-app-1-panel.webp)

### 2. On an iPhone or iPad only: add it to the Home Screen

This needs iOS 16.4 or newer. Open the panel in Safari, tap Share, then **Add to Home Screen**, and open ServerDock from there. Sign in again. On other devices skip this step.

Until you have done this, the Devices page shows these instructions in place of the form.

![The This device card on an iPhone with the three steps to add the panel to the Home Screen highlighted.](images/phone-app-2-iphone.webp)

### 3. Open Devices

On the device that should get the alerts, open **Settings > Devices**: in the menu, under **Settings**, press **Account**, then **Devices**. (On a small screen, open the menu first.)

![The Devices page with the Devices entry of the menu highlighted.](images/phone-app-3-open.webp)

### 4. Name the device and switch on

1. **Name of this device**: 1 to 60 characters, so you know it later.
2. **Show app names in the messages**: tick it if the message may name the app. A message is read on a locked screen.
3. Press **Switch on**. Your browser asks for permission: allow it.

![The This device card with the name marked 1, the app names box marked 2 and Switch on marked 3.](images/phone-app-4-switch-on.webp)

### 5. Check that it is on

The card says **This device gets your alerts.** The device keeps getting messages after you close the panel.

![The This device card saying this device gets your alerts, highlighted.](images/phone-app-5-on.webp)

### 6. Send a test

Under **Your devices**, press **Send a test** and wait for the notification on the device.

![The Your devices card with the Send a test button highlighted.](images/phone-app-6-test.webp)

## Change or remove a device

Each device under **Your devices** has its own choices:

1. **Show app names** changes what its messages say.
2. **Remove** stops the messages to it.

![One device with the Show app names box marked 1 and the Remove button marked 2.](images/phone-app-manage.webp)

**Switch off on this device**, in the **This device** card, does the same for the device you are on.

A person can have 10 devices, and one installation sends to 50 at most. When it is full, somebody has to remove one, or an administrator signs a person out in People, which removes that person's devices. A person can send 3 tests a minute.

## What is sent

- Only urgent alerts. The daily digest is not sent. Administrators get all kinds; members get failed deploys, unhealthy apps, high memory or processor use and failed tasks.
- One fixed sentence per kind, such as "A deploy failed". With **Show app names**, chosen per device, it names the app: "Deploy failed: shop/web". Log lines, error text, domains, addresses and the names of servers and people are never sent.
- The messages go through the push service of your browser (Google, Apple, Mozilla or Microsoft). They are encrypted for your browser: the service sees the address, the time and the size.
- At most 30 alerts an hour are pushed. Email and chat channels are not slowed down or changed by it.

## When messages stop

A device is removed when you sign out in that browser, when your sessions are revoked, when your role changes or you are removed, when another person signs in on the same browser, when its push service says it no longer exists, after 60 days of nothing but errors, and after `serverdock admin reset` or a restore from a backup. A session that only runs out changes nothing. Open Settings > Devices on the device to switch it on again.

If the panel's address changes, switch on again on each device. Devices switched on at a name the panel no longer has (another panel domain, a removed `--panel-host`) are removed, because that name can later be given to an app.

## If something goes wrong

| What you see | Why | What to do |
|---|---|---|
| "Alerts need a certificate that your browser trusts." | The panel is open with a certificate the browser does not trust | Do step 1, then open the panel at its domain |
| "Notifications are blocked in your browser for this site" | You, or the browser, refused the permission | Allow notifications for the panel in the browser's settings, then open the page again |
| "Alerts do not work in this browser." | The browser has no push notifications | Use another browser, or on an iPhone do step 2 |
| A test says the push service refused the signature | The server's clock is wrong | Check the clock of the server |
| No notification after a test that was accepted | The phone or computer hides it | Look at the notification settings of the device and its do-not-disturb mode |
