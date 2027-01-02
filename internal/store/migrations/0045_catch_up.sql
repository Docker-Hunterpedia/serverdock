-- 0045: catching up missed pushes (docs/plans/0066 Part 2). Never edited once merged.

-- push_proven_at is when a verified push of this repository and branch last showed that
-- pushes reach this app; seen_sha is the newest commit ServerDock has judged. Without a
-- proof a newer commit is only shown.
ALTER TABLE git_sources ADD COLUMN push_proven_at TEXT;
ALTER TABLE git_sources ADD COLUMN seen_sha TEXT;

-- commit_named: 1 when who started the build chose the commit, 0 for a push and for the
-- newest commit of the branch. NULL (a build from before this) means not known.
ALTER TABLE builds ADD COLUMN commit_named INTEGER CHECK (commit_named IN (0, 1));
-- caught_up: ServerDock started the build by itself after a restart.
ALTER TABLE builds ADD COLUMN caught_up INTEGER NOT NULL DEFAULT 0 CHECK (caught_up IN (0, 1));

-- Both say nothing about another repository, branch or switch, and end with the webhook
-- they came through, whoever writes.
CREATE TRIGGER git_sources_proof_ends AFTER UPDATE OF kind, repo_url, branch, auto_deploy ON git_sources
WHEN NEW.kind <> OLD.kind OR NEW.repo_url <> OLD.repo_url OR NEW.branch <> OLD.branch OR NEW.auto_deploy <> OLD.auto_deploy
BEGIN
	UPDATE git_sources SET push_proven_at = NULL, seen_sha = NULL WHERE service_id = NEW.service_id;
END;
CREATE TRIGGER webhooks_proof_made AFTER INSERT ON webhooks
BEGIN
	UPDATE git_sources SET push_proven_at = NULL, seen_sha = NULL WHERE service_id = NEW.service_id;
END;
CREATE TRIGGER webhooks_proof_gone AFTER DELETE ON webhooks
BEGIN
	UPDATE git_sources SET push_proven_at = NULL, seen_sha = NULL WHERE service_id = OLD.service_id;
END;
-- A move hands the webhook over to the new app.
CREATE TRIGGER webhooks_proof_moved AFTER UPDATE OF service_id ON webhooks
BEGIN
	UPDATE git_sources SET push_proven_at = NULL, seen_sha = NULL WHERE service_id IN (OLD.service_id, NEW.service_id);
END;
