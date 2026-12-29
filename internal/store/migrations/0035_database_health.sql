-- Plan 0064 A: the libraries a database's start loads so that slow queries are recorded
-- (shared_preload_libraries), empty while ServerDock has not turned it on.
ALTER TABLE databases ADD COLUMN slow_queries TEXT NOT NULL DEFAULT '';
ALTER TABLE databases ADD COLUMN slow_queries_trying INTEGER NOT NULL DEFAULT 0;
