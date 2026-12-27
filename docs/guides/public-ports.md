# Public ports and database access from outside

A service on a domain goes through the proxy. A public port does not: it forwards TCP or UDP
straight to the app, without the proxy's logins and protection. Open one only for what cannot
use a domain, and prefer a list of addresses to "everyone".

## Ports of an app

Open them under the service's settings, or with `ports.set`; close them with `ports.close`.

![The TCP and UDP ports card, with the protocol, both port numbers, who may connect and the Open port button.](images/public-ports-open.webp)

- Every deploy cuts the open connections of the port, and so does a restart of ServerDock.
  Clients must reconnect.
- Visitors behind one shared address (a proxy, an office, a mobile carrier) share its limit:
  32 connections on one port and 64 over all ports.
- A list of ranges that add up to every address is refused; a list that leaves out only a few
  addresses is accepted and is as open as "everyone".
- There are 300 places for app connections. When all are taken, an idle connection can be cut
  to let another app or visitor in.
- About 400 stalled connections put the whole host's TCP memory under pressure, so other
  sites get slower too.
- A port that another program holds stays closed until you set it again. Ports 32768 to 60999
  are also used by outgoing connections.

### Known limits under attack

- An attacker with hundreds of addresses (one IPv6 /48 is enough) on about 10 ports can cut
  most quiet TCP connections once all places are taken.
- On UDP, a client that answered and sent something within the last second is never dropped.
  A flood of forged senders can still cut up to 64 clients that were silent for longer.
- 8 or more real addresses can hold every place of one UDP port and keep new clients out.

## Database access from outside

PostgreSQL, MySQL, Redis, MongoDB and ClickHouse databases can be reached over TLS from a list
of addresses (never from everyone). Only a signed-in administrator
can open one; API tokens cannot. The password must have at least 20 characters, and for MySQL
root's too.

![The Access from outside card of a database with an open port, the allowed address and the connection string without the password.](images/public-ports-database.webp)

Before the port opens, ServerDock signs in without a password and with a wrong one, and both
must be refused. It also reads the database's list of users (for MySQL as root, which must be
able to sign in over the network) and refuses one without a password. It checks again after every start of the database's container, after a
restore and after a data switch. Changes made inside a running database (new users, a changed
`pg_hba.conf`, Redis ACL) stay unseen until the next of these checks. A database that lets
such a sign-in in has its access removed, and you are told.

The port reaches the database, not one user of it. Every account that may sign in from the
server's own network can be used from the listed addresses: for MySQL `root@'%'` with all
rights, and any account whose host part fits, such as `'x'@'172.%'`. A short password on such
an account still passes the check, so give every account a long one, or remove it.

A database port takes 20 connections in all, and 10 from one address: visitors behind one
shared address share those 10. A connection has 10 seconds to set up TLS, for MySQL until the
server has answered the sign-in, and only 2 from one address (5 on one port) may be doing that
at the same moment. A client that opens many connections at once has some refused and must try
again. When the database closes a connection, the port closes it too.

The listed addresses are trusted that far: three of them together can stop new database
connections from being made, and two can fill the port. List only addresses you trust.
If you gave MySQL your own certificate with intermediate certificates, a listed address can
also hold connections open for longer than 10 seconds without finishing TLS. MySQL's own
certificates do not have this.

While access is open:

- Changes that run something with the database's password (command, variables, files, source,
  another image, promote, every rollback, deploy commands, one-off and scheduled tasks) need a
  signed-in administrator.
- Upgrades of the database, their undo and data switches are refused: close the access first.
- A deploy of the same image tag by a token with write scope is still allowed, although the
  registry may have moved the tag. Pin a digest if that matters.
- After a restore that failed or was cut off, the port opens again once the check passes, even
  though the data may be only half restored. Look at the database before you rely on it.

### After ServerDock's state is restored

A state restore removes database access: open it again. Public ports of apps come back held,
closed until an administrator confirms each. On a new host the certificate authority is new, so
clients need the new file.

### The certificate authority

Download it on the database page (`serverdock-ca.pem`). Give it to the client only; do not
install it into the system's trust store. Never switch certificate checking off
(`sslmode=require`, `--insecure`, `tlsInsecure`, `verificationMode` none, and MySQL's
`--ssl-mode=REQUIRED` or `PREFERRED`, which is what the `mysql` command does unless told
otherwise): then anyone on the
way can read the password.

MySQL is the exception: ServerDock passes its connections through, so MySQL's own certificate
and authority are used. Download that database's file (`serverdock-mysql-ca.pem`), and again
after a restore or an upgrade. Clients check the authority, not the server's name.

| Engine | How the client gets the file |
|---|---|
| PostgreSQL | `sslrootcert=serverdock-ca.pem` is in the connection string (libpq 16 or later) |
| Redis | `redis-cli --tls --cacert serverdock-ca.pem`. redis-py reads `ssl_ca_certs` from the connection string; other libraries take the CA file in their own TLS settings, so remove it from the string there (go-redis refuses a string that has it) |
| MySQL | `mysql --ssl-mode=VERIFY_CA --ssl-ca=serverdock-mysql-ca.pem`; the `mysql` command takes no connection string. MySQL Shell takes the string shown |
| MongoDB | `tlsCAFile=serverdock-ca.pem` is in the connection string |
| ClickHouse | `clickhouse-client --config-file client.xml`, see below |

ClickHouse's connection string cannot name the file. `client.xml`:

```xml
<config><openSSL><client>
  <caConfig>serverdock-ca.pem</caConfig>
  <loadDefaultCAFile>false</loadDefaultCAFile>
  <verificationMode>strict</verificationMode>
  <invalidCertificateHandler><name>RejectCertificateHandler</name></invalidCertificateHandler>
</client></openSSL></config>
```

There is no rotation of ServerDock's authority. To replace it, delete `ports-ca/ca.pem` in ServerDock's
data folder, restart ServerDock and give your clients the new file.
