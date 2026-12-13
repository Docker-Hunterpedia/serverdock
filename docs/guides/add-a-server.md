# Add a server

ServerDock can watch more than one server. The main server (the **hub**) runs the panel; every other server runs `serverdock agent`, which dials out to the hub, so it opens no port. In this version a remote server is **read-only**: the panel can show its containers' logs. Deploying to it comes later (roadmap, Phase 2).

Each server gets its own identity: a one-time **enrollment token** is used once to get a client certificate for that one name. The key never leaves the server. ([ADR 0027](../decisions/0027-server-enrollment.md) explains the design.)

## 1. Turn on the agent listener on the hub

Remote agents are off by default. Start the hub with an address for agents and the names agents will dial:

```sh
serverdock server … --agent-listen :7443 --agent-san hub.example.com
```

Open port 7443 (TCP) to the servers you will add. The hub prints its CA fingerprint at start; it is also in `DATA/pki/ca.fingerprint`.

## 2. Add the server in the panel

Go to **Settings › Servers** and choose **Add server**. Give it a name (letters, digits, `_ . -`, at most 64; `local` is reserved) and how long the token may wait (1 hour by default). You confirm with two-factor.

The panel shows the token and the command to run **once**. Copy it before you close the dialog; if you lose it, add the server again for a new token.

Prefer the console? With ServerDock **stopped**, `serverdock servers add NAME --server wss://hub.example.com:7443/agent/connect` prints the same thing. (The running server holds the database, so `add` and `revoke` from the console need it stopped; `serverdock servers list` works at any time.)

## 3. Enroll the new server

On the new server, with the `serverdock` binary installed, run the command you copied. It looks like this:

```sh
umask 077
T=$(mktemp) && cat > "$T" <<'EOF'
sde_…
EOF
serverdock agent enroll --server 'wss://hub.example.com:7443/agent/connect' --ca-fingerprint 'sha256:…' --enroll-token-file "$T"
rm -f "$T"
```

The token goes through a new private file (`mktemp`), never the command line (which other users can see). Pasted into an interactive shell, the token is kept in the shell's history; it works once and expires, but if enrollment fails before using it, clear it (`history -c` in bash) or revoke the server. Enrollment writes `DATA/identity/agent.key` and `agent.crt` (the folder is 0700).

Then start the agent; the name comes from the certificate:

```sh
serverdock agent --server 'wss://hub.example.com:7443/agent/connect' --ca-fingerprint 'sha256:…'
```

Settings › Servers shows it as **Connected**.

## Revoke or replace

- **Revoke** in Settings › Servers (or `serverdock servers revoke NAME` with the hub stopped) closes the server's connection at once and refuses its certificate from then on.
- **Re-enroll** (a lost key, a rebuilt machine): add the same name again and tick **Re-enroll**. Whoever uses that token takes the name over, so treat it like a password. Run the enroll command with `--force` on the server; its old identity is kept if the new enrollment fails. A running agent picks up the new identity at its next connection attempt (within about 10 minutes; restart it to connect at once).
- Certificates last one year. Settings › Servers shows the date; re-enroll before it passes (automatic renewal is planned).

## When it fails

| Message | What to do |
|---|---|
| `the hub refused the enrollment (401: …)` | The token is used up, expired or mistyped: add the server again for a new one |
| `hub certificate not trusted` | Check `--ca-fingerprint` and `--server` |
| `the hub's answer was lost, so the token is probably used up` | Add the server again (with **Re-enroll** if it now shows as enrolled) and run the command again |
| `this server is already enrolled … pass --force` | The server already has an identity; add `--force` only if you mean to replace it |
| `the hub refused this server's certificate` | It was revoked, re-enrolled elsewhere, or expired: re-enroll |
| `ServerDock is running; use Settings > Servers` | Use the panel, or stop the hub to use the console |

## Moving off the shared agent token

The shared agent token (`SD_AGENT_TOKEN`, `DATA/agent.token`, `--agent-token-file`) was removed. For each server that used it: add the same name here (Settings › Servers › Add server), run the printed command on that host, then restart the agent without the token. The order is free: a hub that already supports enrollment accepts both until you upgrade. The server's `--agent-token-file` flag is ignored for one release (one warning at start), and `serverdock doctor` lists a leftover flag, variable or file. An agent with no identity exits with code 78 and says to run `serverdock agent enroll`.
