# Design references

- `home-a-mockup.dc.html`: the Home mockup the maintainer approved on 2026-11-29 ("A · Quiet dark"), as authored on the design canvas. Image sources are canvas uploads (`/_blob/…`) and do not resolve here; the images are the committed screenshots in `site/public/screens/` and the wireframes in `docs/wireframes/`.
- `home-a-mockup-1440.png`: that mockup rendered at 1440 px wide.

The binding spec is plan 0014 Revision 4. Where the plan and the mockup differ, the plan wins; the plan lists its deliberate deviations. The mockup has no phone render: at 390 px it overflows, so the phone layout is written in the plan instead.

## M3b mockups (plan 0005, steps 13 and 14)

Static HTML previews of the M3b screens, made before the real UI is built. They are previews for plan 0005 steps 13 and 14, **pending the maintainer's visual review**; nothing here is built yet. Each file is self-contained (inline CSS from the tokens in `web/src/app.css`, no external requests), shows every state as a labelled "State: ..." block with sample data, and has a theme toggle (`?theme=light` opens the light theme).

Step 13 (Environment):
- `m3b-environment.html`: empty, plain and secret rows, not deployed yet, read-only "Set by ServerDock" variables, "Saved as version 7" with Deploy now.
- `m3b-environment-errors.html`: field errors with the error summary, too large, changed elsewhere (409), `env_lost`, save failed with typed input kept.
- `m3b-environment-reveal.html`: the reveal step-up dialog, value shown with Hide and Copy.
- `m3b-environment-new.html`: New service with the optional Environment variables disclosure.

Step 14:
- `m3b-settings.html`: Resources, Network, Strategy forced to stop-first.
- `m3b-settings-storage.html`: Storage (empty, filled, bind mounts off, saved not yet deployed, notices, errors).
- `m3b-registries.html`: Settings > Registries (empty, filled, add, edit, errors, private-address warning, delete).
- `m3b-dialogs-overview.html`: Delete service (with and without volumes, "kept: in use"), Rollback warnings, Overview (Server card, pre-28 warning, version change with Acknowledge, out of memory).
- `m3b-deploys-services.html`: Deploy detail (env version, limits, mounts, failed with oom) and the Services list with the Memory column.

Renders are in `renders/` (`m3b-<screen>-<1440|768|375>.png` in the dark theme, plus `-1440-light.png`). Regenerate them with `node docs/design/tools/render-mockups.mjs [prefix ...]` (Playwright must already be installed; ImageMagick, if present, reduces the PNGs to a 64-colour palette).

Where the mockups differ from the plan text, for the maintainer to confirm:
- Variable rows and mount, registry and Services tables become stacked cards below 1024 px, not 768 px. With the side navigation, only about 480 px of content is left at 768 px, which broke the editable rows. The existing read-only tables keep the app's 768 px switch.
- Existing variable names are read-only; to rename one, Remove and add again. A saved secret has a Replace link beside "Hidden" (not named in the plan).
- A secret typed into a new row is masked while typed.
- Wording of the env_lost banner, the write-token rollback refusal, the pre-28 warning, the delete and kept-volume results and the OOM reason is a proposal.
