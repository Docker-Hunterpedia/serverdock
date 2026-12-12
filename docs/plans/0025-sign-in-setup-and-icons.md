# Plan 0025 — Sign-in, first-run setup and status icons

**Status:** APPROVED (reviewer, 2026-12-11), Revision 1 (review round 1 resolved; see "Review round 1" at the end).

**Author:** planner (AI) · **Date:** 2026-12-11

**Source:** the maintainer asked for a full UI and UX redesign of the sign-in and first-setup screens before v0.1.0 ("add fingerprint icon on passkey, alignment, etc."). Two follow-ups came later: replace the text "▲" marker with an icon set (one meaning per icon), and redesign the code digit cells. **The maintainer approved the mockups, the icon set and the digit cells on 2026-12-11**, together with the planner's recommendations (listed under "Decisions already made"). This plan carries them out.

**Mockups (binding for layout and wording):**
- [`docs/design/auth/`](../design/auth/index.html) has three files:
  - `01-sign-in.html`: sign-in, two-factor, the passkey states, errors and Signed out.
  - `02-first-setup.html`: the six-step wizard.
  - `03-states-and-phone.html`: 390 px screens and 16 error states.
- [`docs/design/icons/index.html`](../design/icons/index.html): the icon set, the tokens, the do and don't examples, and the **mapping table for all 104 "▲" sites**. That table is part of this plan.
- Where a mockup draws something under 44 px, the build uses 44 px. `docs/ui.md` wins over a drawing.

**Roadmap items served** (`docs/roadmap.md`, Phase 1):
- "Accessible, phone-usable UI for all of the above" (line 61): all three batches.
- "Passkeys (M4b)": the passkey button, the waiting state with Cancel, and the pointer from setup.
- "First-run setup": the wizard, including the optional panel-address step that leads into plan 0020's Getting started.

**Binding inputs:**
- `CLAUDE.md`.
- `docs/ui.md` (tokens only, one 900 px breakpoint, no inline styles, a word next to every state symbol, 44 px targets, WCAG 2.2 AA). This plan updates its state rule (D1).
- `docs/architecture.md` (footprint budgets). ADR 0010 (panel TLS and auth). ADR 0020 (passkeys only on the panel domain).
- Plan 0003 (auth and first run), plan 0013 (passkeys), plan 0016 (panel v2), and **plan 0020 (UX polish, APPROVED, not yet built)**.
- `web/scripts/size-limits.mjs`: `BUDGET` 260,500 B, 260,157 B used after plan 0019. Plan 0019's raise still waits for the maintainer's written approval, and plan 0020 adds about 6.0 KB of its own.
- Code read for this plan, in the `keep` worktree (branch `versions-and-disk`):
  - Auth routes: `routes/(auth)/+layout.svelte`, `login/+page.svelte` and `+page.ts`, `login/2fa/+page.svelte`, `setup/+page.svelte` and `+page.ts`, `routes/signed-out/+page.svelte`.
  - Shared lib: `lib/Alerts.svelte`, `Field.svelte`, `Badge.svelte`, `RecoveryCodes.svelte`, `Qr.svelte`, `passkey.ts`, `api.ts` (`csrf` is set by `setupComplete`; `withStepUp`), `domains.ts` (`splitHeading`, `recordsHint`, `checkDomain`), `StepUpDialog.svelte`, and `routes/(shell)/settings/panel/+page.svelte`.
  - Go: `internal/api/authhandlers.go:458` (`invalid_credentials`), `internal/auth/store.go:32` (`MFAFresh` = 5 min), `internal/domains/copy.go` (21 headings that start with "▲"), and `internal/auth/totp.go` (recovery code format).
  - Tests: `web/e2e/setup.spec.ts` (sign-in, two-factor and setup), `passkeys.spec.ts`, `security.spec.ts`, and the 13 specs that assert "▲" (33 lines).

### Decisions already made (maintainer, 2026-12-11)

| # | Decision |
|---|---|
| M1 | Setup gains **step 5, Panel address** (optional) and **step 6, Done**. |
| M2 | **No passkey button in setup.** Setup only shows a pointer to Settings › Security, because passkeys need the panel domain (ADR 0020 D1). |
| M3 | **No certificate fingerprint** in the sign-in footer. The footer shows only `location.host` and the "how to check" link. |
| M4 | A **Cancel** button while a passkey is pending, and a **"Not admin? Start again"** link on the two-factor step. |
| M5 | **No API change for server text.** The client maps the leading "▲" in server headings to an icon. |
| M6 | `domains/new/+page.svelte:93` stops testing `startsWith('▲')` and checks the **message code** instead. |
| M7 | The backticks go from the `invalid_credentials` message. This plan changes the server text (D12). |
| M8 | **No setup-token pre-check endpoint.** A wrong token is still found at step 2. The username and password stay in the tab. |
| M9 | **No "Add a passkey"** item in Getting started. |

## Ordering with plan 0020

**Recommendation: build this plan right after plan 0020, as its own combined PR. Don't merge it into 0020's pass.**

- 0020 is approved, its review is closed, and it already has three batches and a Go side. Folding 104 icon sites and three auth screens into it would reopen that review and make its PR roughly twice as large.
- The overlap is real but narrow:
  - `app.css` token blocks: 0020 D4 duplicates the dark tokens for the theme switch.
  - `contrast-check.mjs`.
  - The data-layer and route files where 0020 changes layout but not markers: `overview.ts`, `services.ts`, `maintenance.ts`, `services/+page.svelte`, `(service)/+layout.svelte`, `settings/maintenance/+page.svelte`, and the Overview page.
  - Building after 0020 means our tokens go into its final token blocks once, and our marker edits sit on top of its new layouts. There is no three-way rewrite.
- Step C2's Done screen previews 0020's Getting started (D8). The preview is static text, so C2 doesn't call `overview.setup`. The real card must still exist on the Overview it hands over to, so C2 needs 0020 step 8.
- **Order:** 0020 merged → batch A → batches B and C, which can run in parallel once step A1 is merged. A, B and C are merged locally into **one combined PR**.

If the maintainer wants v0.1.0 sooner, batch B alone (sign-in) has the least overlap. It may start once 0020 step 4 has merged, as long as A1 merges first.

## Out of scope

- The other state glyphs (● ◇ ◆ ○ ✕ ◌ ⏸ …). They stay as they are. The exception is a "●" on the same line as a replaced "▲" (five lines, marked in the mapping table), which becomes the OK icon. A follow-up plan can finish the set.
- A `severity` field in the API, and any change to the server's domain headings (M5). CLI and MCP output keep their glyphs.
- A setup-token pre-check endpoint (M8), a passkey during setup (M2), a passkey Getting started item (M9), and a fingerprint in the footer (M3).
- New auth behaviour of any kind. There are no new endpoints, cookies, limits or messages, apart from the one text change in D12.
- Six separate code inputs. There is always one real input.
- A strength estimator library. The meter measures length only, which is the server's only rule.

## Design

### D1. Tokens and the state rule (batch A)

- **New tokens** in every token block of `app.css`: light, dark, both with `prefers-contrast: more`, and the duplicated theme-switch blocks from plan 0020 D4. The forced-colours block maps all four to `CanvasText`.

  | Token | Light | Dark | More contrast, light / dark |
  |---|---|---|---|
  | `--red` | #B42318 | #FF7B72 | #8A1C12 / #FFA198 |
  | `--amber` | #A15C00 | #F5B83D | #7A4500 / #FFD27A |
  | `--info` | #1D4ED8 | #8AB4F8 | #1E3A8A / #B4D0FF |
  | `--ok` | #137333 | #4ADE80 | #0B5A26 / #86EFAC |

- `--danger` becomes `var(--red)`, so `.error` text turns red.
- **Usage rule:**
  - `--red` is the only status colour used for **text**: field errors.
  - `--amber`, `--info` and `--ok` are used only for icons and borders (3:1).
  - Light amber on `--surface-2` is 4.4:1, so amber must never become text. The usage gate below enforces this.
- **Contrast gate** (`contrast-check.mjs`, `PAIRS`):
  - `red` on `bg`, `surface`, `surface-soft` and `surface-2` at 4.5 (text);
  - `red`, `amber`, `info` and `ok` on the same four surfaces at 3 (UI);
  - the gate runs on every block, so the more-contrast values are checked too.
- **Usage gate** (new, in `contrast-check.mjs`; the pairs alone cannot see where a token is used). It scans `app.css` and every `<style>` block of every `.svelte` file under `web/src`:
  - `color: var(--amber)`, `color: var(--info)` and `color: var(--ok)` (also inside `fill`, `background` with text on it, or a custom property that resolves to one of them) are allowed **only in the `.icon-*` tone rules** (`.icon-warn`, `.icon-high`, `.icon-info`, `.icon-ok`);
  - `border*`, `outline*` and `box-shadow` uses of these tokens stay allowed anywhere;
  - `--red` may be used as text (`color:`) anywhere;
  - anything else fails with the file, line and rule, for example "`.note` uses `--amber` as text colour; amber is icon and border only".
  - Exported as `usageViolations(css, file)` so the tests can run it on fixtures.
- **`docs/ui.md` state rule (line 32) is rewritten:** "State uses a word plus a symbol, never colour alone. Status symbols are the five icons of `Icon.svelte` (error, warning, high, info, ok), one meaning each. Other glyphs (● ◇ ◌ …) stay until the follow-up. Field errors use no icon: red text, a red 2 px border, `aria-invalid` and `aria-describedby`." Line 47 changes "▲ High" to the high icon.

### D2. `Icon.svelte` and `Badge` (batch A)

- `Icon.svelte`:
  - Props: `name: 'error' | 'warn' | 'high' | 'info' | 'ok' | 'fingerprint'`, `class`.
  - Output: one inline `<svg viewBox="0 0 16 16">` (24 for the fingerprint) with `aria-hidden="true" focusable="false"`, `stroke="currentColor"`, stroke width 1.5, and 1rem square (16 px at the default size; it scales with text zoom).
  - The tone comes from a class (`.icon-error { color: var(--red) }` and so on). The paths are copied from the icons page. There is no sprite and no extra request.
- `fingerprint` is decoration for the passkey button only. It is not a status icon, so the one-meaning rule does not apply to it.
- `Badge.svelte` takes an optional `icon` and draws `<Icon>` in place of the glyph when it is set. The words and border rules don't change.
- The data-layer type `Mark = { symbol: string; word: string }` becomes `{ symbol?: string; icon?: IconName; word: string }`.
- Consumers render `icon` when it is present and `symbol` otherwise: `StateBadge`, `DomainState`, `DomainMessage`, `KeptVersions`, `UpdateCard`, the Overview entries, the ShieldDock list and the service lines.

### D3. The 104 "▲" sites (batch A)

- The **mapping table** on the icons page is the specification, line by line.
  - For data-layer entries (`symbol: '▲'`), the symbol is replaced by an `icon`.
  - For inline `<span aria-hidden="true">▲</span>`, it is replaced by `<Icon name=…>`.
  - The seven field errors lose the marker (D5).
  - Two comments are updated.
  - One line is logic (D4).
- **A gate stops "▲" from coming back:** `scripts/no-triangle.test.mjs` fails if "▲" appears anywhere under `web/src`, apart from the server-heading mapping in `heading.ts`.
- **Line numbers in the table are from `keep` at the time of writing.** Plan 0020 will move them, so the implementer matches by content and text, not by line number. Lines that 0020 deletes need no change. Lines that 0020 adds with "▲" follow the same rules, and the gate catches any that are missed.

### D4. Server headings and the DNS note (batch A)

- `splitHeading(heading, code?)` in `domains.ts` returns `{ icon?, symbol, word }`:
  - a leading "▲" gives `icon: 'warn'`;
  - a leading "✕" gives `'error'`, and "●" gives `'ok'`;
  - other glyphs stay glyphs.
  - Override: `ERROR_CODES = new Set(['proxy_config_failed', 'cert_key_lost', 'cert_put_refused'])` gives `'error'`, so these match the mapping table.
  - The heading's words are still rendered as text and never as HTML.
- `domains/new/+page.svelte:93` (M6): `result.message.heading.startsWith('▲')` becomes `DNS_NOT_READY.has(result.code)`.
  - `DNS_NOT_READY = ['dns_none', 'dns_nxdomain', 'dns_elsewhere', 'dns_aaaa_elsewhere', 'dns_private', 'caa_blocks']` (one array literal, one code per string) is exported from `domains.ts`. These are the codes `domains.check` can emit whose heading starts with "▲" in `internal/domains/copy.go`.
  - **The codes come from `internal/domaincheck/check.go`, which emits them** (today as string literals passed to `add(...)`, lines 258–446). `domaincheck` gains an exported, sorted `var Codes = []string{...}` listing every code it can emit, and a test, `TestCodesListsEveryEmittedCode`, that parses `check.go` with `go/ast` and fails if any string literal passed to `add` (or assigned to the local `code`) is missing from `Codes`, or if `Codes` holds a code that is never emitted.
  - `TestDNSNotReadyCodesMatchWeb` in `internal/domaincheck` filters `Codes` to those whose `domains.CopyFor(code, nil)` heading starts with "▲". It reads `web/src/lib/domains.ts` (path relative to the repository root) and extracts the `DNS_NOT_READY` array with a fixed regular expression, then asserts the two sets are equal. Its comment names `web/src/lib/domains.ts` and the constant. If the file or the constant cannot be found, the test fails; it does not skip.
  - `DnsCheck` has a `code` field; the implementer confirms the exact name in `DomainsCheckOutput` before writing step A2.

### D5. Field-error style (batch A)

- `Field.svelte`, `PemField.svelte`, `EnvEditor.svelte` (3 sites), `GitSourceForm.svelte:115` and `shield/+page.svelte:431` get the same treatment:
  - no marker;
  - `<p class="error">` in `--red`, weight 600;
  - the input gets `aria-invalid="true"` and a 2 px `--red` border (`app.css:337`);
  - the error is linked by `aria-describedby`, which `Field` already does.
- Form-level messages (such as `env-form-error`) are not field errors. They use the error icon.
- **`Alerts.svelte`:**
  - It keeps one assertive region and focus-on-fail.
  - It gets the error icon and a `--red` 2 px border.
  - With **one** link it draws a single inline link after the message, using the link's `text`. For example, sign-in passes "Type the password again".
  - With two or more links it keeps the list.

### D6. The auth card (batch B)

- `(auth)/+layout.svelte`:
  - The card is 400 px wide (560 px for setup through a `wide` class) and centred both ways (`min-height: 100dvh`, grid centring).
  - The 40 px mark and the name sit centred above a centred `h1`.
  - Labels sit above fields. Every control is full width and 44 px tall, with 16 px between fields and 22 px before the primary button.
- `routes/signed-out/+page.svelte` uses the same card. Its seven reason texts don't change, and the audit warning gets the error icon.
- The "sign in at the secure address" banner on `/login` becomes the card in mockup 01 §8. The text and the `signInUrl` check don't change.

### D7. Sign-in (batch B)

- **`PasswordField.svelte`** (new). It wraps the `Field` markup and adds:
  - a **Show/Hide** button inside the right edge (`aria-pressed`, `aria-controls`, visible word, accessible name "Show password", 44 px);
  - a **Caps Lock hint**: `getModifierState('CapsLock')` on `keydown`/`keyup` while the field has focus, with the warning icon and the words "Caps Lock is on", linked by `aria-describedby`, not a live region.
  - It goes back to hidden after a submit or a failure. `autocomplete` is passed through: `current-password` on sign-in, `new-password` on setup.
- **Passkey button** (shown under the same rule as today: `passkey_sign_in` and `passkeySupported()`):
  - an "or" divider with `aria-hidden`;
  - an outlined full-width button with `<Icon name="fingerprint">` and the text "Sign in with a passkey";
  - the hint below, from mockup 01 §1, linked by `aria-describedby`.
- **"Can't sign in?"** is a `<details>` with the `serverdock admin reset` sentence. **The footer** shows `location.host` and a link to the certificate check in `docs/security.md` (M3).
- The **wrong-password** alert passes one link, "Type the password again" (D5). The password is still cleared, and the username kept.
- The **rate limit** keeps today's countdown behaviour. Its box gets the warning icon and an amber border.

### D8. One-time code cells: `OtpInput.svelte` (batches B and C)

- **One real input:** `<input inputmode="numeric" autocomplete="one-time-code" maxlength="7">`, absolutely positioned over the cells at `opacity: 0`, with `font-size: 16px` so iOS does not zoom.
  - Props: `id`, `label`, `value` (bindable), `invalid`, `describedby`.
  - The value is normalised by `normaliseCode(s)`: spaces are dropped and only digits are kept, up to 6. The function sits in a plain `.ts` file so the unit tests can import it. Paste and SMS or password-manager autofill fill all six cells.
- **Cells**, drawn as `aria-hidden` spans in two groups of three:
  - 48 × 56 px, 8 px radius, 1.5 px `--field` border;
  - 6 px between cells and 12 px between the groups;
  - digits 28 px semibold system sans with `font-variant-numeric: tabular-nums`, centred.
- **States:**
  - A filled cell gets a `--text` border.
  - The active cell (index = value length, or the last cell when the code is full and focused) gets a 2 px `--accent` ring and a 2 × 28 px caret. The caret blinks only under `prefers-reduced-motion: no-preference`.
  - Invalid: every cell gets a `--red` border, with the red message below, linked by `aria-describedby`.
  - Below 360 px the cells are 42 × 52 px with 24 px digits.
- **Behaviour doesn't change:**
  - The code is never sent before Verify or Create account, and is never auto-submitted.
  - The cells are cleared after a failure.
  - The focus ring is drawn by the cell, because the real input has `opacity: 0`.
- **Forced colours:** cell borders use `CanvasText`, and the active cell uses `Highlight`.

### D9. Two-factor step and passkey Cancel (batch B)

- `login/2fa/+page.svelte` uses the card, `OtpInput`, "Use a recovery code instead" (a 44 px link button), and "or" plus "Use a passkey instead" with the fingerprint (same rule as today).
- New: the footer link **"Not admin? Start again"**, which goes to `/login` (M4). Status lines get icons: "About a minute left" gets warning, and "cancelled" gets info. Expiry, tries left, code reuse and recovery mode don't change.
- **Passkey waiting state** (sign-in and two-factor, mockup 01 §4):
  - `getPasskey(o, uv, signal?)` gains an optional `AbortSignal` that is passed to `navigator.credentials.get`.
  - While it is pending the page shows the fingerprint, "Waiting for your passkey…" (status), the hint and a **Cancel** button.
  - Cancel calls `controller.abort()` **with no argument**, so the browser rejects with a `DOMException` named `AbortError`, which `browserError` already maps to `PasskeyCancelled`. As a second guard, `getPasskey` checks `signal?.aborted` in its catch and throws `PasskeyCancelled` whatever the rejection reason. The page then shows the polite status "The passkey request was cancelled. Nothing was sent." (status region, not the alert), and focus returns to the passkey button.
  - There is no new server call.

### D10. Setup wizard steps 1 to 4 (batch C)

- **Stepper:**
  - `SetupStepper.svelte` is an `<ol>` in `<nav aria-label="Setup progress">` with the six names and `aria-current="step"`. Done steps show ✓ with hidden ", done", and the optional step has a dashed ring with ", optional" (or ", skipped").
  - Under 900 px it becomes "Step N of 6 · Name" plus a six-segment bar. The segments carry hidden text, done segments are filled and the current one is striped.
  - "Step N of 6" sits above each `h1`. Focus moves to the `h1` on every change, as today.
  - `Stage` becomes `'token' | 'account' | 'enroll' | 'recovery' | 'panel' | 'done'`.
- **Step 1, token:**
  - a command block with a non-selectable `$` prompt and "Copy";
  - the expiry line;
  - the token field (mono, `autocomplete="off"`);
  - the certificate check moved into a `<details>` marked "recommended".
  - A wrong token still comes back here from step 2 (M8). The username and password stay in component state.
- **Step 2, account:**
  - `PasswordField` with `new-password`;
  - live rules ("At least 12 characters", "Different from the username"), each saying "Met" (OK icon) or "Not yet" (○);
  - a four-segment length meter (`aria-hidden`) with a text twin ("Too short", "Good", "Strong" and the count) from `lengthWord(n)`: under 12, 12 to 15, 16 to 19, 20 or more;
  - the rules are read through `aria-describedby`, never as a live region;
  - the lede says "Nothing is saved until that step".
- **Step 3, two-factor:**
  - three numbered instructions beside the QR code;
  - the key in groups of 4 with Copy and the clipboard hint;
  - `OtpInput`;
  - the passkey pointer box (fingerprint, M2);
  - the button says "Create account";
  - under 900 px the `otpauth://` link becomes a full-width button above the key and the QR code.
- **Step 4, recovery codes:**
  - `RecoveryCodes.svelte` is restyled: a two-column grid in a ruled box, "Download as text" first, "Copy all", a 24 px checkbox in a 44 px label, and Continue `aria-disabled` with its reason;
  - the leave guards don't change;
  - `onfinish` now goes to step 5 instead of `goto('/')`;
  - Settings › Security uses the same component and gets the same restyle (checked in its spec).

### D11. Step 5, panel address, and step 6, Done (batch C)

- **Step 5 (optional)** reuses the Settings › Panel pieces. There is no new action or endpoint.
  - A radio group: "Use a domain (recommended)" or "Keep the IP address for now".
  - The domain field (`autocomplete="off"`, `inputmode="url"`) has the `recordsHint()` hint. Its addresses come from `panelStatus()`, as on Settings › Panel.
  - "Check DNS" runs `checkDomain`, and the result shows in `DnsResult`.
  - "Save and continue" runs `withStepUp(() => runAction('panel.set', …))` with a `StepUpDialog` mounted on the setup page.
  - "Skip for now" moves on without saving.
  - The sentence about IP sign-in switching off once the domain is trusted is shown, as in the mockup.
- **Fresh two-factor:** setup completes with a fresh window of `MFAFresh` (5 minutes), so a quick admin saves without a prompt. A slower admin sees the existing code prompt. Both cases are tested.
- **Results:**
  - On success, the save message is shown (`out.applied` or `out.notice`, the same text as Settings › Panel), and the wizard moves to Done.
  - On failure, the alert appears and the admin can retry or skip.
- **Reload:** after step 4 the admin exists, so reloading `/setup` redirects. `+page.ts` sends a signed-in user to `/`, where Getting started holds the domain step. This is stated in the mockup notes and tested.
- **Step 6, Done:**
  - A summary list built only from what the wizard did: the account name, two-factor, 10 codes, and the panel domain as "Waiting" (certificate on its way) or "Skipped".
  - A static preview of the five Getting started items. On a fresh install everything is "To do" except the panel domain when it was saved.
  - "Go to the Overview" sets `flash.audit` as `finish()` does today.

### D12. The `invalid_credentials` message (batch B, Go)

- `internal/api/authhandlers.go:458` changes to: "Wrong username or password. Check both and try again. Forgot it? Ask the server's operator to run serverdock admin reset."
- The response stays identical for an unknown user and a wrong password: same status, code and body (timing is not claimed or tested). The Go test asserts both bodies are byte-equal and contain no backtick.
- `setup.spec.ts` and any Go test that matches the old text are updated. CHANGELOG notes the wording change.

### API, RPC and message summary

| Change | Kind |
|---|---|
| `invalid_credentials` message text (D12) | Text only. Same code and status. |
| Everything else | Client only. It reuses `panel.set`, `domains.check`, `panel.status`, `setup.*`, the passkey endpoints and `auth.2fa`. |

There are no agent and control-plane messages and no data-model changes.

## Footprint budget

| Item | Estimate | How it is checked |
|---|---|---|
| Idle RAM and CPU (server) | **No change.** No background work, timers, endpoints or caches. | Statement in the PR. No bench needed. |
| Go binary | About +8 KB gzip (the embedded SPA grows; one string changes). Ceiling 22 MB gzip. | PR states the delta |
| SPA JS, batch A | **+0.7 KB gzip:** `Icon` paths +0.5 (in the shared lib chunk), `Badge`/`Mark` changes and the splitter +0.2. The removed "▲" strings save almost nothing. | `size-check.mjs` |
| SPA JS, batch B | **+1.9 KB gzip:** `OtpInput` +0.8, `PasswordField` +0.5, passkey Cancel and waiting state +0.3, card, divider, details and footer +0.3. These are in the `(auth)` route chunks. | `size-check.mjs` |
| SPA JS, batch C | **+2.6 KB gzip:** stepper +0.4, live rules and meter +0.4, panel step glue +1.2 (`DnsResult`, `checkDomain` and `StepUpDialog` are already shared chunks), Done +0.3, phone ordering +0.3. | `size-check.mjs` |
| **SPA JS total** | **About +5.2 KB gzip**, as a new `JS_TRACKS` entry `signInSetupIcons`, measured and rounded up to the next 100 B. **`BUDGET` must rise.** It is already over the maintainer's approval after plan 0019, and plan 0020 adds about 6 KB. This plan **needs the maintainer's written approval of the measured figure** before merge, or the screens shrink. | `size-check.mjs`, `footprint` review |
| SPA CSS | About +2.0 KB gzip: four tokens in every block +0.4, icon tones +0.1, the auth card, divider and footer +0.5, cells, caret and the 360 px rule +0.5, the stepper and its phone bar +0.3, the rules, meter and recovery grid +0.2. It must fit `CSS_ALLOWANCE` after plan 0020. If it does not, the PR measures the excess and asks. | `size-check.mjs` |
| Client CPU | The caret blinks with a CSS animation only on the focused code field, and not under reduced motion. Nothing else animates. | Visual check |

## Security notes

- **No new inputs, endpoints, permissions or secrets.**
- **The auth message (D12):**
  - It must not create a user-enumeration difference. The body, status and code stay identical for both causes (Go test).
  - It is still plain text, rendered as text by the client.
- **Passkey Cancel (D9):**
  - It is client-only. `abort()` ends the browser ceremony, and nothing is sent.
  - The server challenge stays in memory until it is used or expires (2 minutes, at most 32 live (`maxLiveChallenges`), ADR 0020 D5). Cancel doesn't free a slot, and doesn't make begin/cancel loops any cheaper than today's begin/close loops.
  - The security reviewer confirms that the existing limit on `passkey/begin` covers repeated begin and cancel, and that an aborted assertion can never be completed later, because the client discards the promise.
- **The panel step in setup (D11):**
  - It runs after `setup.complete` with the new session and CSRF token. It uses the existing Sensitive `panel.set` (fresh two-factor, audited intent first) and the rate-limited `domains.check`. There is no setup-only bypass, and a stale window falls back to the step-up dialog.
  - Lock-out risk: IP sign-in switches off only once the domain has a **trusted** certificate, which needs DNS pointing here. A typo or a domain the admin doesn't control never becomes trusted, so IP sign-in keeps working. An SSH tunnel always works. The step says this.
  - The step shows the server's addresses (`recordsHint`) only to the signed-in admin, as Settings › Panel does.
- **Show password:**
  - The user turns it on, and it goes back to hidden after a submit or failure. It is never on by default.
  - `autocomplete` stays `current-password` or `new-password`, so password managers behave.
  - Caps Lock only reads a modifier state, and nothing is logged.
- **Footer (M3):** only `location.host`. No signed-out endpoint is added, and no fingerprint is printed: a page can print any value.
- **"Not admin? Start again":** it is a link. The old pending-2FA row keeps its 5-minute expiry and its tries, and a new password sign-in replaces the cookie. Nothing is weakened.
- **Server headings (D4):** the leading glyph is matched exactly. The rest is rendered as text.
- `docs/security.md` gains two rows: the panel step during setup (uses `panel.set` under fresh two-factor), and passkey Cancel (client abort, challenge expiry unchanged).

## Accessibility notes

- **Icons:**
  - `aria-hidden` and `focusable="false"`, always beside words, and never the only carrier of meaning.
  - Contrast is gated (D1). Under forced colours they follow `CanvasText`.
  - Screen-reader output must be the **same text as today**, minus the "▲" that was already hidden.
- **Field errors:** red text, a red 2 px border, `aria-invalid`, and `aria-describedby`. The summary box takes focus on a failed submit, and a single link is inline.
- **Code cells:**
  - one labelled input, read as one field;
  - paste and autofill work;
  - the active cell ring is drawn at 2 px in `--accent` (3:1 or more against `--surface` in all themes, gated as `focus`);
  - with one input under the cells, the 44 px target is the whole row.
- **Stepper:**
  - an `<ol>` with `aria-current="step"` and hidden state words;
  - the phone bar segments carry text;
  - focus moves to the `h1` on every step change.
- **Show password:** `aria-pressed`, visible word, 44 px. **Caps Lock:** described, not live. **Passkey waiting:** a status message, and Cancel returns focus to the button that started it.
- **The panel step:** a `fieldset` with a `legend`. The radio rows are 44 px labels. The DNS result is announced through the status region. The step-up dialog behaves as elsewhere.
- **Every changed screen:** zero axe violations in all eight Playwright projects (desktop, phone-390, phone-320, zoom-200, dark, reduced-motion, forced-colors, webkit), no horizontal overflow at 320 px, and 44 px targets. The maintainer's screen-reader pass (VoiceOver) covers sign-in, the code cells, the stepper and the panel step, and is added to `docs/roadmap.md` line 61.

## Steps

There are three batches, each with one combined review (the lighter review process). They are merged locally into one combined PR after plan 0020. Each step fits one implementer session. Every step lists its tests. Site screenshots are refreshed **once**, in C3, from the PR's latest CI `site-screens` artifact.

### Batch A — tokens, icons and the 104 sites

**Step A1. Tokens, `Icon`, `Badge`, field-error style and `Alerts`.**
- Files:
  - `web/src/app.css` (tokens in every block, `--danger`, `.error`, `[aria-invalid]`, icon tones);
  - `web/src/lib/Icon.svelte` (new), `Badge.svelte`, `StateBadge.svelte`, `Alerts.svelte`;
  - field errors in `Field.svelte`, `PemField.svelte`, `EnvEditor.svelte` (145, 184, 206), `GitSourceForm.svelte` (115) and `routes/(shell)/shield/+page.svelte` (431);
  - `web/scripts/contrast-check.mjs` and its test;
  - `docs/ui.md` (lines 32 and 47).
- Tests:
  - Unit: `contrast-check.test.mjs` gets the new pairs, plus the usage gate's fixtures. The **failing fixture is `.note { color: var(--amber) }`**. Further failing fixtures: `color: var(--info)` and `color: var(--ok)` outside an `.icon-*` rule. Passing fixtures: `.icon-warn { color: var(--amber) }`, `.alert { border-color: var(--amber) }`, `.cell.cur { box-shadow: 0 0 0 2px var(--accent) }`, and `.error { color: var(--red) }`. The real files pass.
  - Playwright: in `forms-structure.spec.ts`, a field error has no icon, has `aria-invalid` and a red border (computed style equals the token), and is linked by `aria-describedby`. A single-link alert renders inline, and two links render a list. Axe in all eight projects on the Settings › Panel form and the environment editor with errors.
- Site screens affected: all seven views (`overview`, `deploy-live`, `services`, `service-detail`, `rollback-dialog`, `new-service`, `phone-deploy`). They are refreshed in C3.
- Budget: JS +0.5 KB, CSS +0.6 KB.

**Step A2. Data-layer marks and server headings.**
- Files:
  - `web/src/lib/domains.ts` (`needs_action`, `splitHeading` with icons and `ERROR_CODES`, `DNS_NOT_READY`), `labels.ts`, `maintenance.ts` (`attentionSymbol` becomes `attentionIcon`; the ◇ notice becomes `info`), `mounts.ts`, `observe.ts`, `overview.ts`, `services.ts` (every row in the table), `shield.ts`, `versions.ts`;
  - consumers `DomainState.svelte`, `DomainMessage.svelte`, `KeptVersions.svelte`, `UpdateCard.svelte`, and the Overview, ShieldDock and service-line renderers;
  - `routes/(shell)/services/[project]/[name]/domains/new/+page.svelte` (line 93, M6);
  - `internal/domaincheck/check.go` (the exported `Codes` list, with no change to what it emits) and `internal/domaincheck/codes_test.go` (`TestCodesListsEveryEmittedCode`, `TestDNSNotReadyCodesMatchWeb`).
- Tests:
  - Unit, `scripts/icons.test.mjs` (new): `splitHeading` for ▲, ✕, ●, other glyphs, no glyph, and the `ERROR_CODES` override. `DNS_NOT_READY` membership. Prototype-name keys (`__proto__`, `constructor`) give no icon and don't throw.
  - Go: `TestCodesListsEveryEmittedCode` (it fails with a fixture source that emits an unlisted code) and `TestDNSNotReadyCodesMatchWeb` (it fails when a code is removed from the web constant).
  - Playwright: `domains.spec.ts` (the "DNS isn't ready" note still appears for `dns_none` and not for an OK result), `domain-details.spec.ts`, `overview.spec.ts`, `shield.spec.ts`, `versions-disk.spec.ts`, `services.spec.ts` and `service-detail.spec.ts`, all asserting the icon by test id and the **word**, not the glyph.
- Site screens affected: `overview`, `services`, `service-detail`, `deploy-live`.
- Budget: JS +0.2 KB, CSS 0.

**Step A3. Inline sites in components and routes, the gate, and the e2e updates.**
- Files:
  - `lib/ConfirmDialog.svelte` (8, 51), `DiskUse.svelte` (138, 163), `FormDialog.svelte` (136), `GitSourceForm.svelte` (105), `PasskeysSection.svelte` (117), `ResourcesForm.svelte` (112), `Ring.svelte` (4, 21), `StorageForm.svelte` (340), `WebhookCard.svelte` (152);
  - every route row of the mapping table: Overview, compose, databases detail, services list, the service layout, builds, environment, service settings, deploy detail, `services/new`, Settings builds, housekeeping, maintenance, notifications, panel, registries and security, ShieldDock, and signed-out;
  - `web/scripts/no-triangle.test.mjs` (new);
  - `block-spaces.test.mjs`, if its fixture uses "▲";
  - the 13 e2e specs with "▲" (33 lines).
- Tests:
  - Unit: the no-triangle gate.
  - Playwright: the 13 specs updated to assert the word and the icon's test id. Axe in all eight projects on the Overview with attention items, ShieldDock with alerts, a failed deploy, Settings › Notifications with a failed send, and the disk card with "High".
- Site screens affected: all seven.
- Budget: JS ±0, CSS 0.

### Batch B — sign-in and two-factor

**Step B1. The auth card, sign-in, passkey waiting and Cancel, signed out, and the message change.**
- Files:
  - `routes/(auth)/+layout.svelte`, `login/+page.svelte`, `routes/signed-out/+page.svelte`;
  - `lib/PasswordField.svelte` (new), `lib/passkey.ts` (`signal`);
  - `internal/api/authhandlers.go` (458) and its Go test;
  - `web/e2e/setup.spec.ts` (sign-in tests), `passkeys.spec.ts`, `security.spec.ts`.
- Tests:
  - Go: identical bodies for an unknown user and a wrong password, with no backtick.
  - Playwright:
    - the card is centred at 1280 and 390;
    - Show/Hide toggles the type and goes back to hidden after a failed submit;
    - Caps Lock (simulated `keydown` with `CapsLock` state) shows the described hint;
    - the passkey button appears only with `passkey_sign_in` (mocked) and has the name "Sign in with a passkey";
    - the waiting state shows Cancel. **Pressing Cancel shows the polite status "The passkey request was cancelled. Nothing was sent." in the status region, and the alert region stays empty: no error text, no ▲ or error icon, no focus on the alert.** Focus goes back to the passkey button, and no `passkey/login` request is made (virtual authenticator with a held response);
    - the same check on the two-factor page's "Use a passkey instead";
    - the wrong-password alert has one inline link that focuses the password field;
    - the footer shows the host and no fingerprint;
    - signed out shows each reason in the card;
    - axe in all eight projects for the default, error, rate-limit, waiting and signed-out states.
- Site screens: add a new **`sign-in`** view (desktop, light, passkey offered through a mocked `setup/status`) to `screens.capture.ts`, under the demo-data guards. Q1 decided yes.
- Budget: JS +1.1 KB, CSS +0.6 KB.

**Step B2. `OtpInput` and the two-factor step.**
- Files: `lib/OtpInput.svelte` (new), `lib/otp.ts` (new, `normaliseCode`), `routes/(auth)/login/2fa/+page.svelte`, and `web/e2e/setup.spec.ts` (the two-factor tests at :287–:572).
- Tests:
  - Unit, `scripts/otp.test.mjs`: `normaliseCode("482 913")` is "482913"; letters are dropped; at most 6 digits; an empty string stays empty.
  - Playwright:
    - typing fills the cells, and the active cell has the ring;
    - pasting "482 913" fills six cells, and nothing is sent before Verify;
    - a wrong code gives red borders on all cells, the message below linked by `aria-describedby`, and the alert focused;
    - the recovery toggle still moves focus and announces;
    - "Not admin? Start again" goes to `/login`;
    - "Use a passkey instead" waits and cancels as in B1;
    - the "minute left" status has the warning icon and doesn't move focus;
    - the cells fit at 320 px (42 px cells, no overflow);
    - reduced motion: no animation on the caret (`getAnimations()` is empty);
    - forced colours: the cells are visible;
    - axe in all eight projects.
- Budget: JS +0.8 KB, CSS +0.4 KB.

### Batch C — setup wizard

**Step C1. Stepper and steps 1 to 4.**
- Files:
  - `routes/(auth)/setup/+page.svelte`;
  - `lib/SetupStepper.svelte` (new);
  - `lib/password.ts` (new, `lengthWord`);
  - `lib/RecoveryCodes.svelte` (restyle; Settings › Security uses it too);
  - `web/e2e/setup.spec.ts` (setup tests at :33–:236 and :483–:627);
  - the Settings › Security spec, for the recovery-codes restyle.
- Tests:
  - Unit, `scripts/password.test.mjs`: the `lengthWord` boundaries at 11, 12, 15, 16, 19, 20, counted in code points as `submitAccount` does.
  - Playwright:
    - the stepper shows six names and `aria-current` on the right step at each stage;
    - the phone bar at 390 has hidden text;
    - Copy announces;
    - the certificate check is a `<details>`;
    - the rules switch from "Not yet" to "Met" as you type, with no live-region chatter (no `aria-live` on the list);
    - a wrong token returns to step 1 with the username and password kept;
    - step 3 uses `OtpInput` and "Create account";
    - the passkey pointer has no button;
    - at 390 the `otpauth` link comes before the QR code;
    - recovery codes: Download first, the checkbox gates Continue, and the leave guard still works;
    - axe in all eight projects at each step.
- Budget: JS +1.1 KB, CSS +0.5 KB.

**Step C2. Step 5, panel address, and step 6, Done.**
- Files: `routes/(auth)/setup/+page.svelte` (the `panel` and `done` stages, a `StepUpDialog` mounted), `routes/(auth)/setup/+page.ts` (a signed-in reload goes to `/`), and `web/e2e/setup.spec.ts`.
- Tests (Playwright):
  - Skip leads to Done with "Skipped".
  - A domain with a mocked `domains.check` OK and a mocked `panel.set` leads to Done with "Waiting" and the server's notice text.
  - Inside the fresh window there is no prompt. With the clock past `MFAFresh` (mocked `step_up_required`), the dialog appears, and a correct code saves.
  - A `panel.set` failure shows the alert and allows retry or skip.
  - A reload after step 4 lands on the Overview.
  - "Go to the Overview" carries `flash.audit`.
  - Axe in all eight projects at steps 5 and 6.
- Budget: JS +1.5 KB, CSS +0.2 KB.

**Step C3. Budget, docs, website, screenshots, visual review and manual checks.**
- Files:
  - `web/scripts/size-limits.mjs` (the measured `signInSetupIcons` entry and the `BUDGET` comment, waiting for the maintainer's approval);
  - `CHANGELOG.md` (`### Sign-in, setup and status icons` under `## Unreleased`);
  - `docs/security.md` (two rows), `docs/ui.md` (already in A1; check it again);
  - `docs/roadmap.md` line 61 (the screen-reader pass);
  - `site/` data (features copy: passkey sign-in and the guided setup) and `site/public/screens` from the CI `site-screens` artifact;
  - `docs/design/auth/shots/` and `docs/design/icons/shots/`, light and dark at 1280 and 390, for the visual review.
- Tests: the full Playwright suite in all eight projects, the screens capture, `npm run check` (contrast and the no-triangle gate), and `size-check.mjs`.
- Budget: the measured totals replace the estimates.

## Test plan

- **Unit (`node --test scripts/*.test.mjs`):** contrast pairs and the usage gate (failing fixture `.note { color: var(--amber) }`), `icons.test.mjs`, `otp.test.mjs`, `password.test.mjs` and `no-triangle.test.mjs`.
- **Go:** `invalid_credentials` bodies identical and without backticks (`internal/api`), and `TestCodesListsEveryEmittedCode` plus `TestDNSNotReadyCodesMatchWeb` (`internal/domaincheck`). Existing auth tests unchanged.
- **Playwright with axe,** per step as above, in **desktop, phone-390, phone-320, zoom-200, dark, reduced-motion, forced-colors and webkit**. Each changed screen has zero axe violations, no overflow at 320 px, and 44 px targets (the existing `setup.spec.ts:483` target test is extended to the new controls).
- **Visual review:** screenshots of every mockup state in light and dark at 1280 and 390, side by side with the mockups, signed off by the maintainer.
- **Manual, on a fresh 1 GB VPS:**
  1. Install, then open the panel on the IP address. The token step shows the real file path.
  2. Complete setup with a real domain at step 5. Done says "Waiting". The certificate arrives, and the Overview's Getting started shows the domain done.
  3. Sign out and sign in on the domain. The passkey button shows on the domain and not on the IP. Add a passkey in Settings › Security, then sign in with it, cancel once, and sign in again.
  4. Rerun setup on a second VPS and skip step 5. The IP still works and the Overview reminds you.
  5. On a phone (iOS Safari): code autofill from the password manager fills all six cells, and the card has no zoom or overflow.
  6. VoiceOver pass over sign-in, the code cells, the stepper and step 5.
  7. Idle RSS and CPU are unchanged against `main` (one reading, as a sanity check: no new background work).

## Reviews

| Batch | Steps | Required reviews |
|---|---|---|
| A | A1–A3 | `reviewer`; **`accessibility`** (icon semantics and hidden output unchanged, contrast tokens in every block including more contrast and forced colours, the field-error style, the single-link alert); **`footprint`** (tokens in every block, the `Icon` chunk placement); **visual review with screenshots** against `docs/design/icons/` |
| B | B1–B2 | `reviewer`; **`security`** (passkey Cancel and the challenge lifetime, the `invalid_credentials` text change with no enumeration difference, Show password, the footer with no fingerprint, "Start again" and the pending row); **`accessibility`** (the card, PasswordField, Caps Lock, the code cells under every project, the passkey waiting state and focus return); **`footprint`** (the auth route chunks); **visual review** against mockups 01 and 03 |
| C | C1–C3 | `reviewer`; **`security`** (the panel step in setup: session and CSRF, `panel.set` under fresh two-factor, the step-up fallback, no lock-out path, the address hint only for the admin); **`accessibility`** (stepper and phone bar, live rules, recovery codes, the step 5 fieldset and DNS status, Done); **`footprint`** (the measured `signInSetupIcons` entry, the `BUDGET` comment, CSS against the allowance); **visual review with screenshots** against mockups 02 and 03, signed off by the maintainer |

`systems` is not required: no distributed state, failure modes or upgrade paths change.

## Open questions

- **Q1. A `sign-in` view on the public website.** DECIDED yes (maintainer, 2026-12-11). Recommended yes: one desktop shot with the passkey button, from mocked `setup/status`, under the existing demo-data guards. About +80 KB in `site/public/screens`. No setup-step view, because the two-factor step would publish a QR code and key; a mocked fake key is possible but adds little.
- **Q2. The JS budget raise.** DECIDED: approved by the maintainer 2026-12-11, about +5.2 KB JS and +2 KB CSS; the measured figure goes in at C3 under the usual rounding rule. About +5.2 KB (measured in C3) on top of plans 0019 and 0020. Each needs the maintainer's written approval.

## Review round 1

Reviewer verdict: CHANGES NEEDED (2026-12-11). All three findings are resolved in this revision.

| # | Finding | Resolution | Where |
|---|---|---|---|
| 1 | "Amber is never text" was only a rule: `contrast-check.mjs` checks colour pairs, not where a token is used. | A usage gate in `contrast-check.mjs` scans `app.css` and every Svelte `<style>` block. `color: var(--amber \| --info \| --ok)` is allowed only in the `.icon-*` tone rules. Border, outline and box-shadow uses stay allowed. `--red` may be text. The step A1 failing fixture is now `.note { color: var(--amber) }`, with further failing and passing fixtures. | D1 (usage gate), step A1 tests, Test plan |
| 2 | The DNS check codes are emitted by `internal/domaincheck/check.go`, not `internal/domains`. | `domaincheck` exports a sorted `Codes` list, and `TestCodesListsEveryEmittedCode` (using `go/ast` on `check.go`) keeps the list exact. `TestDNSNotReadyCodesMatchWeb` lives in `internal/domaincheck`. It filters `Codes` to those whose `copy.go` heading starts with "▲", reads the `DNS_NOT_READY` array from `web/src/lib/domains.ts`, and asserts equality. It fails, never skips, if the constant is missing, and its comment names the web file. | D4, step A2 files and tests, Test plan |
| 3 | D9: `abort(reason)` would reject with the reason rather than an `AbortError`, so Cancel could surface as an error. | Cancel calls `controller.abort()` with no argument. `getPasskey` also treats `signal.aborted` in its catch as `PasskeyCancelled`. Step B1 adds a test, on both sign-in and two-factor: Cancel shows the polite "cancelled" status in the status region, the alert region stays empty and unfocused, and no `passkey/login` request is made. | D9, step B1 tests |
