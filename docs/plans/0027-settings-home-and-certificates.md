# Plan 0027: Settings home, section pages and stored certificates

**Status:** APPROVED (reviewer, 2026-12-11). Revision 1; the six review round 1 items are resolved and checked against D4, D6, D7, D9, D12 and the step 2, 6 and 7 tests (see "Review round 1" at the end). The maintainer's decisions on Q1–Q6 are recorded in §10.

**Author:** planner (AI) · **Date:** 2026-12-11

**Source:** the maintainer asked for a Settings redesign with sub-pages: "to be more clear, not 2 sidebars, and make everything clear". He later asked for Certificates as a section of its own, with certificates uploaded once and then chosen by domains. **On 2026-12-11 the maintainer approved:**
- the mockups;
- sidebar **variant A**;
- the Backups/Updates regrouping;
- the certificates server change, including the one-way migration and the key re-sealing.

**Mockups (binding for layout and wording):** [`docs/design/settings/`](../design/settings/index.html)
- `01-settings-home.html`: the home. Only variant A is built; variant B is not.
- `02-security-subpages.html`: the Security sub-pages.
- `03-backups-and-housekeeping.html`: Backups and Housekeeping.
- `04-phone.html`: the phone layouts.
- `06-certificates.html`: stored certificates. There is no 05.
- `index.html`: the URL map and the list of what moves where. **That map is part of this plan.**
- Where a mockup and `docs/ui.md` disagree, `docs/ui.md` wins.
- **One copy fix:** the Add dialog's name hint in 06 says "Letters, digits and dashes". Dots are allowed too, up to 253 characters (D6), because migrated certificates are named after their domain. The hint becomes "Lowercase letters, digits, dots and dashes."

**Roadmap items served** (`docs/roadmap.md`, Phase 1):
- "Accessible, phone-usable UI for all of the above": batches A and C.
- "Domains + automatic HTTPS (M4a)", the bring-your-own-certificate part: batches B and C. Uploaded certificates become reusable, which is what wildcard and Cloudflare Origin users need.

**Binding inputs:**
- `CLAUDE.md`, `docs/ui.md`, `docs/architecture.md` (footprint budgets).
- ADR 0004 (embedded Caddy), ADR 0010 (panel TLS and auth), ADR 0018 (self-update handover; a pre-migrate backup is made before migrating).
- Plan 0006 (M4a domains, uploaded certificates), plan 0016 (panel v2), **plan 0020** (D3: `/settings` redirects to Security; D9: state archives go to S3), and **plan 0025** (icon set, APPROVED).
- Code read in the `keep` worktree:
  - `web/src/routes/(shell)/settings/**`, including `+page.ts`: plan 0020 D3 **is already built**, and this plan removes it.
  - `lib/SettingsNav.svelte`, `lib/PasskeysSection.svelte`, `lib/overview.ts` (9 links into `/settings/...`), and `routes/.../domains/[domain]/certificate/+page.svelte`.
  - `internal/store/migrations/0006_domains.sql`: `domain_certificates` is keyed by `domain_id`. The trigger `domains_name_immutable` exists because the key's AAD holds the domain name.
  - `internal/domainstore/cert.go`: `keyAAD(name)` = `domain_certificates/<name>/key`; `PutCertificateTx`, `LoadCertificate`, `DeleteCertificate`.
  - `internal/domainstore/bootput.go`, which puts uploads to the agent at start.
  - `internal/deploy/domainactions.go`:
    - `domains.set_certificate` is Sensitive and admin-scoped.
    - `domains.use_automatic` uses `uploadGate` and deletes the certificate.
    - `setCertificate` puts the certificate under the route lock before the apply.
  - `internal/deploy/domainroutes.go`: `putUpload` puts by host name, and a refusal sets `cert_put_refused`.
  - `internal/secretbox/secretbox.go`: `AppColumns()` and `lostKeyHint`.
  - `internal/auth/adminreset.go`: `--forget-app-secrets` flags domains and deletes `domain_certificates`.
  - `internal/alerts/alerts.go`: `Certs()` keys alerts by `cert_expiring:<domain>`, and `CertDays` = 14.
  - `internal/actions/actions.go`: Risk, Scope, `Sensitive`, `SessionOnly`.
  - `cmd/serverdock/server.go`: the start order is migrate, then `secretbox.LoadOrCreate`, then the proxy.
  - `web/playwright.config.ts`: 8 projects.
  - `web/scripts/size-limits.mjs` (`BUDGET` 285,000 B).

**Numbering** (fixed by the coordinator, 2026-12-11): **ADR 0026** and migration **`0017_certificates.sql`**.

---

## 1. Goal

1. `/settings` becomes a home of grouped cards with live status. It takes one session-only read (`settings.summary`). The second sidebar goes away.
2. Every section is its own page with a breadcrumb. Long sections (Security, Backups) get sub-pages that are links, each with its own URL. Inline forms move into dialogs.
3. Every old URL and every old Security anchor still lands on the right place.
4. Uploaded certificates become **stored certificates**:
   - they have a name, are stored once, and are chosen by any app domain their SANs cover;
   - they have a list page, a detail page, Replace (which switches every domain using the certificate) and Delete (refused while the certificate is in use);
   - existing per-domain uploads migrate into them, and their keys are re-sealed.

## 2. Out of scope

- Sidebar variant B (not approved).
- Renaming a stored certificate. The name is set once; the AAD uses the id, so renaming could be added later.
- Downloading or showing a private key, ever.
- Listing Let's Encrypt certificates on the Certificates page. They stay on each domain.
- A stored certificate for the **panel** domain. It stays Let's Encrypt only, as today's schema requires.
- Generating a CSR or key in the panel, Cloudflare API integration, limiting a domain to Cloudflare's IP ranges, and renewing stored certificates automatically.
- Merging duplicate uploads during the migration: one certificate per domain row (Q4).
- **Dropping** the `domain_certificates` table and relaxing `domains_name_immutable`. Both wait for the next minor release (follow-up F1), so that one release can run with the old rows present.
- In-panel restore of state archives (plan 0020 keeps restore in the console).
- Any change to sign-in, setup or icons (plan 0025).

## 3. Design

### D1. Information architecture

The groups and sections follow `index.html` ("Groups and what moves where"):

| Group | Section | Route | Sub-pages |
|---|---|---|---|
| Account and security | Security | `/settings/security` | `/` Overview · `/sessions` · `/tokens` · `/passkeys` · `/sign-in` (Password and 2FA) · `/server` (This server) |
| | Sessions (card) | links to `/settings/security/sessions` | |
| | API tokens (card) | links to `/settings/security/tokens` | |
| Server and network | Panel address | `/settings/panel` | none |
| | HTTPS | `/settings/https` | none. Gains a link to Certificates. |
| | Certificates | `/settings/certificates`, `/settings/certificates/[name]` | list · detail |
| | Notifications | `/settings/notifications` | none |
| Apps and builds | Registries | `/settings/registries` | none |
| | Builds | `/settings/builds` | none |
| Backups and maintenance | Backups | `/settings/backups` | `/` Overview · `/storage` · `/archives` |
| | Updates | `/settings/updates` | none |
| | Housekeeping | `/settings/housekeeping` | none |

**Rule (recorded in `docs/ui.md`):** a section gets sub-pages only when it would otherwise scroll past about two screens at 1280×800.

### D2. Shell components (web only)

- **`lib/SettingsSection.svelte`** (new) renders:
  - the breadcrumb `<nav aria-label="Breadcrumb">`. Its first link is "Settings" with a back chevron, and the last item has `aria-current="page"`.
  - the `h1`, which takes focus on arrival as every page does today, and the description;
  - optional sub-page links.
  - On a phone (the one 900 px breakpoint), the breadcrumb becomes a 44 px back link labelled "Back to Settings" in the top bar. The section name moves into the bar, and a visually hidden `h1` ("Security: Sessions") keeps the heading and the focus target.
- **`lib/SubPages.svelte`** (new): `<nav aria-label="{Section} pages">` holding a list of links.
  - The current link has `aria-current="page"`, a 3 px underline and bold text.
  - Counts are written out as text ("Sessions 20").
  - A tab with a problem shows the error or warning icon plus hidden text "(problem)".
  - On a phone the list scrolls sideways, with a fade on the right edge, and the current link is scrolled into view on load.
  - **They are links, not ARIA tabs**, so Back, bookmarks and deep links work.
  - Each sub-page sets its own `<title>`: "Sessions · Security · Settings · ServerDock".
- **`lib/SettingsCard.svelte`** (new): a home card. The whole card is one link. The icon box and the chevron are `aria-hidden`. The status line is always a status icon plus words.
- **Removed:** `lib/SettingsNav.svelte` and the `setgrid` two-column layout in `settings/+layout.svelte`. The main sidebar keeps one "Settings" item, which is current for every `/settings/**` URL.

### D3. Forms move into dialogs

Every form moves into the existing **`FormDialog`**, which is full screen on a phone with actions pinned at the bottom. The focus trap, Escape and focus return already exist there. A label ending "…" still means a step-up follows. The forms that move:

| Today (inline) | After |
|---|---|
| Security › "Create a token" | A two-step dialog. Step 1: name, Access (Read / Write / Admin as radio choices, each with today's hint text), Expires (30/90/180/365 or Custom 1–365). Step 2: the token shown once, with Copy and "I have copied it". Closing clears it from memory. |
| Password, Authenticator re-enrol, Recovery codes | A dialog each. The fields, the step-up, "Keep API tokens" and the RecoveryCodes leave guard stay unchanged. |
| PasskeysSection "Add a passkey" | A button that opens the existing flow in a dialog. |
| Registries add/edit, Builds "Add a git token", Notifications "Add a channel" | A dialog each, with the same fields and validation. |
| Maintenance "Set / Change the backup passphrase" | A dialog on Backups › Overview. |
| Sessions "Sign out everywhere else" | Moves above the table and is renamed "Sign out all other sessions (N)". It keeps ConfirmDialog, with the text from mockup 02. |

API field names don't change. Labels change only in the UI: "Scope" becomes "Access".

### D4. Routes, redirects and links

The URL map in `index.html` is binding. Implementation:

- **`/settings`:**
  - delete `settings/+page.ts` (plan 0020 D3) and add `settings/+page.svelte` (the home);
  - update the D3 test in `shell.spec.ts`: `/settings` now shows the home, and Back doesn't loop;
  - plan 0020 is built, so this is a straight replacement. If 0020's branch is still open when step 2 starts, the implementer rebases onto it and removes D3 there.
- **Hash redirects.** SvelteKit's `load` can't read `url.hash`, so the redirects run with `goto(target, { replaceState: true })`. They run in `onMount`, which covers a full page load, **and in `afterNavigate`**. Without the second, an in-app link to `/settings/security#tokens-heading` from another page, or a hash change on the same page, would not redirect. One function, `redirectHash(url)`, serves both:
  - The Security Overview maps `#sessions-heading`, `#tokens-heading`, `#passkeys-heading`, `#panel-heading`, `#password-heading`, `#totp-heading` and `#codes-heading` to their sub-page. The last three keep their anchor on `/settings/security/sign-in`.
  - `/settings/backups#target` goes to `/settings/backups/storage`.
- **`/settings/maintenance`:** becomes a small `+page.svelte` that redirects in `onMount` and in `afterNavigate`:
  - `#updates` goes to `/settings/updates`;
  - everything else goes to `/settings/backups`.
- **Internal links** move to the new URLs, so no redirect is used on purpose:
  - `lib/overview.ts`: 9 links, including `/settings/maintenance#backups`;
  - the checklist `TARGETS` map in Security. It builds cross-domain links (`https://<domain>/settings/security#…`), which now point at `/settings/security/sign-in#…`. Old links still work through the hash map.
  - `GitSourceForm`, the database page, the builds tab and the shell layout.
  - Go `internal/sources/github/github.go:370` (`/settings/builds`) doesn't change.
- **Per-domain certificate route:** `/services/…/domains/[domain]/certificate` keeps its URL and becomes the D11 "Certificate" choice.

### D5. Home status: one `settings.summary` read

**Decision: one new action, `settings.summary`.** It is RiskRead, ScopeRead and **SessionOnly**: tokens, MCP and webhooks are denied. It is computed on request, with no cache, no goroutine and no polling. The home calls it once on load and on Refresh.

**Why it costs less than calling the ~10 existing reads:**
- Idle cost is zero for both options.
- One request instead of ten: fewer round trips on a slow phone link, and less JS on the home.
- The summary returns counts, not lists. The home never loads session IPs, token prefixes or registry hosts just to count them.
- Each figure comes from one cheap query on indexed columns, or from a value already in memory.

**Strict rules:**
- **no network, no Docker call, no agent call**;
- **no secret is opened**: counts only, never values;
- each section is computed on its own, so one failing query gives `{"unavailable": true}` for that section and the rest still answers;
- target under 5 ms on the 1 GB VPS;
- the output schema is documented in OpenAPI like every other action.

**Fields.** Each comes only from values already in SQLite or memory:

| Section | Fields |
|---|---|
| security | `totp_on`, `passkeys`, `recovery_codes_left` |
| sessions | `count`, `others` |
| tokens | `active`, `expiring_soon` (14 days or less), `soonest_days` |
| panel | `domain`, `trusted` (from the stored panel domain state, as `panel.status` already computes) |
| https | `domains`, `needs_action` (from the stored domain states) |
| certificates | `count`, `expiring` (30 days or less), `expired`, `unused`, `soonest_days` |
| notifications | `channels`, `last_failed_at` |
| registries | `count` |
| builds | `github_app` (connected or not), `git_tokens` |
| backups | `passphrase_set`, `daily_on`, `last_at`, `last_outcome`, `stale`, `offsite` (plan 0020 D9's last upload outcome; omitted when D9 is absent) |
| updates | `running`, `newest` (from the stored result of the last daily check, never a fresh check), `last_outcome` |
| housekeeping | `last_at`, `last_outcome`, `disk_pct` (latest stored host sample, as the Overview uses; omitted if none) |

- The "Needs action" strip on the home picks the worst warning or error across sections, using the client-side order from mockup 01.
- When a section is unavailable, its card says "Status unavailable" with the info icon, and the card is still a working link.

### D6. Stored certificates: data model (ADR 0026)

Migration **`0017_certificates.sql`** changes the schema only. It moves no data, because the SQL migration runs before the master key is loaded:

```sql
CREATE TABLE certificates (
	id                INTEGER PRIMARY KEY AUTOINCREMENT,   -- AUTOINCREMENT: an id is never reused (it is in the AAD)
	name              TEXT NOT NULL UNIQUE,
	chain_pem         TEXT NOT NULL,
	key_ciphertext    BLOB NOT NULL,                       -- secretbox AppColumns, AAD "certificates/<id>/key"
	sha256            TEXT NOT NULL,
	issuer            TEXT NOT NULL,
	sans_json         TEXT NOT NULL,
	not_before        TEXT NOT NULL,
	not_after         TEXT NOT NULL,
	cloudflare_origin INTEGER NOT NULL CHECK (cloudflare_origin IN (0, 1)),
	moved_from        TEXT,                                -- the domain a migrated upload came from; NULL for new ones
	actor_kind        TEXT NOT NULL,
	actor_id          TEXT NOT NULL,
	uploaded_at       TEXT NOT NULL
) STRICT;
ALTER TABLE domains ADD COLUMN certificate_id INTEGER REFERENCES certificates(id) ON DELETE RESTRICT;
CREATE INDEX domains_certificate ON domains(certificate_id);
-- A certificate is only for an app domain whose source is 'upload' (the value keeps its name).
CREATE TRIGGER domains_certificate_kind_ins BEFORE INSERT ON domains
	WHEN NEW.certificate_id IS NOT NULL AND (NEW.kind <> 'app' OR NEW.cert_source <> 'upload')
	BEGIN SELECT RAISE(ABORT, 'a stored certificate is only for an app domain'); END;
CREATE TRIGGER domains_certificate_kind_upd BEFORE UPDATE OF certificate_id, cert_source, kind ON domains
	WHEN NEW.certificate_id IS NOT NULL AND (NEW.kind <> 'app' OR NEW.cert_source <> 'upload')
	BEGIN SELECT RAISE(ABORT, 'a stored certificate is only for an app domain'); END;
```

- Triggers are used instead of a CHECK so that `domains` is not rebuilt. It has foreign keys, the name-immutable trigger and existing CHECKs. `ALTER TABLE … ADD COLUMN … REFERENCES` with a NULL default is allowed by SQLite.
- **Meaning of the columns together:**
  - `cert_source = 'acme'` means Let's Encrypt, with `certificate_id` NULL.
  - `cert_source = 'upload'` with `certificate_id` set means the domain uses a stored certificate.
  - `cert_source = 'upload'` with `certificate_id` NULL is today's `byo_waiting` ("waiting for a certificate"). This happens after a lost key or a delete via admin reset.
- **Name rule:** lowercase `[a-z0-9]` first, then `[a-z0-9.-]`. Validated in Go.
  - A name typed by the user is 1–253 characters, the longest a domain name can be.
  - A name made by the move (D7) may add a suffix `-2` … `-999`, so its limit is 257 characters.
  - The detail URL uses the name, percent-encoded.
- **Inserting a new certificate:** insert the row with an empty placeholder key, read the id, seal under `certificates/<id>/key`, and update the row, all in **one write transaction**. The row is never visible without its key.
- **`domainstore`:** new functions `PutStoredTx`, `LoadStored(id)`, `ReplaceStoredTx`, `DeleteStoredTx`, `UseStoredTx(domain, id)` and `UseACMETx(domain)`.
- **`LoadCertificate(host)`** keeps its signature for `domainroutes` and `bootput`. It resolves the host through `domains.certificate_id` to the stored certificate. `StoredCert` keeps its `String`/`GoString`/`Format` guards, and the key exists only in `keyPEM`.
- **`secretbox.AppColumns()`** gains `{"certificates", "key_ciphertext"}`. It **keeps** `{"domain_certificates", "key_ciphertext"}` until F1 drops the table, so the "ciphertexts exist" start check and `admin reset` see both tables.
- **`lostKeyHint`** changes "uploaded certificate keys" to "stored certificate keys". The tests that match the sentence are updated.
- **`admin reset --forget-app-secrets`**, in one transaction:
  1. `UPDATE domains SET cert_key_lost = 1, cert_put_refused = 0, certificate_id = NULL WHERE certificate_id IS NOT NULL OR id IN (SELECT domain_id FROM domain_certificates)`;
  2. `DELETE FROM certificates`;
  3. `DELETE FROM domain_certificates`.
  
  The report lists certificate names and the domains that were flagged.

### D7. Moving the existing uploads: a one-way step at start

The SQL migration can't re-seal keys, so a Go step **`domainstore.MoveLegacyCertificates`** does it. It runs in `server.go` **right after `secretbox.LoadOrCreate` and before the proxy starts**, so before `bootput`.

**Missing or wrong master key.** `LoadOrCreate` already refuses to start, with `lostKeyHint`, when `AppColumns` hold ciphertexts and the key is missing or wrong. So the move **never runs without the right key**. The operator's way out is the same as today: restore the key, or run `admin reset --forget-app-secrets`, which clears both tables (D6).

**One write transaction** (`BEGIN IMMEDIATE`):
1. Select each `domain_certificates` row joined to its domain, where `domains.certificate_id IS NULL`. This makes the step idempotent: a second start finds nothing to do.
2. Open the key with the old AAD `domain_certificates/<domain>/key`.
   - **If it fails** (a single damaged row): set `cert_key_lost = 1` on that domain, which is the existing "Lost: save it again" state, keep the row, log the domain name and never the bytes, and continue.
3. Insert a `certificates` row:
   - `name` = the domain name, or `<domain>-2`, `-3` and so on if the name is taken. Domain names may be up to 253 characters, which is why the name rule (D6) allows 253 plus a suffix;
   - `moved_from` = the domain;
   - every fact column copied;
   - the original actor and time.
4. Seal the key under `certificates/<id>/key`, then **verify in the same transaction** by opening it again and comparing bytes with `subtle.ConstantTimeCompare`. A mismatch aborts the **whole** transaction: the start is refused with a clear message and nothing changes.
5. Set `domains.certificate_id`.
6. Wipe the plaintext key buffers.

Commit. One audit row (`certificates_moved`, system actor) is written with the count, and the log line says "moved N uploaded certificates into stored certificates".

**Old rows are kept until verified by use.**
- `BootPutReport` gains **`Accepted []string`**: the domains the agent accepted. Today it has only the `Put` count.
- After `bootput`, a second small transaction, `DropMovedLegacy(report)`, deletes a domain's `domain_certificates` row **only when all three hold**:
  1. the domain is in `Accepted`;
  2. it is **not** in `Mismatch` (the agent's SHA-256 differs from the stored one);
  3. its stored certificate's `sha256` equals the old row's.
- Any other domain keeps its old row: refused, failed, mismatched, or flagged `cert_key_lost`. Refused domains get `cert_put_refused` as today. The drop is retried at the next start.
- The table itself is dropped in F1.
- **Until F1, every path that leaves a stored certificate must handle a leftover row.** The 0006 trigger `domains_source_needs_no_certificate` aborts any switch away from `upload` while a `domain_certificates` row exists. So `domains.use_automatic` deletes the domain's leftover row in the same transaction, **before** changing `cert_source` (D9).

**Rollback.**
- A self-update rollback restores the pre-migrate database backup (ADR 0018), so the old binary sees its own rows.
- Restoring a pre-migration **state archive** into the new binary runs the migration and the move again at the next start. A test covers this.
- The ADR records that the move is one-way.

### D8. SAN matching

`domains.Covers(sans []string, host string) bool` lives in `internal/domains`:
- **Comparison:** lowercase ASCII (A-labels). An exact match is true.
- **Wildcards:** `*.rest` matches only when `host` has **exactly one more non-empty label** than `rest`, and that label is the first. So `*.example.com` covers `api.example.com`, but not `example.com` or `a.b.example.com`.
- A wildcard only counts as the whole leftmost label. `w*.example.com` is not a wildcard and must match exactly.
- IP SANs and the Common Name are ignored.
- A table-driven test covers each rule, plus IDN A-labels and trailing dots, which are refused at input.

It is used by:
- `inspect`: "can be used by N of your domains";
- `domains.use_certificate`: refused unless the certificate covers the domain;
- `replace`: refused unless the new certificate covers **every** domain that uses it;
- the D11 dropdown filter. The server returns `covers: [domain…]` per certificate, so the web never re-implements matching.

### D9. Actions and policy tiers

| Action | Risk / Scope | Flags | Notes |
|---|---|---|---|
| `certificates.list` | Read / read | none | Name, SANs, issuer, dates, `cloudflare_origin`, state, used-by domain names. Never key material. At most 200 rows. |
| `certificates.get` | Read / read | none | One certificate plus `used_by` with each domain's state, including `byo_origin_not_proxied`. |
| `certificates.inspect` | Read / read | **SessionOnly** | Input is **the chain only** (32 KiB, 5 certificates). Returns SANs, issuer, dates, `cloudflare_origin` and the app domains it covers. No key, no audit, no storage. |
| `certificates.add` | Mutate / admin | **Sensitive** | Name, chain and key. Validation is today's `domains.Validate` without the domain: the key must match, the leaf must have at least one DNS SAN, it must not be expired, and the size limits apply. A key mismatch returns `invalid_input` with the text from mockup 2b. Audit extra is `domains.Describe(chain)` only. |
| `certificates.replace` | Mutate / admin | **Sensitive** | Same validation, plus the coverage rule from D8 (`conflict`, naming the uncovered domains). Keeps the id, name and AAD. See D10. |
| `certificates.delete` | Destructive / admin | **Sensitive** | **Target = the certificate name.** As for every destructive action run by a user, `Confirm` must equal the Target. The ConfirmDialog sends it after the step-up; a wrong or missing confirm is refused before anything runs. Refused with `conflict` while in use, listing the domains. `ON DELETE RESTRICT` is the backstop. On success, it resolves `cert_expiring:cert:<id>` at once (D12). |
| `domains.use_certificate` | Mutate / admin | **Sensitive** | Domain and certificate id. Refused for the panel domain and when the certificate doesn't cover the domain. Sets `cert_source='upload'` and `certificate_id` in one transaction, then puts and applies as `setCertificate` does today. |
| `domains.use_automatic` | unchanged | unchanged (`uploadGate`) | Now only **detaches**, in one transaction, in this order:<br>1. **Until F1:** delete the domain's leftover `domain_certificates` row, if any (D7). Without this, `domains_source_needs_no_certificate` aborts step 3.<br>2. Set `certificate_id = NULL`.<br>3. Set `cert_source='acme'`.<br>The stored certificate is no longer deleted. After commit, it resolves the alert keys this change ends (D12). Summary text updated. |
| `domains.set_certificate` | **removed** | | Its only caller is the UI's per-domain page, and API tokens and MCP were always denied. CHANGELOG upgrade note: "use `certificates.add` then `domains.use_certificate`" (Q1). |
| `settings.summary` | Read / read | **SessionOnly** | See D5. |

- Sensitive means fresh two-factor for users, and tokens, MCP and webhooks are **always denied** (`actions.go`). None of these actions has a `System` reason.
- `routematrix_test.go` and `rest_test.go` gain rows for each new action.
- Activity labels: `certificate_added`, `certificate_replaced`, `certificate_deleted`, `certificate_used`, `certificates_moved`.

### D10. Replace and the proxy

The agent's certificate map is keyed by **host** (`putUpload(ctx, host)`), so Replace works in this order:
1. Validate everything first: the chain, the key, and coverage of every using domain. A replace that would be refused never reaches the store.
2. One write transaction updates the row: new chain, new key sealed under the **same** AAD `certificates/<id>/key`, new facts.
3. Still under the route lock, put to the agent once for **each** domain using the certificate, in name order, then **one** apply that lists them all. This keeps today's rule that no other apply falls between a put and its apply.
4. If any put is refused:
   - that domain gets `cert_put_refused`;
   - the action returns `applied: false` with today's honest notice, naming the domains: "Saved, but the proxy could not load the certificate for … Until then visitors get this server's own certificate: a browser warning, or Cloudflare error 526.";
   - the next apply and the next start retry.

The success text says "Replaced. N domains now use the new certificate." only after the apply succeeded.

**Footprint:** the agent holds one copy per domain, which is the same as today. A wildcard used by 20 domains costs about 20 × (chain + key), roughly 60 KB in the agent, only while those domains exist.

### D11. The domain's Certificate choice (web, plus `domains.use_certificate`)

The per-domain `…/certificate` page becomes the form from mockup 06 §4:
- a radio group: **Let's Encrypt (automatic)**, or **A stored certificate** with a `select` of the certificates whose `covers` include this domain;
- "Upload new…" opens the same Add dialog as the Certificates page;
- when no stored certificate covers the domain, the page says so and keeps "Upload new…".

After a save from "Upload new…":
- if the new certificate covers the domain, it is preselected;
- if not, the dialog says "Saved as <name>. It doesn't cover <domain>." and the certificate is kept.

The Cloudflare note appears when the chosen certificate has `cloudflare_origin`. "Use this certificate…" runs `domains.use_certificate` (step-up). The panel domain's page doesn't show the choice.

### D12. Expiry alerts per certificate

In `alerts.Certs()`:
- **Let's Encrypt domains are unchanged:** key `cert_expiring:<domain>`, `CertDays` = 14.
- **Stored certificates that are in use** get key `cert_expiring:cert:<id>`.
  - Title: "Certificate expires in N days: <name>" or "Certificate expired: <name>".
  - The detail lists up to 5 domains that use it, plus "and N more".
  - Detail ending: "It is a stored certificate: replace it in Settings › Certificates."
  - `Service` is the first using domain's service.
- **Unused stored certificates raise no alert** (Q3). The list still shows their state.
- **Resolve rule, applied on every daily run** (not only the first after the move):
  - resolve `cert_expiring:<domain>` for every domain that now uses a stored certificate;
  - resolve `cert_expiring:cert:<id>` for every certificate that is unused or no longer exists. Open alerts are matched by key prefix against the current table.
- **Immediate resolves**, so no alert waits a day:
  - `certificates.delete` resolves `cert_expiring:cert:<id>`;
  - `domains.use_automatic` resolves `cert_expiring:cert:<id>` when it detached the certificate's last domain;
  - `domains.use_certificate` does the same for the certificate the domain left.
  
  The daily rule is the backstop if an immediate resolve fails, for example because the alert engine is down.
- The domain state codes `byo_waiting`, `byo_expiring` and `byo_origin_not_proxied` keep their wording and are computed from the linked certificate.

### D13. Certificates UI (web)

Built exactly as mockup 06:
- **List** (`/settings/certificates`): a table with name, covers (wildcards marked), issuer, expires, used by (domain links) and status. Status is one of: Valid; Expires in N days (30 or less); Expired N days ago (Browsers reject it); Not used.
  - The empty state text comes from the mockup.
  - The strip names the soonest warning or error.
  - ResponsiveTable shows cards on a phone.
- **Add dialog** (FormDialog):
  - fields: name, then the chain using `PemField`, with "Choose a file";
  - after the chain is pasted or a file is chosen, it is checked with `certificates.inspect`, debounced to 400 ms and only when the chain changed;
  - the "Read from the chain" panel and the key field (`PemField`) follow;
  - the Cloudflare help sits at the top;
  - "Save certificate…" runs the step-up, then `certificates.add`.
  - **The key lives only in page memory.** It is wiped when the dialog closes, on `pagehide`, and after the save, as the per-domain page does today.
- **Detail** (`/settings/certificates/[name]`):
  - facts, used-by with each domain's state, and Replace (same dialog, plus the coverage panel and the refusal from mockup 06);
  - Delete is `aria-disabled` while in use, with the reason as its description, and it stays focusable. When unused, it runs ConfirmDialog and then the step-up.

## 4. Footprint budget

| | Expected | Notes |
|---|---|---|
| Idle RAM, control plane | **+0** | No goroutine, cache or timer. `settings.summary` and `inspect` run per request and allocate only during it. |
| Idle RAM, agent | **+0** | The certificate map is per domain, as today (D10). |
| Idle CPU | **+0** | The move runs once, at the first start after upgrade: a few milliseconds per certificate. The alert check stays daily. |
| Start time | +<50 ms once, then +1 query | The move, with N typically under 10. Later starts run one `SELECT … WHERE certificate_id IS NULL`. |
| Disk | Tiny | The old rows are deleted after verification (D7). The table is dropped in F1. |
| Binary (Go) | About +40 KB | Actions, the move and SAN matching. No new dependency. |
| SPA JS (gzip) | **About +15 KB estimate, raise approved** | Per step in §6. The maintainer approved the raise on 2026-12-11 (Q5). The measured figure goes into `size-limits.mjs` under the usual rule: `BUDGET` becomes the smallest multiple of 500 at or above the previous budget plus the measured increase, with a comment naming this plan. A measurement well above the estimate (more than +2 KB over) goes back to the maintainer. |
| SPA CSS (gzip) | About +2 KB, approved | Section shell, home cards, sub-page links. |
| `site/public/screens` | About +250 KB | Settings home, Security › Sessions, Certificates, in desktop and phone. |

## 5. Security notes

- **New inputs:** certificate name (regex, 253 characters; 257 for names made by the move), chain (32 KiB, 5 certificates), key (16 KiB). `inspect` takes the chain only.
  - Issuer and SANs from the certificate are stored length-capped: 256 characters for the issuer, 100 SANs of 253 characters each.
  - They are rendered as text only, never `{@html}`.
- **Key handling:**
  - the key goes out only in `add` and `replace`;
  - it is never returned by any action, logged, written to the audit, or sent to an AI provider;
  - MCP can't reach these actions, and `list`/`get` carry no key material;
  - `StoredCert` keeps its formatting guards;
  - plaintext buffers are wiped after sealing or putting.
- **AAD binding:** the AAD is `certificates/<id>/key`, and `AUTOINCREMENT` means an id is never reused. A ciphertext copied to another row, or into a reused id, won't open.
  - The move verifies each re-sealed key before commit (D7).
  - Test: the old AAD can't open a new ciphertext, and the new AAD can't open an old one.
- **Policy:**
  - `add`, `replace`, `delete` and `use_certificate` are Sensitive (fresh 2FA, and tokens, MCP and webhooks denied);
  - `delete` is Destructive;
  - `inspect` and `settings.summary` are SessionOnly;
  - `list` and `get` are Read: they hold public certificate data and domain names, which `domains.list` already exposes to Read tokens (Q2).
- **Coverage is enforced on the server**, so a domain can't be made to serve a certificate that doesn't name it.
- **Cloudflare Origin:** the existing `byo_origin_not_proxied` warning stays. Browsers reject an Origin certificate when the proxy is off, and the UI says so in words.
- **`settings.summary`** opens no secret and returns counts only. One failing section can't leak another's error text: the error is logged and the section says `unavailable`.
- **Redirects** are fixed internal paths from a static map, so there is no open redirect. Hashes are matched exactly against the map.
- **Attack surface:** six new actions, all behind the session and CSRF rules that exist today. No new port, file or outbound call.

## 6. Steps

There are three batches, each with one combined review (the lighter review process). They merge locally into one combined PR. Each step fits one implementer session. **Every step runs** `go test -race ./...`, `pnpm check`, `pnpm test`, Playwright **with axe in all 8 projects** (desktop, phone-390, phone-320, zoom-200, dark, reduced-motion, forced-colors, webkit), `size-check` and `contrast-check`.

### Batch A: Settings shell (web, plus one Go read). Needs plan 0025 batch A (icons).

**Step 1. `settings.summary` and the home.**
- Go: the action (D5), with a per-section computation and an OpenAPI schema.
- Web: `SettingsCard`, `routes/(shell)/settings/+page.svelte` built as mockup 01, variant A. Delete `settings/+page.ts`.
- Tests:
  - Go: each field from a seeded store; one failing section gives `unavailable` while the others answer; denied for a token and for MCP; a test asserts no Docker, agent or HTTP client is touched (nil dependencies).
  - Playwright: the home renders all cards; the strip appears for a warning; "Status unavailable" appears when a section fails; Back from a section returns to the home; axe.
- JS about +3.0 KB.

**Step 2. Section shell, redirects and links.**
- `SettingsSection` and `SubPages`. Remove `SettingsNav` and `setgrid`. Add a breadcrumb to Panel, HTTPS (with a link to Certificates), Notifications, Registries, Builds and Housekeeping.
- The `/settings/maintenance` redirect page, the hash maps (D4), and the internal link updates (`overview.ts`, checklist `TARGETS`, the others listed in D4).
- Tests:
  - Playwright for every row of the URL map, including each Security hash and `/settings/maintenance#updates`, each loaded as a full page. Back doesn't loop.
  - **In-app navigation case:** from the Overview page, follow an in-app link to `/settings/security#tokens-heading`, and from the Security Overview, to `/settings/maintenance#updates`. Each lands on the sub-page through `afterNavigate`, and Back returns to the page the link was on.
  - At 390 px: the back link, the hidden `h1` focused on arrival, sideways scrolling with the current link in view. axe.
  - Update `shell.spec.ts` (D3), `domains-settings.spec.ts`, `cursor.spec.ts` and `theme.spec.ts`.
- JS about +1.5 KB, minus 0.5 KB for SettingsNav.

**Step 3. Security sub-pages and dialogs.**
- Split `security/+page.svelte` into the 6 routes. Shared loading goes in `security/+layout.ts` only where a sub-page needs it, and each sub-page loads only its own data.
- Overview holds the checklist and the status cards. Add the D3 dialogs (Create token in two steps, Password, Authenticator, Recovery codes, Add passkey) and "Sign out all other sessions (N)" with "Show all".
- Tests: update `security.spec.ts`, `passkeys.spec.ts` and `phone-pass.spec.ts`:
  - each dialog traps focus, Escape closes it and focus returns to its opener;
  - the token is shown once and is gone after closing;
  - the step-up still prompts for password, authenticator and passphrase changes;
  - cross-domain checklist links point at the new URLs;
  - axe.
- JS about +2.5 KB, including per-route chunk overhead.

**Step 4. Backups, Updates, and the other forms into dialogs.**
- Backups › Overview, Storage and Archives (mockup 03); `/settings/updates`; the passphrase dialog; the Registries, Builds and Notifications dialogs. The "Copies off this server" card follows plan 0020 D9's data, or today's text when it is absent.
- Tests: Playwright for each moved form (create, edit and errors in a dialog); a tab with a problem shows icon plus "(problem)"; `/settings/backups#target` goes to Storage; axe.
- JS about +1.5 KB.
- **Batch A review:** reviewer, **accessibility**, **visual review** (screenshots of all 8 projects compared with the mockups), **footprint** (step 1).

### Batch B: Stored certificates, server side. Uses migration 0017, so it merges after the migrations numbered 0015 and 0016. Independent of plan 0025.

**Step 5. ADR 0026, migration, store and secretbox.**
- Write `docs/decisions/0026-stored-certificates.md`:
  - context: per-domain uploads, the AAD holds the name;
  - decision: a named certificate table, domains reference it with RESTRICT, AAD `certificates/<id>/key` with AUTOINCREMENT, a one-way move at start that is verified then dropped, the panel stays Let's Encrypt;
  - consequences: no downgrade without the pre-migrate backup, and the old table dropped in F1.
- `0017_certificates.sql` (D6) and the `domainstore` functions (D6). `LoadCertificate` resolves through `certificate_id`. Update `AppColumns`, `lostKeyHint` and `admin reset`.
- Go tests:
  - the migration applies on a fresh database and on the **0006-era fixture** (`v6_fixture_test.go`), with checksums;
  - both triggers refuse a panel domain and an `acme` domain;
  - RESTRICT blocks deleting a certificate in use;
  - AAD cross-open fails both ways;
  - `admin reset --forget-app-secrets` clears both tables and flags the domains;
  - the start refuses with `lostKeyHint` when `certificates` holds ciphertexts and the key file is missing.

**Step 6. The move at start (D7).**
- `MoveLegacyCertificates`, wired after `LoadOrCreate`; `DropMovedLegacy` after `bootput` acceptance.
- Go tests (`-race`), starting from a **populated 0006-era database** with 3 domains with uploads (one Cloudflare Origin, one wildcard), 1 Let's Encrypt domain, and 1 domain flagged `cert_key_lost`:
  - each upload becomes a certificate with the same chain and sha256, and a key that opens only under the new AAD;
  - names collide correctly (`-2`);
  - **a domain name longer than 64 characters** (for example 200 characters across several labels) moves, and its certificate is named after it in full. With a collision, the suffixed name is accepted too;
  - running it twice changes nothing;
  - a damaged row flags its domain and doesn't block the others;
  - a forced verify mismatch rolls back everything and refuses the start;
  - `BootPutReport.Accepted` lists exactly the accepted domains;
  - old rows are kept until the agent accepts the put, then dropped; a refused put keeps its row and the drop is retried;
  - **a domain in `Mismatch` keeps its old row**, even though its put was accepted;
  - restoring a pre-migration state archive into the new binary moves again;
  - the served certificate's fingerprint is unchanged (fake agent).
- **Systems review is required on this step.**

**Step 7. Actions, Replace, alerts and SAN matching.**
- `domains.Covers` (D8); the D9 actions with their policy; remove `domains.set_certificate`; `use_automatic` now detaches; Replace (D10); per-certificate alerts and the one-time resolve (D12); domain state codes from the linked certificate; activity labels; `api-types.ts` regenerated.
- Go tests:
  - the `Covers` table;
  - each action's validation and refusal text (mismatch, expired, no DNS SAN, too large, does not cover, in use, panel domain);
  - policy rows in `routematrix_test.go` and `rest_test.go` (tokens and MCP denied for add, replace, delete, use_certificate and inspect; Read tokens may list and get);
  - Replace puts every using domain and then applies once (fake agent records the order), and a refused put gives `applied:false` with the notice naming the domain;
  - alert keys and texts; no alert for unused certificates; stale per-domain alerts resolved on **every** daily run;
  - **`use_automatic` with a kept old row** (built on step 6's fixture) succeeds. One case uses a refused put and one a damaged row flagged `cert_key_lost`. The leftover `domain_certificates` row is deleted in the same transaction, and the domain ends on `acme` with `certificate_id` NULL. A control case runs the switch without the delete and shows that `domains_source_needs_no_certificate` aborts it, so the order is proven;
  - **detach, then resolve:** an expiring certificate used by one domain has an open alert. `use_automatic` resolves it at once. A second case blocks the immediate resolve, and the next daily run resolves it;
  - **delete, then resolve:** detach the last domain, then `certificates.delete` resolves `cert_expiring:cert:<id>`. A daily run after the delete finds no open key for a missing id;
  - **delete policy:** `certificates.delete` with a wrong or missing `Confirm` is refused before running and leaves the row. With `Confirm` equal to the name, after a step-up, it runs. A row in `routematrix_test.go` covers it;
  - audit rows never contain PEM.
- **Batch B review:** reviewer, **security** (steps 5–7), **systems** (steps 5–7), **footprint** (start-time move, agent memory note).

### Batch C: Certificates UI. Needs batches A and B.

**Step 8. Certificates list, detail and dialogs (D13).**
- Routes `/settings/certificates` and `/settings/certificates/[name]`; the Add and Replace dialogs with `inspect`; Delete; the home card status from `settings.summary`.
- Playwright (mocked actions, all 8 projects, axe):
  - the list's states and phone cards;
  - inspect shows SANs, issuer and dates;
  - the mismatch error (red text, `aria-invalid`, the error box);
  - the key field is empty after closing and after `pagehide`;
  - Replace refusal;
  - Delete is disabled with its reason announced;
  - an unused certificate's Delete sends `confirm` equal to the certificate name after the step-up (request body checked);
  - the step-up prompts.
- JS about +5.0 KB.

**Step 9. The domain's Certificate choice (D11), screenshots and docs.**
- The per-domain page becomes the choice form. "Upload new…" uses the shared Add dialog. There is no choice on the panel domain.
- `domains.pebble.spec.ts`, real proxy:
  - add a certificate from the test CA, use it on two domains, and check the TLS handshake serves it;
  - Replace it and check both domains serve the new fingerprint;
  - `use_automatic` detaches, and the certificate still exists.
- Docs: `docs/features.md` (stored certificates), `docs/install.md` (upgrade note: the move, and the old table kept until F1), `docs/ui.md` (sub-page rule, dialogs for forms), CHANGELOG `## Unreleased` (removed `domains.set_certificate`, new actions, Settings URLs).
- **Site:** `site/` feature copy, plus the site-screens view list gains `settings-home`, `settings-security-sessions` and `settings-certificates` (desktop and phone). Refresh `site/public/screens` **once**, from the PR's latest CI `site-screens` artifact.
- JS about +2.0 KB.
- **Batch C review:** reviewer, **accessibility**, **security** (the key in the UI, the dialog flows), **visual review**, **footprint** (final size).

## 7. Test plan

- **Unit and integration (Go, `-race`):** as listed per step. Highlights:
  - the migration and the move from a populated 0006-era database;
  - AAD cross-open;
  - the start refusal without the key;
  - admin reset;
  - `Covers`;
  - policy matrix rows;
  - Replace put order and refusal;
  - alert keys;
  - the summary touches no network and opens no secret.
- **Web unit:** the hash map and the URL map table (one test per row); the summary-to-card status mapping; the strip's worst-first order.
- **Playwright + axe in all 8 projects:** every new route and dialog, every redirect, phone back link and sideways scrolling, forced-colors (the tab underline and the focus stay visible), 200% zoom (cards wrap, nothing cut off).
- **Pebble e2e:** stored certificate served, Replace across two domains, detach.
- **Manual on a 1 GB VPS:**
  1. Install v0.1.0 and upload a Cloudflare Origin certificate for one domain and a wildcard for another.
  2. Upgrade to the build with this plan. Check the log line "moved 2 …", that both sites still serve the **same fingerprint** (`openssl s_client`), and that `domain_certificates` is empty after the first start.
  3. Add a certificate, use it on a second domain, Replace it, and check both switch.
  4. Delete is refused while in use.
  5. Compare idle RSS of the control plane and the agent before and after: no change beyond noise. Record `settings.summary` timing (target under 5 ms).
  6. On a phone, check the home, Security › Sessions and the Add dialog.

## 8. Reviews required

| Batch | Reviews |
|---|---|
| A | reviewer · **accessibility** · **visual review** (mockups compared with screenshots) · **footprint** (summary read, JS) |
| B | reviewer · **security** (AAD, move, policy tiers, key handling, admin reset) · **systems** (migration, one-way move, verification and drop, rollback and restore paths, Replace and proxy ordering) · **footprint** (start-time cost, agent memory) |
| C | reviewer · **accessibility** · **security** (key in the browser, dialogs) · **visual review** · **footprint** (final JS and CSS, screenshots) |

## 9. Order and conflicts

- **After plan 0020**, which is built: step 1 deletes its D3 `+page.ts` and updates the D3 test. Plan 0020 D9 (off-site state copies) is read by step 4 and the summary, and both handle it missing.
- **After plan 0025 batch A:** batches A and C use its icon sprite, tokens and the amber usage gate in `contrast-check`.
- **Batch B may run in parallel with plan 0025.** It touches only `internal/`, the migration and the ADR. Its migration is `0017`, so it merges after `0015` (plan 0021) and `0016`. It must merge before batch C.
- **Plan 0026** (small pre-release items): if it edits Settings pages, merge it first and rebase batch A on it, because batch A moves those files.
- The other implementer currently editing `web/` and `internal/`: batch A rewrites `settings/**`, so it should start only after that work merges.

## 10. Decisions (maintainer, 2026-12-11)

All were decided as recommended. No question is open.

| # | Question | Decision |
|---|---|---|
| Q1 | Remove `domains.set_certificate`, or keep it as a wrapper for one release? | **Remove.** Only the UI calls it, and tokens and MCP were always denied. CHANGELOG note. |
| Q2 | May Read tokens and MCP call `certificates.list` and `get`? | **Yes.** Public certificate data, no key, the same exposure as `domains.list`. |
| Q3 | Alerts for an unused certificate that is expiring? | **No.** Nothing is served from it, and the list shows the state. |
| Q4 | Merge identical uploads (same sha256) into one certificate during the move? | **No.** It is simpler, and the user can switch domains to one certificate and delete the rest. |
| Q5 | JS allowance of about +15 KB gzip and CSS about +2 KB (estimates) | **Approved.** The measured figure goes into `size-limits.mjs` under the usual rounding rule (§4). |
| Q6 | ADR and migration numbers | **ADR 0026, migration 0017** (coordinator). |

## 11. Follow-ups

- **F1 (next minor release):** a migration drops `domain_certificates` and its `AppColumns` entry, and relaxes or drops `domains_name_immutable` if nothing else needs it.
- **F2:** rename a stored certificate. This is safe, since the AAD uses the id.
- With F1, the leftover-row delete in `domains.use_automatic` (D7, D9) is removed together with the old table and its trigger.

## Review round 1

The reviewer returned CHANGES NEEDED on 2026-12-11. The maintainer's decisions came the same day.

| # | Finding | Resolution |
|---|---|---|
| M | Q1–Q6 open; `00NN` placeholders | Decisions recorded in §10, all as recommended, including the JS/CSS raise (§4 states the rounding rule). Migration **0017** and ADR **0026** replace `00NN` everywhere (header, D6, step 5, §9). |
| 1 | `use_automatic` would hit `domains_source_needs_no_certificate` when an old `domain_certificates` row was kept | D7 and the D9 table: until F1, `use_automatic` deletes the domain's leftover row in the same transaction, **before** `certificate_id = NULL` and `cert_source='acme'`. Step 7 test: a kept row (one refused put, one damaged row flagged `cert_key_lost`) switches cleanly, and a control case without the delete is aborted by the trigger. F1 removes the delete. |
| 2 | Expiry alerts could stay open after a detach or a delete | D12: a general resolve rule on **every** daily run (`cert_expiring:<domain>` for domains on a stored certificate; `cert_expiring:cert:<id>` for unused or missing certificates). Immediate resolves in `certificates.delete`, `use_automatic` and `use_certificate`. Step 7 tests: "detach, then resolve" (including the daily backstop) and "delete, then resolve". |
| 3 | A 64-character name limit breaks the move for long domain names | D6: user names are 1–253 characters; names made by the move are up to 257 (`-2` … `-999` suffix). D7 and §5 updated. Step 6 test: a domain name over 64 characters moves with its full name, with and without a collision. |
| 4 | `DropMovedLegacy` couldn't tell which domains were accepted | D7: `BootPutReport` gains `Accepted []string`. A row is dropped only for a domain that is in `Accepted`, not in `Mismatch`, and whose stored sha256 equals the old row's. Step 6 tests: `Accepted` is exact; a `Mismatch` domain keeps its row. |
| 5 | `certificates.delete` had no Target or Confirm | D9: Target is the certificate name, and `Confirm` must equal it. The ConfirmDialog sends it after the step-up. Step 7 policy test: a wrong or missing confirm is refused and the row is kept, with a row in `routematrix_test.go`. Step 8 Playwright checks the request body. |
| 6 | The hash redirect ran only in `onMount`, so in-app links to an old anchor didn't redirect | D4: `redirectHash(url)` runs in `onMount` and `afterNavigate`, for Security and `/settings/maintenance`. Step 2 Playwright adds in-app navigation cases, and Back returns to the page the link was on. |

## As built: the old row is deleted in the move (review fix 5)

Instead of `DropMovedLegacy` after the boot put, `MoveLegacyCertificates` deletes a moved domain's `domain_certificates` row in the same transaction, right after the new copy verified. Reason: once a Replace changes the stored sha256 a kept row could never be dropped by the sha rule, and with `--no-proxy` the drop never ran, so a retired key stayed in the old table. `DropMovedLegacy` and its use of `BootPutReport.Accepted`/`Mismatch` are gone from the start path (the report fields stay, as facts). Rows the move cannot read are kept and flagged `cert_key_lost`; the leftover-row deletes in `use_automatic`, `use_certificate` and `domains.remove` still have readers for those. The sections above that describe the drop are superseded.
