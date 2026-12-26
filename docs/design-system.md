# ServerDock design system

The look of the dashboard since 26 December 2026, and of the public website. Quiet, black, and readable: neutral greys, one filled button on a page, and colour only where it says something.

The values live in [`web/src/app.css`](../web/src/app.css); this page says how to use them. When the two differ, `app.css` is right. `web/scripts/contrast-check.mjs` checks the contrast of every pair in every theme, and refuses a literal colour outside the token blocks.

## Principles

1. **Say where I am and what I can do.** Every page has one large heading, one sentence under it, and its main actions at the right.
2. **One main action.** One filled button (`--accent`) on a page. All other buttons are outlined. A long tail of actions goes into the "⋯" menu.
3. **Colour means a state.** Green, amber and red are for ok, warning and error, on the icon or the border, always with a word beside it. Lime is the small accent: usage bars, focus and the mark.
4. **Use the whole width.** Pages fill the window. Short cards sit side by side; only a line of text is kept short.
5. **Honest words.** Say "queued", not "done". Say "unknown" when it is unknown, in a dashed box.
6. **Dark and light are the same page.** Only the tokens change. The website is dark only.

## Colours

| Token | Dark | Light | Use |
|---|---|---|---|
| `--bg` | `#000000` | `#ffffff` | The page |
| `--surface` | `#0a0a0b` | `#ffffff` | Cards, fields, dialogs |
| `--surface-soft` | `#121214` | `#f7f7f8` | Outlined buttons, notes, chips, icon squares |
| `--surface-2` | `#212124` | `#ececee` | Hover, and the current item of a menu |
| `--line` | `#242428` | `#e4e4e7` | Card and row borders. Decoration only |
| `--line-2` | `#303036` | `#d9d9de` | Button borders, table head rule |
| `--field` | `#6e6e77` | `#81818a` | Borders of inputs and menus (3:1 or more) |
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
| Page heading | 1.875rem, 1.625rem on a phone | 600 | Letter spacing -0.035em |
| Section heading | 1.0625rem | 600 | |
| Card heading | 0.9375rem | 600 | |
| Body | 0.875rem, 1rem on a phone | 400 | Line height 1.5 |
| Small | 0.8125rem | 400 | `--faint` or `--muted` |
| Label over a heading or a figure | 0.6875rem | 600 | Capitals, letter spacing 0.09em. Sparingly |
| Figure | 1.375rem | 600 | Letter spacing -0.03em |

## Space and shape

- Between cards 1.125rem. Inside a card 1rem and 1.25rem. Between buttons 0.5rem. Between fields 1rem.
- Corners: 0.75rem for cards and dialogs, 0.625rem for strips and menus, 0.5rem for buttons, fields and icon squares, 0.4375rem for menu items and pills.
- One line around things, no shadows.
- Controls are 2.25rem high with a mouse and 2.75rem (44 px) by touch.
- One breakpoint: 56.25rem (900 px). Below it the sidebar becomes a menu, columns stack, and a page's buttons share a row.

## Page patterns

- **Page head:** small label, heading, one sentence, actions at the right. The filled button comes first, "⋯" last.
- **Strip:** three to six figures in one bordered row, 2 × 2 on a phone.
- **Two columns (`.duo`):** cards side by side while each keeps 25rem. A form is on the left, what it does is on the right.
- **Settings page:** the list of sections beside its cards. A section that deletes things is last, with a red border.
- **List with search:** a full-width search first, then chips to filter, then cards. The whole card is the link.
- **Board:** the services of a project as cards, with lines between those that use each other.
- **Empty page:** say what belongs here, why it is useful, and offer the one button that adds it.

## Words

- Short, plain sentences. The button says what happens: "Install Ghost", not "Submit".
- Sentence case everywhere. No exclamation marks, no emoji.
- An error says what happened, what did not change, and what to do next.
- A dangerous dialog names the exact target, and its button repeats the action.

## Accessibility

WCAG 2.2 AA. Text 4.5:1, control borders and icons 3:1, in both themes and with more contrast switched on. Every control has a visible 3 px focus ring. A state is never colour alone. Nothing moves when reduced motion is on. No page scrolls sideways at 320 px, or at 200% text.
