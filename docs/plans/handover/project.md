# Handover: plan 0051 (project page and shared variables)

Branch `wip/project`. All steps are built. `feat/phase-3a` with Stop and Start is merged in.
Delete this note after the merge.

## State

- S1 to S12: built. S13: guides, Guide links, website data and API files are done; the guide
  pictures are missing (`docs/guides/images/project-page-canvas.webp`, `project-page-grid.webp`,
  `project-settings.webp`, `shared-variables.webp`; `site/scripts/guide-screens.mjs` has the lines).
- Migration `0037_project_page.sql`. Shared variables is ADR 0065.
- Networks (0053): add the tab in `web/src/routes/(shell)/projects/[project]/+layout.svelte`.

## Reviews

Security and systems reviewed S1, S2 and S6 to S9 at commit 2117b6b and required changes; they are
made and have tests, and nobody has checked them. S10 to S12, S3 to S5 and the merge with Stop and
Start have had no review. Needed: security, systems, accessibility, footprint, reviewer.

## After the three reviews of 4a4ced24

Accessibility: its seven required changes and the cheaper points (`web/e2e/project-a11y.spec.ts`);
the approved screens are followed where nothing is lost. Security: its two required changes and the
minors. Systems: its four required changes, the missing tests, and the two smaller points;
`projects.delete` now queues the whole delete itself, and migration 0037 also adds two columns to
`builds`. None of these changes has been reviewed again. Footprint has not answered.

## Not tested

`golangci-lint`, the website build, a browser test of the
delete dialog, the Docker browser specs (`*.docker.spec.ts`), and no test is only about the
railpack and adopted writers keeping the shared mark.

As root, 8 SSH, terminal and updates tests of `cmd/serverdock` fail, and one IPv6 test of
`internal/netpolicy` fails on a machine without IPv6.
