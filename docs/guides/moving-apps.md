# Move an app to another server

A move makes a new app on the other server, stops the old one, copies its volumes and switches to the new one. The old app and its volumes are kept until you delete them, so that you can go back. The plan of a move (`moves.plan`) lists what blocks it before anything changes.

## Domains

The app's domains go with it. Before anything stops, the new server answers them with the maintenance page. After the switch the old server does the same until ServerDock sees that DNS has changed. No domain is called moved before that.

| The name | What happens | Visitors wait |
|---|---|---|
| Certificate proved over DNS | ordered on the new server before the switch | until DNS has changed |
| Automatic certificate over HTTP | can only be ordered once the name points to the new server | until DNS has changed and the certificate is there |
| Certificate you uploaded, moving to the panel's server | the stored one is used | until DNS has changed |
| Certificate moving to a connected server | the move is refused unless that server already holds a certificate for the name (see below) | until DNS has changed |
| Name behind a tunnel | the new server needs a tunnel in the same Cloudflare account | until the record has changed |

A wildcard cannot be moved yet.

**Own certificates.** A key never leaves the server it was made on. ServerDock cannot yet make a certificate on a server before the app is there, so to move such an app to a connected server, switch the name to an automatic certificate or remove it first.

**DNS check on a connected server.** It lets that server get certificates for every name below the checked one, and a server keeps a certificate even if the move fails. The move lists the names of apps on other servers that this covers, and you send the list back (`accept_names`).

**DNS records.** ServerDock changes a record it made itself, after the new server answers the name. Enter the new server's address in Settings > DNS first. A record you made yourself is never touched: change it after the switch. The old server answers such a name until ServerDock sees the change, at most 48 hours. A name behind Cloudflare whose record is yours keeps the full 48 hours, because nothing shows when it changed.

ServerDock looks at the records after the move, after a restart of its own server's apps, once a day, and when you check the domain. It has no timer of its own for this.

While a record it made does not point at the new server, the old server keeps answering, and neither of the two apps can be deleted. The moved app cannot be deleted while it has the domains and the old one is kept.

## Go back

**Go back** deploys the old version again on its kept data and takes the domains back the same way. What was changed on the new server since the move stays there.

- A volume you removed by hand on the old server stops it. ServerDock does not put an empty one in its place.
- **Limit:** Go back needs the old server to be the same enrollment as when you moved. If that machine was enrolled again, also the same machine, Go back is refused: there is no way yet to confirm it anew. Its volumes stay on it.
