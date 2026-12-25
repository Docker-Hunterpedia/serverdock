# The Compose suite

One directory per key of the Compose schema and case (`testdata/<key>/<case>/`): a file and what
becomes of it. `docs/compose-support.md` is made from them; see `../conformance_test.go`.

## Real files

Counted once, after plan 0044 step B3 (2026-12-24): `docker/awesome-compose` at commit
2fee7d3e736cd8a6576bdbc8ac8b85508b5f5959, the 35 sample stacks its README links, without any
variable. **4 of 35 load unchanged** (gitea-postgres, nextcloud-postgres, postgresql-pgadmin,
wordpress-mysql). Most of the others build an image or mount a folder of their repository; further
refusals are networks of their own, `secrets`, `platform`, `stop_signal` and other restart rules.

Counted again after anonymous volumes and the new notes: still 4 of 35. A second sample, the files of 29
ready-made self-hosted apps: 3 of 29 load without variables, 4 once they are filled.

Counted again after step B6 (2026-12-25), with variables filled, env files pasted and "only data"
answered where it may be asked, without shared volumes: **8 of the 29 ready apps**, and of the samples
**4 of 35 in real use, 5 as the upper bound** (prometheus-grafana loads only if its two mounted
configuration folders are called data).
