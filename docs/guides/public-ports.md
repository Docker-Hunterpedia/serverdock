# Public ports and database access from outside

A service on a domain goes through the proxy. A public port does not: it forwards TCP or UDP straight to the app, without the proxy's logins and protection. Open one only for what cannot use a domain (a game server or MQTT, for example), and prefer a list of addresses to "everyone".

There are two things here:

- **Ports of an app:** on the app's page, under **Networking**, in **TCP and UDP ports**.
- **Database access from outside:** on the database's page, under **Access from outside**.

The card **Public port** on the same part of the app's page is something else: it puts a web app on a port of the server's address.

**You need:** an administrator. For a database, a signed-in administrator (API tokens cannot), and a password of at least 20 characters.

**It takes** about 5 minutes.

## Open a port of an app, step by step

### 1. Open your app

In the menu, press **Projects**, then your project, then the card of the app. The picture shows the **Grid** tab of the project **shop**: press **web** (highlighted).

![The project shop with its apps. Highlighted: the card of the app web.](images/public-ports-1-open.webp)

### 2. Go to Networking

Press **Networking** in the list at the right side. The page scrolls to that part.

![The page of the app web with the link Networking highlighted.](images/public-ports-2-part.webp)

### 3. Choose the protocol and the ports

Scroll to **TCP and UDP ports**, then **Open a port**:

- **Protocol** (1): **TCP** or **UDP**.
- **Port on this server** (2): 1024 to 65535. Not one that ServerDock, SSH or another app uses.
- **Port of the app** (3): where the app listens inside its container. Not its web port over TCP.

![The form Open a port. Highlighted: 1, Protocol; 2, Port on this server; 3, Port of the app.](images/public-ports-3-ports.webp)

### 4. Choose who may connect, and open

Under **Who may connect** (1), keep **Only these addresses** and write one address or range per line in **Addresses or ranges** (2), at most 50. Press **Open port** (3).

![The form Open a port. Highlighted: 1, Who may connect; 2, Addresses or ranges; 3, Open port.](images/public-ports-4-who.webp)

### 5. Confirm

Read the question: the change applies now, without a deploy. Press **Open port**.

![The question Open TCP 1883 on shop/web, with the button Open port highlighted.](images/public-ports-5-confirm.webp)

### 6. Check that it is open

The port is listed with its state. Only **Open** means that it accepts connections. Press **Change** to change it, or **Activity** to see who tried it lately.

![The list of ports with TCP 1883, open, highlighted.](images/public-ports-6-state.webp)

Your program then connects to your server's address on that port.

## Close a port

Press **Close**, then **Close port**. The port is removed and its open connections are cut.

![The question Close TCP 1883, with the button Close port highlighted.](images/public-ports-7-close.webp)

The same from a terminal or a script: the API actions `ports.set` and `ports.close`.

## Let a program outside reach a database, step by step

PostgreSQL, MySQL, Redis, MongoDB and ClickHouse databases can be reached over TLS (an encrypted connection) from a list of addresses, **never from everyone**. Only a signed-in administrator can open one; API tokens cannot. The password must have at least 20 characters, and for MySQL root's too. Apps on the same server do not need any of this.

### 1. Open the database

In the menu, press **Databases** (1), then the database (2).

![The page Databases. Highlighted: 1, Databases in the menu; 2, shop/db.](images/public-ports-9-databases.webp)

### 2. Set up access

On the card **Access from outside**, press **Set up access**.

![The card Access from outside, off, with the button Set up access highlighted.](images/public-ports-10-setup.webp)

### 3. Fill in the three fields

- **Port on this server** (1): 1024 to 65535.
- **Addresses that may connect** (2): one per line, none wider than /16 (IPv6: /32), at most 50.
- **Names your program connects to:** host names or IP addresses of this server, one per line. The certificate is made for them (for MySQL, the first one goes into the connection string).

Then press **Check** (3). Nothing is opened yet.

![The form for access from outside. Highlighted: 1, Port on this server; 2, Addresses that may connect; 3, Check.](images/public-ports-11-form.webp)

### 4. Accept what runs with the password

**Before it opens** lists every command or job that runs with the database's password. Tick each line (1), press **Open access** (2), and confirm. The check can take 30 seconds.

![The list Before it opens with one ticked line. Highlighted: 1, the tick box; 2, Open access.](images/public-ports-12-check.webp)

Before the port opens, ServerDock signs in without a password and with a wrong one, and both must be refused. It also reads the database's list of users (for MySQL as root, which must be able to sign in over the network) and refuses one without a password.

### 5. Connect your program

The card shows the port and the connection string. The password is not in it: it is in the variable named above the string, on the service's **Environment** tab. Press **Copy** (1) to copy the connection string, then **Download certificate authority** (2).

![The card with the open port and the connection string. Highlighted: 1, Copy; 2, Download certificate authority.](images/public-ports-13-opened.webp)

Give the certificate file to your program only; do not install it into the system's trust store. Never switch certificate checking off (`sslmode=require`, `--insecure`, `tlsInsecure`, `verificationMode` none, and MySQL's `--ssl-mode=REQUIRED` or `PREFERRED`, which is what the `mysql` command does unless told otherwise): then anyone on the way can read the password.

MySQL is the exception: ServerDock passes its connections through, so MySQL's own certificate and authority are used. Download that database's file (`serverdock-mysql-ca.pem`), and again after a restore or an upgrade. Clients check the authority, not the server's name.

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

## Close the access

Press **Close access** on the card, then **Close access** again. The port is removed and its open connections are cut. Apps on this server are not affected.

![The question Close access to shop/db, with the button Close access highlighted.](images/public-ports-14-close.webp)

## After ServerDock's state is restored

A state restore removes database access: open it again. Public ports of apps come back **Held**, closed until an administrator presses **Confirm** on each. On a new host the certificate authority is new, so clients need the new file.

![A held port with the button Confirm highlighted.](images/public-ports-8-held.webp)

## If something goes wrong

| What you see | What to do |
|---|---|
| **Closed**, with a reason | Fix the reason, then press **Try again**. |
| A port that another program holds | It stays closed until you set it again. Choose another port. |
| **A database is never opened to everyone.** | Write the addresses that need it. |
| **Access was not opened.** | Tick every line under **Before it opens**. |
| **Unknown** | The server could not be asked. Press **Refresh**. |

## Good to know about app ports

- Every deploy cuts the open connections of the port, and so does a restart or update of ServerDock. Clients must reconnect.
- If the app has several copies, traffic goes to one copy, the first that runs.
- Visitors behind one shared address (a proxy, an office, a mobile carrier) share its limit: 32 connections on one port and 64 over all ports.
- A list of ranges that add up to every address is refused; a list that leaves out only a few addresses is accepted and is as open as "everyone".
- There are 300 places for app connections. When all are taken, an idle connection can be cut to let another app or visitor in.
- About 400 stalled connections put the whole host's TCP memory under pressure, so other sites get slower too.
- Ports 32768 to 60999 are also used by outgoing connections.

### Known limits under attack

- An attacker with hundreds of addresses (one IPv6 /48 is enough) on about 10 ports can cut most quiet TCP connections once all places are taken.
- On UDP, a client that answered and sent something within the last second is never dropped. A flood of forged senders can still cut up to 64 clients that were silent for longer.
- 8 or more real addresses can hold every place of one UDP port and keep new clients out.

## Good to know about database access

ServerDock checks the password again after every start of the database's container, after a restore and after a data switch. Changes made inside a running database (new users, a changed `pg_hba.conf`, Redis ACL) stay unseen until the next of these checks. A database that lets such a sign-in in has its access removed, and you are told.

The port reaches the database, not one user of it. Every account that may sign in from the server's own network can be used from the listed addresses: for MySQL `root@'%'` with all rights, and any account whose host part fits, such as `'x'@'172.%'`. A short password on such an account still passes the check, so give every account a long one, or remove it.

A database port takes 20 connections in all, and 10 from one address: visitors behind one shared address share those 10. A connection has 10 seconds to set up TLS, for MySQL until the server has answered the sign-in, and only 2 from one address (5 on one port) may be doing that at the same moment. A client that opens many connections at once has some refused and must try again. When the database closes a connection, the port closes it too.

The listed addresses are trusted that far: three of them together can stop new database connections from being made, and two can fill the port. List only addresses you trust. If you gave MySQL your own certificate with intermediate certificates, a listed address can also hold connections open for longer than 10 seconds without finishing TLS. MySQL's own certificates do not have this.

While access is open:

- Changes that run something with the database's password (command, variables, files, source, another image, promote, every rollback, deploy commands, one-off and scheduled tasks) need a signed-in administrator.
- Upgrades of the database, their undo and data switches are refused: close the access first.
- A deploy of the same image tag by a token with write scope is still allowed, although the registry may have moved the tag. Pin a digest if that matters.
- After a restore that failed or was cut off, the port opens again once the check passes, even though the data may be only half restored. Look at the database before you rely on it.

## The certificate authority

There is no rotation of ServerDock's authority. To replace it, delete `ports-ca/ca.pem` in ServerDock's data folder, restart ServerDock and give your clients the new file.
