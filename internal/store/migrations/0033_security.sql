-- Plan 0059: what is known about each published list ServerDock downloads. The files
-- themselves lie in DATA/vulns and can all be made again, so none is in the state backup.
CREATE TABLE security_sources (
	source        TEXT PRIMARY KEY,           -- "list", "cisa", "eol"
	release       TEXT NOT NULL DEFAULT '',   -- the distribution release the file is for
	last_try      TEXT,
	last_good     TEXT,                       -- when the source last answered with the file or "unchanged"
	last_modified TEXT NOT NULL DEFAULT '',   -- the source's own header, sent back as If-Modified-Since
	content_date  TEXT NOT NULL DEFAULT '',   -- the date of the content itself
	entries       INTEGER NOT NULL DEFAULT 0,
	small_tries   INTEGER NOT NULL DEFAULT 0, -- days in a row a much shorter file was refused
	error         TEXT NOT NULL DEFAULT ''
) STRICT;
