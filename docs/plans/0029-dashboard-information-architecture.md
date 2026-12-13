# Plan 0029: Dashboard information architecture

Status: DRAFT (not yet reviewed). Web only; no Go, no new action, no new dependency.

## Why

The maintainer reports that a first-time user feels lost on the dashboard, that the sidebar cannot be closed or folded, and
that the theme control looks rough. Related products (Coolify, Dokploy, Railway, Render, Vercel) group the sidebar, give
every list page its "New ..." button in the same corner, and lead a new project through a short checklist.

## Information architecture

Sidebar (labelled groups; every URL stays as it is, so no redirects are needed):

| Group | Items | Holds |
|---|---|---|
| (top) | Overview | health, needs attention, getting started, usage, activity |
| Apps | Services | services and Compose stacks (`/services`, `/compose`); primary action "New service" |
| Apps | Databases | PostgreSQL, MySQL, Redis; primary action "New database" |
| Infrastructure | Docker | containers, images, volumes, networks (read-only inventory, reviewed prune) |
| Infrastructure | ShieldDock | host security checks and exposure |
| Infrastructure | Servers | `/settings/servers` (page owned by the remote-servers work): list, add, revoke. Current-page marking excludes it from Settings |
| (bottom) | Settings, Sign out | Settings home with its section pages; theme control; ServerDock's own figures |

Page headers keep one pattern (already used by Overview, Services, Databases, Docker, ShieldDock): the `h1` and a one-line
subtitle on the left, the actions on the right, the primary action last. Settings keeps its card home (plan 0027).

Service detail tabs, ordered by how often they are used: Deploys, Logs, Environment, Domains, Builds, Settings (Logs moved
up from fifth; the rest keep their relative order).

## First-run path (Overview)

The Getting started card (plan 0020 D8) stays the one place. It shows only while the server says it is not hidden and not
all done, and every item is read from state, never assumed:

| Item | Done when | Read from |
|---|---|---|
| Deploy your first app | a service exists | `overview.setup` step `first_service` |
| Add a domain | the panel has a domain | `overview.setup` step `panel_domain` |
| Secure sign-in with a passkey (new, after the domain) | at least one passkey is saved | `auth.passkeys_list` (read only while the card shows) |
| Set up backups: S3 target | a target is saved | `overview.setup` step `s3_target` |
| Set up backups: passphrase | a passphrase is set | `overview.setup` step `backup_passphrase` |
| Add a notification channel | a channel exists | `overview.setup` step `notification_channel` |

If the passkey list cannot be read the item is left out (nothing is claimed). Two-factor sign-in stays stated as done at
account creation (it cannot be undone). The "No services yet" card gains links to a Compose stack and a database.

## Sidebar behaviour

- Desktop: a button at the top folds the 14.5 rem sidebar to a 4.75 rem icon rail. Its accessible name is fixed
  ("Sidebar"); `aria-expanded` carries the state, and only the icon and tooltip text change ("Collapse sidebar" /
  "Expand sidebar"). Labels stay in the DOM (visually hidden); group headings become hairlines. ServerDock's figures stay
  in compact form (RAM and CPU as short lines, the version in the block's tooltip and kept for screen readers). Focus stays
  on the button. The choice is kept in `localStorage['sd-sidebar']` (`collapsed`; expanded removes the key), in try/catch.
- Rail tooltips: hovering or focusing an icon shows its name in one fixed tooltip (WCAG 1.4.13): it stays while the pointer
  is on it, Escape dismisses it, and it is hidden from the accessibility tree (the name is already the control's name). The
  compact theme icons use the same tooltip.
- Phone: the drawer is unchanged (Menu opens it, Escape closes and returns focus to Menu) and gains a visible "Close
  navigation" button, 44 px, that also returns focus to Menu. The rail, and the compact theme control, apply only from
  900 px up, whatever is stored.

## Theme control

Light / Dark / System as one pill of three icon-and-word segments (sun, moon, monitor), still a `fieldset` named Theme with
three radios, so keyboard (arrows) and screen readers are unchanged. The chosen segment is raised, bold and outlined (not
colour alone). In the rail it stacks as three icon-only segments with the words kept for screen readers.

## Budget

JS total 323,084 B gzip against the 350,000 B hard budget (unchanged); the per-track allowance gains `dashboardIa` +1,600 B
(measured +1,184 B at first, about 1,600 B with the rail tooltip and compact figures) in `web/scripts/size-limits.mjs`, the file `npm run build` and CI check.
CSS stays inside its 20 KB allowance. The maintainer said raising it is acceptable.

## Tests

`web/e2e/shell.spec.ts` (grouped lists, rail toggle with persistence, drawer Close), `overview.spec.ts` (passkey step),
`domains.spec.ts` (tab order). Existing theme tests still pass unchanged (same group, radio names, `data-theme`, storage key).

## Not done here

Moving Compose into its own page, per-page tab changes for Settings and Docker (already tabbed or card-based), and a
collapsible "Apps" group are left for a later plan.
