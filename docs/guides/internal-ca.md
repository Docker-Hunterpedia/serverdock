# HTTPS for private names: the internal CA

No public authority certifies a name such as `wiki.corp.internal`. ServerDock can be its own certificate authority (CA) for such names. A device accepts them only after you installed the CA's root certificate on it. ServerDock cannot install it, or see whether it is there.

If everyone who uses your app can use a public domain name, use that instead: it needs nothing on any device.

## Which names it is for

A CA has one to ten **zones**, and signs only names inside them.

- Names ending in `.internal`, `.home.arpa`, `.lan` or `.local` can be served **only** this way, and only inside a zone.
- A domain of your own can be a zone too, for example `home.example.com`.
- A public ending such as `com` or `co.uk` is refused, and so is a zone that holds the panel's address.
- **Wildcards are not supported**, private or not: each name gets its own certificate.

Prefer a zone of your own such as `corp.internal`. A bare ending such as `lan` covers every `.lan` name on any network your devices join. `.local` names are looked up by multicast DNS, which not every device does the same way.

The zones cannot be changed afterwards. To change them, replace the CA.

## Make it and use it

1. **Settings > Certificates > Make an internal CA.** Give a name (devices show it) and the zones.
2. **Download the root certificate** there and note its SHA-256 fingerprint.

   ![The Internal CA card with its zone, fingerprint, served domain and the Download the root certificate button.](images/internal-ca-card.webp)

3. Add the domain to your app (**Domains > Add domain**). ServerDock makes no DNS record for a private name.
4. On the domain's **Certificate** page choose **A certificate of the internal CA**. The app's server makes the key, which never leaves it, and ServerDock signs for that one name.

The app can run on the panel's server or on an enrolled one; an enrolled server needs a current agent.

Making the CA and signing need a signed-in session. API tokens cannot do either.

## What a device or phone needs

1. **It finds the server by name.** Add a record for the name in your router or your own DNS server, pointing at the app's server. A phone has no hosts file to edit. A phone's private DNS, a VPN or a browser's secure DNS can go past your router's records.
2. **It reaches the server** on port 443: the same network, or a VPN.
3. **It has the root.** Copy the file to the device and compare the fingerprint it shows with the one in ServerDock before you accept it.

| Device | How |
|---|---|
| iPhone, iPad | Open the file and install the profile in Settings. **Then** switch it on under General > About > Certificate Trust Settings. Without the second step nothing changes. |
| Android | In Settings, search for "CA certificate" and install it from the file. Browsers accept it; many apps do not. |
| Windows | Open the file > Install Certificate > Local Machine > "Trusted Root Certification Authorities". |
| macOS | Add it to the System keychain in Keychain Access, open it, and under Trust choose "Always Trust". |
| Debian, Ubuntu | Copy it to `/usr/local/share/ca-certificates` and run `update-ca-certificates`. Browsers may need it imported too. |
| Firefox | Settings > Privacy & Security > View Certificates > Authorities > Import, and trust it for websites. |

## Before you rely on it

- Installing the root means trusting this panel as it was when the CA was made. Nobody can check afterwards that the root's key was really thrown away.
- **These certificates cannot be revoked.** If the panel's server was taken over, **remove the root from every device**. If a server holding one of the certificates was taken over, its key keeps working for that name until the certificate ends, and removing the root is the only way to stop it sooner.
- The key that signs is stored encrypted on the panel's server, and is part of its state backups.
- **Trust the root for websites only, where the device lets you choose.** If the panel's server was taken over, its key could also sign programs. Some tools, such as Java's `jarsigner` and scripts that use OpenSSL, would accept that signature if they trust this root. Do not add it to a list of authorities used to check software or updates.

## Renewal

A certificate lasts 90 days. The daily run signs a new one 30 days before the end, and tries a server that is away again each day. You are warned 14 days before a certificate ends. The CA lasts five years; you are warned 90 days before it ends. No certificate lasts longer than its CA.

## Replace or remove the CA

**Replace** makes a new CA beside the old one, which signs no more. Then:

1. Install the new root on every device.
2. Press **Switch the names**. A device without the new root is warned from then on.
3. Remove the old root from every device, then from the list (tick **Removed everywhere** and type its name).

A name that stays on the old root is not renewed, and stops working when its certificate ends.

**Remove** is refused while a domain is served with the CA, and the active CA is also kept while you have private names.

## When ServerDock waits for you

- **A server was enrolled again,** or ServerDock was restored from a backup (then every server that had a certificate waits). Nothing is signed for it until you confirm it under Settings > Certificates, where you see when and from where it was enrolled. Confirm only if the machine that enrolled is yours: whoever holds it gets certificates your devices accept.
- **ServerDock was restored from a backup.** Nothing is signed until you confirm that the CA is still the one your devices trust: compare the fingerprint with the root on a device. A backup from before a replacement brings back the old CA. If the fingerprints differ, replace the CA and install the new root. Each server is confirmed on its own, after this.
- **A server serves a certificate ServerDock does not know of**, and it is still valid for more than 30 days. It is not signed over, and you get an alert. To replace it, use the internal CA on the domain's Certificate page.
