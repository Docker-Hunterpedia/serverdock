# 0057 — Shared variables

Date: 2026-12-29. Status: accepted (plan 0051 D5 to D9).

## Context

A value that several services use (a password, an address) had to be written into each of them,
and changed in each of them.

## Decision

- A project has shared variables in two scopes: the project (seen by it and its environments) and
  one environment. A value refers to one as `${{project.NAME}}` or `${{environment.NAME}}`;
  `$${{project.NAME}}` is that text itself. Any other `${{` is literal.
- Versions are sealed rows known by their id only, never by owner and number, so that a row can
  change its project without being sealed again. A deploy records the two ids it used.
- A variable is marked as a reference only when a new or changed value holds the syntax. Old
  literal text never becomes a reference. Only a signed-in administrator adds or changes one.
- References are filled in at deploy, build and comparison, in one pass, never at save or read.
- A preview never fills one in: its branch can write variables. Managed databases cannot use them.
- Setting and revealing shared values need a signed-in administrator; revealing also a one-time
  code. No other action returns a value.

## Consequences

- A change reaches a service at its next deploy.
- Rolling back to a version that would fill in other values than a redeploy needs an
  administrator; a side that cannot be filled in counts as different.
- Values under 8 characters are not hidden in logs, as for other variables.
- Going back to v0.2.0 needs the database backup made before the upgrade.
