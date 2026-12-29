# Handover: repacking templates/community.zip

**State: paused, work in progress. Do not merge yet: speed and memory after the change are not measured.**

## Why
Make the program smaller without losing anything. The size ceiling is now 40 MB (ADR 0064), so this
is optional. It is wanted only if it stays simple and memory and speed do not get worse.

## Done (branch wip/repack, from feat/phase-3a at 3c151f9)
- New layout: `index.json` (now with `part_size`), `text/00`... (a tar of the compose.yaml and
  template.toml of 64 templates each), `<id>/logo.webp` stored.
- Reader (`internal/templates/community.go`): the list reads only the index; one template unpacks one
  part as a stream; nothing is kept. Limits: index 1 MiB, part 2 MiB, text file and logo 64 KiB.
- Importer writes the new form. It reads only the new form when it looks for earlier versions.
- `templates/community.zip` was converted. The same input gave the same bytes twice.
- Tests: every template, logo and the index are the same bytes as before (one digest, commit
  9e71cec); damaged archives are refused.
- The website loader needs no change by reading the code (it uses only index.json and the logos).

## Numbers
| | before | after |
|---|---|---|
| community.zip | 1,435,726 B | 1,034,470 B |
| community.zip, gzip -9 | 1,084,642 B | 761,834 B (322,808 B less) |
| list templates | about 9-11 ms, 2.26 MB, 20.7k allocations | not measured |
| open one template | about 10-12 ms, 2.30 MB, 21.8k allocations | not measured |
| read one logo | about 4.7-5.1 ms, 1.03 MB, 7.1k allocations | not measured |
| heap kept after opening all | under 0.1 MB | not measured |

Timings are from a busy machine. The size of the whole program was not measured.

## Tested
`go vet ./internal/templates/...` and `go test -count=1 -short ./internal/templates/...` passed.

## Not tested
- The long test that installs every community template (skipped by `-short`), the other packages
  (`internal/api`, `cmd/serverdock`), linters.
- A website build and the browser tests of the templates pages.
- `.github/scripts/binary-size.sh`.

## Open points and next step
1. Measure before and after in turn on a quiet machine with the same benchmark (list, open one, logo,
   kept heap). Put a benchmark in `internal/templates`: list `listed`, `lookup` over ids spread across
   all parts, and `Logo`.
2. If memory or speed is worse, drop the branch or try smaller parts (32 templates saves about 9 KB
   less).
3. Merge feat/phase-3a, run the full tests of the templates, api and cmd packages, measure the
   program as CI does, and write the numbers into ADR 0064 (first bullet) and docs/architecture.md.
   Do not change the ceiling or the decision of ADR 0051.
