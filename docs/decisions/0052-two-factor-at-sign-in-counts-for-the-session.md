# 0052 — Two-factor at sign-in counts for the whole session

**Status:** accepted. **Date:** 2026-12-27. **Who decided:** the maintainer. **Changes:** the "fresh two-factor" rule of [0010](0010-panel-tls-and-auth.md) and of the decisions that build on it.

**Context.** Every sign-in already needs a second factor: an authenticator code, a recovery code or a passkey. On top of that, every sensitive or destructive action asked for a code again when the last one was more than 5 minutes old. In daily use that meant a prompt for deploys of held apps, domains, DNS records, secrets, terminals and deletes, several times in one sitting. The maintainer judged this a bad experience that protects too little.

**Decision.**

1. The two-factor step of the sign-in counts for the whole session: at most 7 days, and 12 hours without use. Neither limit changes. No action asks for another code, with two exceptions.
2. **Changing how one signs in, who administers, or who can read the server's keys** asks for a code given in the last 5 minutes: `auth.password_change`, `auth.passkey_register_begin`, `auth.passkey_register`, `auth.passkey_remove`, `auth.recovery_regenerate`, `auth.totp_reenroll_begin`, `auth.totp_reenroll_confirm`, `auth.totp_reenrol_dismiss`, `members.set_role` (a second administrator can remove the first), `panel.set_domain` (the panel's domain is where people sign in and what passkeys are bound to) and `state.set_passphrase` (whoever chooses the passphrase can open the state archives, which hold the keys and every authenticator seed). So an open session alone cannot take the account or the server over. A sign-in counts as a code for 5 minutes, so in that time only the session is needed; a password change also needs the current password.
3. **A shell on the server** (`terminal.open_host`, [0047](0047-shell-on-the-server.md)) still takes its own one-time code each time.
4. The actions of point 2 carry `RecentCode`, pinned in `internal/actions/pinned.go`: one cannot be registered without it, no other action may set it, and a test lists them.
5. An actor holds two times: until when the two-factor sign-in counts (the session's end) and until when a recent code counts (`sessions.mfa_fresh_until`, as before). A queued job stores only the first. No migration: sessions open at the update carry on.
6. Nothing else changes. API tokens, AI clients and webhooks are refused what they were refused before. The audit intent is still written first, destructive actions still need the exact name typed, roles, scopes, CSRF and `Origin` checks stay, and the 5th wrong code still ends the session. The refusal keeps the code `mfa_required`.

**Consequences.**

- **This is weaker.** Somebody with an open session (a stolen cookie, an unlocked computer, a script running in the panel) can now, with no code: deploy, read secrets and database rows, open a terminal in an app, delete apps, data and backups (the names are on the screen to type), change domains, access rules and alert channels, restart the server and install its updates, create API tokens and invite members.
- **Backup targets.** Such a session can point a backup target at storage of its own and have backups sent there, app data included. A state archive sent off the server stays encrypted with the owner's passphrase, and only one recorded as strong is uploaded.
- **The IP allowlist** can be changed to lock the owner out. `serverdock access reset` on the server's console undoes it.
- **API tokens** made in such a session last up to 365 days and survive sign-out.
- **With `--bind-root`,** a session can mount the host folders under it into an app without a code.
- A session opened on the IP address keeps all its rights until it ends, also after the panel domain is trusted. It cannot enter a new code there.
- Sessions open at the update get these rights at once.
- What still limits it: the session cookie is `HttpOnly` and `SameSite=Strict`, unsafe requests need the CSRF header and the exact `Origin`, the panel IP allowlist, the session list with sign-out, the audit log, the alerts, and the typed names.
- A session is now worth as much as its password and second factor together, except for what point 2 lists. Sign out on shared computers, and end sessions you do not know under Settings › Security.
- A queued job runs as long as the sign-in that queued it counts, not only for 5 minutes. A delete that waits behind other work, or across a restart, now runs where it used to ask again. Revoking the session, the 5th wrong code, the 20-session limit, a change of the panel's name and `admin reset` cancel or refuse it. A password or authenticator change stops queued jobs, not running ones. Signing out and the 12-hour idle limit stop nothing, as before.
- Push subscriptions are dropped at sign-out and revoke; only a session that expires leaves its own. Adding a browser no longer asks for a code.

**Alternatives.**

- A longer window, such as one hour: fewer prompts, not none, and one more number to explain.
- A setting to choose: two behaviours to test and document, and the strict one would rarely be turned on. It can be added later without changing the stored data.
