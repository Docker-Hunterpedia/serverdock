# Handover: server pages, accessibility and review fixes (plan 0049 S6)

Branch `wip/a11y`, with `feat/phase-3a` merged in. This note is deleted at the end.

## State

- The accessibility findings and the points of three reviews are built, except the small ones below.
- The maintainer approved the server pages as they are at 9a34d8f1: only accessibility fixes and real faults change them.
- Fixed since the merge: a sign-in with a reset code ends the session before it; a late 401 of an old session is
  ignored; a proxy's 5xx page is a lost answer; a 403 after a lost answer stops the chain; the open dialog says the
  result in words; a page opened while a change goes on reads again when it ends.

- From the third reviews: a refused or lost sign-out is said, not shown as done; after a lost answer nothing is said to
  have ended that is not known to have; a first step that was partly done is not "not started"; the terminal's result is
  said when its switch goes; the Disk tab shows the approved line under empty items again; the key form refuses a private
  key in the name and a second line.

## Open, not blocking

- `HostRun.svelte`: an unreadable answer to the code check is thrown on, and the dialog says nothing. With no
  connection the page can say "not started" together with "may or may not have gone through".
- A change that ends while another modal dialog is open is filled into an inert region and may not be read out.
- Sizes of what can be freed may be read twice when the Disk tab is opened during a change.
- The sign-in functions that `web/scripts/session.test.mjs` tries are listed by hand.
- Not tested: WebKit, a real screen reader, a real root helper.

## At the merge

The screenshot check reports stale, because `web/src` changed.
