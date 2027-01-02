# HTTPS for private names: the internal CA

No public authority certifies a name such as `wiki.corp.internal`. ServerDock can be its own certificate authority (CA) for such names: it signs their certificates itself. A device accepts them only after you installed the CA's root certificate on it. ServerDock cannot install it, or see whether it is there. You find it under **Settings › Certificates**.

If everyone who uses your app can use a public domain name, use that instead: it needs nothing on any device.

**You need:** to be signed in as an administrator (API tokens cannot make a CA or sign), a deployed app, and a router or DNS server where you can add a record.

**It takes** about 20 minutes, most of it on your devices.

## Which names it is for

A CA has one to ten **zones**, and signs only names inside them.

- Names ending in `.internal`, `.home.arpa`, `.lan` or `.local` can be served **only** this way, and only inside a zone.
- A domain of your own can be a zone too, for example `home.example.com`.
- A public ending such as `com` or `co.uk` is refused, and so is a zone that holds the panel's address.
- **Wildcards are not supported**, private or not: each name gets its own certificate.

Prefer a zone of your own such as `corp.internal`. A bare ending such as `lan` covers every `.lan` name on any network your devices join. `.local` names are looked up by multicast DNS, which not every device does the same way.

The zones cannot be changed afterwards. To change them, replace the CA.

## Make it and use it, step by step

### 1. Open the certificate settings

In the menu, under **Settings**, press **Server**, then **Certificates**.

![The dashboard with the menu. Highlighted: Certificates under Settings.](images/internal-ca-1-open.webp)

### 2. Press Make an internal CA

Go down to **Internal CA** and press **Make an internal CA…**.

![The part Internal CA with no CA yet. The button Make an internal CA is highlighted.](images/internal-ca-2-make.webp)

### 3. Give a name and the zones

Type a **Name** (1): your devices show it. Type the **Zones** (2), one per line, such as `corp.internal`. Press **Make the CA** (3).

![The window Make an internal CA. Highlighted: 1, Name; 2, Zones; 3, Make the CA.](images/internal-ca-3-form.webp)

### 4. Download the root certificate

The CA is listed with **In use**. Press **Download the root certificate**. Note the **Fingerprint (SHA-256)** above it: you compare it on each device.

![The card of the new CA. Its fingerprint is listed, and Download the root certificate is highlighted.](images/internal-ca-4-download.webp)

### 5. Install the root on each device

Copy the file to the device and compare the fingerprint it shows with the one in ServerDock before you accept it.

| Device | How |
|---|---|
| iPhone, iPad | Open the file and install the profile in Settings. **Then** switch it on under General > About > Certificate Trust Settings. Without the second step nothing changes. |
| Android | In Settings, search for "CA certificate" and install it from the file. Browsers accept it; many apps do not. |
| Windows | Open the file > Install Certificate > Local Machine > "Trusted Root Certification Authorities". |
| macOS | Add it to the System keychain in Keychain Access, open it, and under Trust choose "Always Trust". |
| Debian, Ubuntu | Copy it to `/usr/local/share/ca-certificates` and run `update-ca-certificates`. Browsers may need it imported too. |
| Firefox | Settings > Privacy & Security > View Certificates > Authorities > Import, and trust it for websites. |

The page has the same short instructions under **How to trust it on a device**.

![The list How to trust it on a device, opened.](images/internal-ca-5-how.webp)

### 6. Make the name findable on your network

- **The device finds the server by name.** Add a record for the name in your router or your own DNS server, pointing at the app's server. A phone has no hosts file to edit. A phone's private DNS, a VPN or a browser's secure DNS can go past your router's records.
- **It reaches the server** on port 443: the same network, or a VPN.

### 7. Add the domain to your app

Open your app, **Domains**, then **Add domain**. Type the **Domain name** (1). A note says it is a private name (2). Press **Add domain** (3) and confirm. ServerDock makes no DNS record for a private name.

![The Add domain page for wiki.corp.internal. Highlighted: 1, Domain name; 2, the note about a private name; 3, Add domain.](images/internal-ca-6-add.webp)

### 8. Use the internal CA for it

The domain's **Certificate** page opens. **A certificate of the internal CA** is chosen. In the card **The internal CA**, press **Use the internal CA…**.

![The card The internal CA. The button Use the internal CA is highlighted.](images/internal-ca-7-certificate.webp)

### 9. Confirm

Press **Use the internal CA**. The app's server makes the key, which never leaves it, and ServerDock signs for that one name.

![The window that asks to use the internal CA for the name. Its button is highlighted.](images/internal-ca-8-confirm.webp)

### 10. Check that it works

The card says **Signed by the internal CA** and when it ends. Open `https://` and the name on a device that has the root: no warning.

![The card The internal CA after signing. Highlighted: Signed by the internal CA and its end date.](images/internal-ca-9-signed.webp)

The app can run on the panel's server or on an enrolled one; an enrolled server needs a current agent.

## Before you rely on it

- Installing the root means trusting this panel as it was when the CA was made. Nobody can check afterwards that the root's key was really thrown away.
- **These certificates cannot be revoked.** If the panel's server was taken over, **remove the root from every device**. If a server holding one of the certificates was taken over, its key keeps working for that name until the certificate ends, and removing the root is the only way to stop it sooner.
- The key that signs is stored encrypted on the panel's server, and is part of its state backups.
- **Trust the root for websites only, where the device lets you choose.** If the panel's server was taken over, its key could also sign programs. Some tools, such as Java's `jarsigner` and scripts that use OpenSSL, would accept that signature if they trust this root. Do not add it to a list of authorities used to check software or updates.

## Renewal

A certificate lasts 90 days. The daily run signs a new one 30 days before the end, and tries a server that is away again each day. You are warned 14 days before a certificate ends. The CA lasts five years; you are warned 90 days before it ends. No certificate lasts longer than its CA.

## Replace or remove the CA

**Replace** makes a new CA beside the old one, which signs no more.

1. In **Settings › Certificates**, press **Replace this CA…**. Give the **Name of the new CA** (1), check the zones, type the old name to confirm (2), and press **Replace the CA** (3).

   ![The window that replaces the CA. Highlighted: 1, Name of the new CA; 2, the field to type the old name; 3, Replace the CA.](images/internal-ca-replace.webp)

2. Install the new root on every device.
3. In the card of the old root, press **Switch the names to** with the new CA's name. A device without the new root is warned from then on.

   ![The card of the old root. The button Switch the names is highlighted.](images/internal-ca-switch.webp)

4. Remove the old root from every device. Then press **Remove the old root…**, tick **Removed everywhere** (1), type its name (2) and press **Remove the root** (3).

   ![The window that removes the old root. Highlighted: 1, Removed everywhere; 2, the field for the name; 3, Remove the root.](images/internal-ca-remove.webp)

A name that stays on the old root is not renewed, and stops working when its certificate ends. The CA can be replaced again only after the old root is removed.

**Remove this CA…** is refused while a domain is served with the CA, and the active CA is also kept while you have private names.

## When ServerDock waits for you

**A server was enrolled again**, or ServerDock was restored from a backup (then every server that had a certificate waits). Nothing is signed for it until you confirm it under **Settings › Certificates**, where you see when and from where it was enrolled. Confirm only if the machine that enrolled is yours: whoever holds it gets certificates your devices accept.

![The box Confirm web1. The button Confirm web1 is highlighted.](images/internal-ca-confirm-server.webp)

**ServerDock was restored from a backup.** Nothing is signed until you confirm that the CA is still the one your devices trust: compare the fingerprint with the root on a device. A backup from before a replacement brings back the old CA. If the fingerprints differ, replace the CA and install the new root. Each server is confirmed on its own, after this.

![The box after a restore. The button Confirm Home network is highlighted.](images/internal-ca-restored.webp)

**A server serves a certificate ServerDock does not know of**, and it is still valid for more than 30 days. It is not signed over, and you get an alert. To replace it, use the internal CA on the domain's **Certificate** page.
