-- 0036: the highest memory of one container in a 10-minute window (docs/plans/0067). Never
-- edited once merged.

-- Without the page cache and the kernel's memory it can take back. NULL: not measured, which
-- is every row from before this migration.
ALTER TABLE metrics_10m ADD COLUMN mem_peak_bytes INTEGER;
