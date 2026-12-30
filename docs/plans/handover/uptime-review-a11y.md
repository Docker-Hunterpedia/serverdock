# Plan 0063 S4: accessibility and usability review of the Uptime page and the app's uptime card (commit d0676bb1)

**Verdict: CHANGES REQUIRED.** Reviewed from the source only. Nothing was run in a browser (see "Not tried"). The work moves behind v0.3.0; these are for when it is picked up again.

The base is good: states are a word with a mark, unknown is not shown as up or down, bars and chart have text, Remove names the check and defaults to Cancel, form errors are tied to Name and Address, the table has card form on small screens.

`page` = `web/src/routes/(shell)/uptime/+page.svelte`.

## Required changes (by impact)

1. **The form can save another server than the one it shows.** page:105-124, 74-78. If the dialog opens before `servers.list` has answered (`?add=` from an app's page, or a quick "Add check"), "Check from" shows "This server", but `input()` sends `suggested()` once the servers are there. "Test now" does the same. Fix: send exactly `form.server`; set the suggestion into `form.server` when the servers arrive (only for a new check where the person has not chosen), or hold the dialog's select until they are loaded.

2. **The state on screen can be old, and nothing says from when.** page:43-63, 240-257. The page reads once and never again, so "Up" may be hours old on a phone left open. Fix: show "Read at HH:MM UTC" beside Refresh (no new idle work needed); reload when the tab becomes visible again if wanted. After Refresh say the result, not only "Updated.": "Updated at 14:20. Shop is down." The down banner (page:256) is not a live region, so a screen reader does not learn of a new outage. The same text twice is also not announced again; the time solves that.

3. **"100 %" is shown after real outages.** `web/src/lib/uptime.ts:22`. Anything from 99.995 rounds to "100". At one check a minute for 90 days that hides about 6 failed answers, beside a bar that says "1 day with an outage". Fix: round down to two decimals, and write "100 %" only when `v === 100`.

4. **An ended certificate reads "0 days left".** page:285-287; `internal/uptime/actions.go`, `out()` (days are clamped with `max(..., 0)`). "0" means both "ends today" and "ended". Fix: send the sign or compare `certificate_ends`, and say "Ended" or "Ends today".

5. **Form errors and the test result are likely off screen on a phone, and stay after edits** (WCAG 3.3.1; position inferred from the layout, not measured). page:165-175, 378-383. The result and `formError` are the last lines of a long form, above the pinned buttons. A server error (refused address, name taken, too many checks) does not move focus or scroll. Fix: after an answer, focus or `scrollIntoView({block:'nearest'})` the message; tie address and name errors from the server to their fields. Clear `tested` and `formError` on any input, or "It answers" stays beside another address. While saving or testing, say so ("Saving…"): today the buttons only get `aria-disabled` and a second press does nothing silently.

6. **A save or test that finishes after Cancel or Escape is lost or lands in the wrong form.** page:145-176. A failed save writes `formError` into a closed dialog and `edit()` then clears it: the person never learns it failed. A late test result can show in the dialog of another check. Fix: keep a number per opening; if it changed or the dialog is closed, show the failure in the page's alert and drop the test result.

7. **A change that worked can look failed, and focus lands on an empty region.** page:43-63, 153-154, 191-192. If the reload fails, `load()` sets `status = ''`, so "Added “x”" is never said, `focusStatus()` focuses nothing, and the operator may add it again. A failing `uptime.get` alone also hides the whole list as "could not load the checks". Fix: always keep the success message; handle the detail's error apart from the list's.

8. **Errors after row actions and "Show" go stale or unseen.** page:82-93, 188-195. `actError` is cleared only by the next row action, so it stays after a successful Refresh or Show and hides `loadError` (page:240). A failed Pause or Remove does not move focus. Fix: clear `actError` in `load()` and `show()`; call `alerts.focus()` after a failed action.

9. **The chosen check is not marked on screen** (1.4.1, 4.1.2). page:278, 395-400. `aria-pressed` has a style only on `.chip` (`web/src/app.css:1663`), so a sighted person sees nothing in the list, and "pressed" is the wrong state for choosing one of a list. Fix: `aria-current="true"` plus a visible mark that is not colour alone and survives forced colours (a bar or a heavier border).

10. **The banner button does not say which check.** page:255-256. "See what happened" opens only the first of several down checks. Fix: one link per down name, or "See what happened to Shop".

11. **The bars are read twice.** `web/src/lib/Bars.svelte:20-23`. The `img` label and the visible text are the same sentence. Fix: `aria-hidden="true"` on the SVG and keep the text (update the two `getByRole('img')` lines in `web/e2e/uptime.spec.ts`).

12. **The chart's text leaves out the gaps** (1.1.1). page:316-320. A screen reader user gets average and slowest, not that there were hours without a good answer. Fix: add "N of 48 half hours had no good answer" (and since when, for the latest gap) to the visible sentence.

13. **The app's card link does not lead to the check.** `web/src/lib/UptimeCard.svelte:32`. All names go to `/uptime`, which shows the first check. Fix: `/uptime?check=NAME`, open it and focus its heading. Show the reason for Unknown or Down there too, and give the link a 44 px target like links in tables (size not measured).

## Smaller, not blocking
- page:182: "taken off every status page" speaks of pages that are not built yet (S6 to S9). Drop it until they are.
- page:274: "Add one to be told…" is also shown to members, who have no Add button.
- page:329-330: an open outage of a paused or unknown check still reads "Not ended" with the error icon, and its length counts the unknown time. Say "Not known to have ended".
- page:78: `?add=` stays in the address, so a reload opens the dialog again. Remove it after opening.

## Not tried
No browser run: my own build and probe test waited in the shared queue and I ended it when the work was moved. So these are unchecked: 320 px and 390 px reflow, 200% text and zoom, contrast in light and dark, forced colours, increased contrast, focus visibility and order, the sticky buttons in the dialog, target sizes, axe, and what a screen reader really says. The builder's own `web/e2e/uptime.spec.ts` covers some of it (no sideways scroll, axe); I did not run it. Items 1, 3, 4 and 6 to 8 follow from the code but were not reproduced.
