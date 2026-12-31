-- 0037: newer commits after a start (docs/plans/0066 Part 1). Never edited once merged.

-- The host's fixed id of the repository, learned from a verified push of it. A name alone
-- is no proof: somebody else can come to hold it.
ALTER TABLE git_sources ADD COLUMN repo_id TEXT;
-- The result of the last check: when, the branch's newest commit, and one of the fixed
-- codes of internal/deploy/missedpushes.go. Cleared when repository or branch changes.
ALTER TABLE git_sources ADD COLUMN check_at TEXT;
ALTER TABLE git_sources ADD COLUMN check_commit TEXT;
ALTER TABLE git_sources ADD COLUMN check_result TEXT;
-- The warning about the repository ('other' or 'moved') is kept apart: a host that stays
-- silent must not clear it.
ALTER TABLE git_sources ADD COLUMN repo_warning TEXT CHECK (repo_warning IS NULL OR repo_warning IN ('other', 'moved'));
ALTER TABLE git_sources ADD COLUMN repo_warning_at TEXT;
