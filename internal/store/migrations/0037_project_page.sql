-- 0037: the project page and shared variables (docs/plans/0051).
-- Never edited once merged. Times are RFC 3339 text, as in 0004.

-- Where a card stands on the canvas. A row per environment's service: it is shared by all.
CREATE TABLE service_positions (
	service_id INTEGER PRIMARY KEY REFERENCES services(id) ON DELETE CASCADE,
	x          INTEGER NOT NULL CHECK (x BETWEEN -10000 AND 10000),
	y          INTEGER NOT NULL CHECK (y BETWEEN -10000 AND 10000)
) STRICT;

-- A project's title and description are labels; its name stays what addresses use.
ALTER TABLE projects ADD COLUMN title TEXT NOT NULL DEFAULT '';
ALTER TABLE projects ADD COLUMN description TEXT NOT NULL DEFAULT '';

-- Shared variables, sealed. A version is known by its id only (never by owner and a number:
-- after a name swap numbers would collide). Scope 'project' rows are on the production
-- project's row and are seen by its environments; 'environment' rows by one row only.
CREATE TABLE shared_env_versions (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	scope      TEXT    NOT NULL CHECK (scope IN ('project', 'environment')),
	ciphertext BLOB    NOT NULL,
	names_json TEXT    NOT NULL CHECK (json_valid(names_json)),
	actor_kind TEXT    NOT NULL,
	actor_id   TEXT    NOT NULL,
	created_at TEXT    NOT NULL
) STRICT;
CREATE INDEX shared_env_versions_project ON shared_env_versions(project_id, scope, id);

-- A row is written once; only the project that owns it may change (a name swap).
CREATE TRIGGER shared_env_versions_immutable
BEFORE UPDATE OF id, scope, ciphertext, names_json, actor_kind, actor_id, created_at ON shared_env_versions
BEGIN
	SELECT RAISE(ABORT, 'shared variable versions are immutable');
END;

-- The versions of the shared variables a build was given, so that "not deployed yet" stays until
-- a build with the new value runs. NULL: not recorded.
ALTER TABLE builds ADD COLUMN shared_project_id INTEGER;
ALTER TABLE builds ADD COLUMN shared_environment_id INTEGER;
