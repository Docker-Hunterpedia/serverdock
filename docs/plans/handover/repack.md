# Handover: repacking templates/community.zip

**State: finished, ready to review and merge.** (This note is deleted at the merge.)

- New layout: `index.json` (with `part_size`), `text/00`... (a tar of the compose.yaml and
  template.toml of 64 templates each), `<id>/logo.webp` stored. The layout and the limits against a
  damaged archive are described in `internal/templates/community.go`.
- Every template, logo and the index are the same bytes as before (`community_test.go`).

## Numbers (2026-12-30)
| | before | after |
|---|---|---|
| program, linux/amd64, gzip -9 | 28,034,220 | 27,712,093 |
| list templates: B / allocations | 2,265,692 / 20,682 | 2,103,534 / 17,246 |
| open one template | 2,297,111 / 21,828 | 2,195,092 / 20,038 |
| read one logo | 1,034,325 / 7,109 | 871,632 / 3,677 |
| heap kept after opening all | about 82 KB | about 83 KB |

Times (6 pairs, busy machine), after / before: list 0.81-1.27, open one 0.87-1.11, logo 0.61-0.89.

## Not tested
arm64 size, `go test ./...` of the other packages (including cmd/serverdock), a website build,
templates CI workflow with real images.
