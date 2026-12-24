# 0040 — A database is upgraded by a dump into a new volume, and only when its own user owns everything

**Status:** accepted for plan 0042, track D. **Date:** 2026-12-24.

**Context.** A new major version of Postgres, MySQL or Redis cannot simply start on the files of the old one: Postgres refuses, and MySQL and Redis convert them for good, so that the old version cannot read them again. In-place tools (`pg_upgrade`) need both versions in one image, which the official images do not have.

Loading a dump has a danger of its own. ServerDock loads it as the database's superuser, and loading runs code that is in the dump: the functions behind `CHECK` constraints, domains, indexes and materialized views. The security review showed it on real images: a role that could only create tables wrote such a function. On the old server it could do nothing. After the load it had made itself a superuser on the new one, and every comparison was equal.

**Decision.**

1. **Dump and load into a new, empty volume,** from a backup that was uploaded and verified. The database is down meanwhile. The old volume is never written to and is kept until a person removes it.
2. **A Postgres upgrade is refused while any role without superuser rights, other than the database's own user, owns anything** in any database of that server. It is asked in the check, when the upgrade is queued, and again with the app stopped, as the last thing before the dump. The message names the role and what it owns, so that a person can hand it to the database's user (`REASSIGN OWNED`).
3. **What does not come along is listed line by line,** and each line must be accepted: other roles and databases, rights and restrictions, changed server settings, functions that run with their owner's rights.
4. **A managed database never starts with an image of another major version on its present volume,** whether by a deploy, an automatic update or a rollback.
5. **The way back starts the old version on the old volume** and makes no backup first: that would need the new version to run, which may be the reason for going back.
6. **MongoDB and ClickHouse have no upgrade** for now.

**Consequences.**

- The upgrade takes as long as a backup and a restore, and needs the disk space for a second copy.
- Databases with several owning roles must be changed first, or upgraded by hand. That is on purpose.
- The comparison covers names, row counts and the number of objects, not the values inside the rows. The guide says so.
- What is written after the upgrade is not in the old volume. The panel says so before the way back.
- Nothing new runs at idle. A retry timer exists only while a helper container of an interrupted upgrade cannot be removed.
