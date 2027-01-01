# 0066 — The live demo is the released dashboard with no backend

Date: 2027-01-02. Status: accepted (plan 0072). Adds to [ADR 0013](0013-public-website.md).

## Context

People want to look at the dashboard before they install anything. A demo server would have to be
run, reset and protected, and would show a sign-in form to strangers.

## Decision

- The demo is the dashboard of the published release, built from its tag, as static files. Its
  answers come from sample data inside the page. There is no server and no sign-in.
- It sends nothing. The page's own network functions are replaced, and the policy of the page
  (`connect-src 'none'`, `form-action 'none'`) refuses whatever would still try.
- A fixed bar says that it is a demo. Without the bar every action is refused. Fields for
  passwords, tokens, keys and files are switched off.
- It has its own address and its own Cloudflare Pages project, so it shares no cookies, storage
  or policy with the website. It asks search engines not to list it.
- `web/demo/` never gets into the program: the program's build fails if it finds the demo's
  markers.
- `demo.yml` builds it after a release is published. A failed build leaves the last demo online.

## Consequences

- A page that reads something new needs a sample in `web/demo/`; the browser check names what is
  missing.
- One more thing to look at after a release. The program and its footprint do not change.
