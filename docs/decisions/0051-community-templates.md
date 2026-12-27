# 0051 — Community templates from the Dokploy catalogue

**Status:** accepted. **Date:** 2026-12-26. **Who decided:** the maintainer. **Amends:** the Phase 3 line of [plan 0044](../plans/0044-config-file-adopt-up-and-templates.md) about other products' catalogues and logos, and point 3 of [ADR 0042](0042-size-ceilings-until-phase-2-closes.md).

**Context.** ServerDock had eight templates, written from each project's own documentation and installed with their real images by CI. That is far too few to choose from. [Dokploy/templates](https://github.com/Dokploy/templates) holds several hundred under the MIT licence.

**Decision.**

1. The maintainer decided to import that catalogue, with its logos. This replaces what plan 0044 left for Phase 3.
2. The import is a tool (`internal/templates/importer`), not part of the server. It writes one file, `templates/community.zip`, which is embedded in the binary. There is still no remote catalogue. A template can do nothing a pasted Compose file cannot: the same reader checks it. The tool also adds what an install through ServerDock needs: a PostgreSQL, MySQL, MariaDB or MongoDB service without a health check gets one, and the services that use a database wait until it is healthy.
3. What cannot be translated faithfully is left out, never approximated. From commit `9e71cec`, 433 of 852 are taken. The tool prints every one it leaves out, with the reason.
4. The API and the panel tell the two kinds apart (`origin`: `serverdock` or `community`). Our own template wins over a community one of the same app.
5. No community app is reachable without a login until a person says the first account is theirs: every one is of the kind `setup`. Its ports are published on the server's own address only, or not at all.
6. The licence notice is in `NOTICE`. The names and logos belong to their owners.

**Not tested.** ServerDock does not test community templates, on any processor. Their images are not pinned by digest, many use `latest`, and nobody has checked their first accounts or default passwords. A test installs each one through the real install path as far as the deployment, which proves that the file is accepted, not that the app works.

**Importing again.** Download the repository at a commit, convert the logos to 80 by 80 WebP files named `<id>.webp`, and run:

```sh
go run ./internal/templates/importer -src <checkout> -logos <folder> -commit <commit>
go test ./internal/templates/...
```

Read the printed list, update the commit in `NOTICE` and here, and look at the size.

**Size.** The release build, `gzip -9`, measured 2026-12-26:

| | without the file | with it | difference |
|---|---|---|---|
| server, amd64 | 26,378,633 | 27,454,647 | 1,076,014 |
| server, arm64 | 23,942,809 | 25,022,846 | 1,080,037 |

The server's ceiling is raised from 26.5 to **28 MB** (the larger number plus about 0.5 MB, rounded up to 0.1 MB). The maintainer approved raising it for this catalogue. The slim agent does not carry the file and its ceiling does not change. Idle memory and CPU budgets do not change: the file is opened only when the templates are asked for.

**Consequences.**

- Every release download is about 1.1 MB larger.
- Images of community apps can change or disappear upstream. An installed app keeps running.
- A new import can add or remove templates. An installed app whose template is gone keeps running and gets no updates from the catalogue.
