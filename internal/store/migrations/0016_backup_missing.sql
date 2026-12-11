-- 0016: a backup copy that is no longer in the bucket (plan 0026 C). Never edited once
-- merged: later changes get the next number.
--
-- missing_at is set (together with state = 'deleted', in one write) when a HEAD of the
-- copy answered 404: the copy was removed outside ServerDock. The state CHECK is
-- unchanged, so retention never counts the row as a verified copy again; backups.list
-- reports it as state "missing". The column is added to the table 0015 rebuilt.
ALTER TABLE backups ADD COLUMN missing_at TEXT;
