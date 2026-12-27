# Alerts on a phone or in a browser

ServerDock can send its urgent alerts to your phone or computer, as notifications. There is no app to download from a store.

## What you need

- The panel on a **domain with a certificate your browser trusts**. With the self-signed certificate of a new install, browsers do not allow notifications. See Settings > Panel address.
- On an **iPhone or iPad** (iOS 16.4 or newer): open the panel in Safari, tap Share, then **Add to Home Screen**, and open ServerDock from there.

## Switching on

Open **Settings > Devices** on the device itself, give it a name and press **Switch on**. Your browser asks for permission. The device keeps getting messages after you close the panel. Press **Send a test** to see one arrive.

![The list of your devices with one phone, a Show app names box and the Send a test and Remove buttons.](images/phone-app-devices.webp)

A person can have 10 devices, and one installation sends to 50 at most. When it is full, somebody has to remove one, or an administrator signs a person out in People, which removes that person's devices. A person can send 3 tests a minute.

## What is sent

- Only urgent alerts. The daily digest is not sent. Administrators get all kinds; members get failed deploys, unhealthy apps, high memory or processor use and failed tasks.
- One fixed sentence per kind, such as "A deploy failed". With **Show app names**, chosen per device, it names the app: "Deploy failed: shop/web". Log lines, error text, domains, addresses and the names of servers and people are never sent.
- The messages go through the push service of your browser (Google, Apple, Mozilla or Microsoft). They are encrypted for your browser: the service sees the address, the time and the size.
- At most 30 alerts an hour are pushed. Email and chat channels are not slowed down or changed by it.

## When messages stop

A device is removed when you sign out in that browser, when your sessions are revoked, when your role changes or you are removed, when another person signs in on the same browser, when its push service says it no longer exists, after 60 days of nothing but errors, and after `serverdock admin reset` or a restore from a backup. A session that only runs out changes nothing. Open Settings > Devices on the device to switch it on again.

If the panel's address changes, switch on again on each device. Devices switched on at a name the panel no longer has (another panel domain, a removed `--panel-host`) are removed, because that name can later be given to an app. If a test says the push service refused the signature, check that the server's clock is right.
