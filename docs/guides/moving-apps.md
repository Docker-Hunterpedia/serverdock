# Move an app to another server

A move makes a new app on the other server, stops the old one, copies its volumes and switches to the new one. The old app and its volumes are kept until you delete them, so that you can go back. The plan of a move (`moves.plan`) lists what blocks it before anything changes.

Open the app, then **Settings**, and choose to move it. Pick the server, press **Show the plan** and read what goes, what stays and what blocks it. The move has a page of its own, where you can stop it until the switch. A database made by ServerDock cannot be moved or copied: ServerDock runs those on its own server only.

## Domains

The app's domains go with it. Before anything stops, the new server answers them with the maintenance page. After the switch the old server does the same until ServerDock sees that DNS has changed. No domain is called moved before that.

| The name | What happens | Visitors wait |
|---|---|---|
| Certificate proved over DNS | ordered on the new server before the switch | until DNS has changed |
| Automatic certificate over HTTP | can only be ordered once the name points to the new server | until DNS has changed and the certificate is there |
| Certificate you uploaded, moving to the panel's server | the stored one is used | until DNS has changed |
| Certificate you uploaded, moving to a connected server | the move is refused (see below) | |
| Private name, or a certificate made on the server | the move is refused (see below) | |
| Name behind a tunnel | the new server needs a tunnel in the same Cloudflare account | until the record has changed |

A wildcard cannot be moved yet.

**Certificates that stay.** A key never leaves the server it was made on, and ServerDock signs nothing on a server before the app is there. So a move to another server is refused for:

- a **private name** ([internal CA](internal-ca.md)), and a name with a **certificate made on the server** from your own authority's request: remove the name, move the app, add it again and sign it there;
- a name with a **certificate you uploaded**, moving to a connected server: switch it to an automatic certificate first, or remove the name, move the app and add it again.

The exception is a server that still holds a usable certificate for the name, as the old server does when you go back: not ended, installed since that server was enrolled, and, from the internal CA, of the authority that signs now and not waiting for your confirmation after a restore. Its agent has to be current: otherwise the plan says to upgrade it.

**DNS check on a connected server.** It lets that server get certificates for every name below the checked one, and a server keeps a certificate even if the move fails. The move lists the names of apps on other servers that this covers, and you send the list back (`accept_names`).

**DNS records.** ServerDock changes a record it made itself, after the new server answers the name. Enter the new server's address in Settings > DNS first. A record you made yourself is never touched: change it after the switch, then press Check on the domain. The old server answers such a name until ServerDock sees the change, at most 48 hours; its page is taken down at the next look after that, at the latest with the daily run. A name behind Cloudflare whose record is yours keeps the full 48 hours, because nothing shows when it changed.

ServerDock looks at the records after the move, after a restart of its own server's apps, once a day, and when you check the domain. It has no timer of its own for this.

While a record it made does not point at the new server, the old server keeps answering, and neither of the two apps can be deleted. The moved app cannot be deleted while it has the domains and the old one is kept.

## Go back

**Go back** deploys the old version again on its kept data and takes the domains back the same way, under the same rules: its plan lists each name, and what blocks one. If the projects cannot get their names back (`names_stay`), the domains go back all the same. What was changed on the new server since the move stays there.

- A volume you removed by hand on the old server stops it. ServerDock does not put an empty one in its place.
- **Limit:** Go back needs the old server to be the same enrollment as when you moved. If that machine was enrolled again, also the same machine, Go back is refused: there is no way yet to confirm it anew. Its volumes stay on it.

## Copy an app instead

On the same page choose **Copy it there; this one keeps running**. The other server gets a new app with the same version, settings and volumes, and the original is not stopped or changed.

- **Both run from then on,** with the same variables. A worker in the copy takes jobs from the same queues and can send the same mail twice. The plan asks you to confirm that.
- **Secrets:** copy them too, or leave them out and get a list of their names to fill in.
- **Volumes are read while the original writes to them,** so files that change at that moment may not fit together. The plan asks you to confirm that too.
- **Not copied:** domains, public ports and the schedules of volume backups.

A copy also shows how long a move would take, because the volumes travel the same way.
