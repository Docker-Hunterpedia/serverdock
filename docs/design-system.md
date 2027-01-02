# ServerDock design system

The compact look of the dashboard and of the public website, since 2 January 2027. Quiet, black, and tight: neutral greys, rounded panels, one filled button in a view, and colour only where it says something. The approved mockups, with exact markup and measures, are in [`docs/design/compact/`](design/compact/): [projects](design/compact/projects.png), [app](design/compact/app.png) and [Docker](design/compact/docker.png).

The values live in [`web/src/app.css`](../web/src/app.css); this page says how to use them. When the two differ, `app.css` is right. `web/scripts/contrast-check.mjs` checks the contrast of every pair in every theme, and refuses a literal colour outside the token blocks.

## Principles

1. **Say where I am and what I can do.** Every page has a short head: the title and its actions on one row. No small capitals label above it.
2. **Content starts high.** Spacing is tight and even. Counts go in one line, not in large boxes.
3. **One main action.** One filled white button (`--accent`) in a view. All other buttons are quiet, with a line around them. A long tail of actions goes into the "⋯" menu.
4. **Colour means a state.** Green, amber and red are for ok, warning and error, on a dot, an icon or a border, always with a word beside it. Lime is the small accent: usage rings and bars, focus and the mark.
5. **Use the whole width.** Pages fill the window. Short cards sit side by side; only a line of text is kept short.
6. **Honest words.** Say "queued", not "done". Say "unknown" when it is unknown, in a dashed box.
7. **Dark and light are the same page.** Only the tokens change. Light is not white everywhere: a soft grey ground, lighter grey panels and white cards on them. The website is dark only.

## Colours

| Token | Dark | Light | Use |
|---|---|---|---|
| `--ground` | `#000000` | `#e8e8eb` | Behind the menu and the page on a wide screen |
| `--surface` | `#0a0a0b` | `#f4f4f5` | The two panels: the menu and the page |
| `--bg` | `#000000` | `#ffffff` | What stands on a panel: cards, tables, fields |
| `--canvas` | `#000000` | `#f0f0f2` | Under the cards of a project's canvas |
| `--surface-soft` | `#121214` | `#f9f9fa` | Quiet buttons, notes, chips, icon squares |
| `--surface-2` | `#212124` | `#e7e7ea` | Hover, and the current item of a menu |
| `--line` | `#242428` | `#dddde1` | Card and row borders. Decoration only |
| `--line-2` | `#303036` | `#d2d2d8` | Button borders, table head rule |
| `--field` | `#6e6e77` | `#7b7b84` | Borders of inputs and menus (3:1 or more) |
| `--text` | `#fafafa` | `#09090b` | Text and links |
| `--muted` | `#a1a1aa` | `#52525b` | Second line, inactive items |
| `--faint` | `#92929c` | `#63636c` | Labels and hints: the lightest text allowed |
| `--accent`, `--on-accent` | `#fafafa`, `#09090b` | `#18181b`, `#fafafa` | The one filled button |
| `--accent-mark`, `--focus` | `#c8f36a` | `#0a6b45` | Usage bars, focus ring |
| `--red` | `#ff7b72` | `#b42318` | Error: icon, border, and the only status colour allowed as text |
| `--amber`, `--ok`, `--info` | `#f5b83d`, `#4ade80`, `#8ab4f8` | `#a15c00`, `#137333`, `#1d4ed8` | Warning, ok and info icons, never text |
| `--logo` | `#fafafa` | `#fafafa` | Behind an app's own logo |
| `--code-bg`, `--code-text` | `#050506`, `#e8ecf1` | `#0e141b`, `#e8ecf1` | Commands to copy: dark in every theme |

## Type

The system's own font (`--font`), and its monospace font (`--mono`) for commands, versions, addresses and hashes. No font is downloaded.

| Role | Size | Weight | Notes |
|---|---|---|---|
| Page heading | 1.5rem | 600 | Letter spacing -0.02em |
| Section heading | 1.0625rem | 600 | |
| Card heading | 0.9375rem | 600 | |
| Body | 0.875rem, 1rem on a phone | 400 | Line height 1.5 |
| Small | 0.8125rem | 400 | `--faint` or `--muted` |
| Label over a figure, menu group, table head | 0.75rem | 400 to 600 | Sentence case, never all capitals |
| Figure | 1.25rem | 600 | Letter spacing -0.02em |

On the website the heading of the home page and the measured numbers are larger, and body text is 0.9375rem.

## Space and shape

- The page is `--ground`. The navigation and the content are two panels (`--surface`) on it, with 8px between them and around them.
- Corners: 12px for panels and dialogs, 10px for cards and menus, 8px for buttons, fields, icon squares and menu items. Pills are round.
- Cards inside a panel are `--bg`, with 8px between them. Inside a card 0.75rem to 1rem.
- One line (`--line`) around things, no shadows.
- Controls are 2.25rem high with a mouse and 2.75rem (44 px) by touch.
- Icons are inline, stroke only, 1.8 wide. Main buttons have one before their text.
- One breakpoint for the shell: 56.25rem (900 px). Below it the navigation becomes a menu, columns stack, and a page's buttons share a row.

## Page patterns

- **Shell:** the navigation panel and the content panel. On the website the header is a panel, and the content and footer are panels under it. Docs and guides: the side menu and the article are two panels.
- **Page head:** title and actions on one row. The filled button comes first, "⋯" last. At most one short line under it.
- **Counts line:** the figures of a page in one line, each a bold number and a word, with a coloured dot when it is a state ("● 7 running").
- **Rings:** a small ring beside a CPU or memory figure shows how much of the limit is used. The figure is always written too.
- **Tabs:** one row, each with an icon and a word, the current one underlined.
- **Segmented control:** for a few views of the same thing (Containers, Images, Volumes). The current one has the `--surface-2` fill.
- **Compact rows:** lists and tables with one line of text and one small line under it, the state as a pill, and "⋯" at the end.
- **Two columns (`.duo`):** cards side by side while each keeps 25rem. A form is on the left, what it does is on the right.
- **Settings page:** the list of sections, each with an icon, beside its cards. A section that deletes things is last, with a red border.
- **List with search:** search first, then chips to filter, then cards. The whole card is the link.
- **Board:** the services of a project as cards, with lines between those that use each other.
- **Empty page:** say what belongs here, why it is useful, and offer the one button that adds it.

## The dashboard

- **Home** (`/`) is the first page: the figures of the server, "Needs attention" (it folds, and a line can be hidden until it changes), a short getting-started list and the recent deploys. The list of projects is "Your projects" (`/projects`).
- **Calm menu.** Home, Projects, Databases, Templates; under "Infrastructure" Servers, Docker, ShieldDock, Monitoring; under "Settings", whose heading opens all settings, four groups that fold: Account, Server, Apps and builds, Maintenance. One group is open at a time. Pages that are only worked from another page (Moves, Change requests) are not listed: the search finds them, and that page links to them. At the foot: Update when a release waits, Guides, Support, the account, the button that closes the menu, and what ServerDock itself uses.
- **Header bar** (wide screens): the server switcher on the left where a page differs per server; on the right the search, the time in UTC and the bell. The bell holds "Needs attention" and the change requests, read when it is opened.
- **Server switcher.** One button that names the server shown, with its state, and opens the list of servers, "Add server" and "All servers". It is not shown with one server. A long list has a filter.
- **Account menu.** Name and role; Security, Sessions, Devices; the theme as a small switch; Sign out. It is as wide as the menu.

## Where a button is

- **In one of three places:** the page's head, a card's head, or an action row of a card (`ActionRow.svelte`: a name, one sentence about what it does, the button at the end of the row). A form keeps its submit button under its fields.
- **Says what it does,** with the count or the target where there is one: "See 4 waiting updates", not "Updates".
- **No menu for one entry.** A "⋯" or menu button with one thing in it is that button instead.
- **Row actions stand at the row's end,** right-aligned under the heading "Actions". The one thing done often is a button on the row (Stop or Start in the list of services).
- **Several related actions are one button** that opens a list, each with a sentence, its count, and "Nothing to clean up" where there is nothing. "Clean up" on the Docker page is the pattern.
- **Deleting is last,** in a "Danger zone": one action row for each, with red buttons.

## On a phone

- **Lists are lines,** not cards of labels and values (`Line.svelte`, given to `ResponsiveTable`): the name with its state and at most one action, then the facts as one muted sentence, and a note only when there is something to say. A value that says nothing takes no line.
- **The menu** is behind one button; the bell and the account stay in the top bar.
- **Jump to a setting.** A long settings page lists its parts beside it on a wide screen; on a phone the button "Jump to a setting" lists them.

## Words

- Short, plain sentences. The button says what happens: "Install Ghost", not "Submit".
- Sentence case everywhere. No exclamation marks, no emoji.
- An error says what happened, what did not change, and what to do next.
- A dangerous dialog names the exact target, and its button repeats the action.

## Accessibility

WCAG 2.2 AA. Text 4.5:1, control borders and icons 3:1, in both themes and with more contrast switched on. Every control has a visible 3 px focus ring. A state is never colour alone. Nothing moves when reduced motion is on. No page scrolls sideways at 320 px, or at 200% text.
