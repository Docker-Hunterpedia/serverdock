-- 0020: agent certificate renewal (docs/plans/0033, ADR 0032). Never edited once merged: later
-- changes are 0021 and up (the runner checks this file's checksum).
--
-- next_* is a certificate the hub issued for a renewal that the agent has not yet used: the
-- registry accepts it beside the current one until the first session that presents it passes the
-- hub's re-check, when the hub promotes it (compare-and-set) and keeps the old serial as
-- replaced_serial. The next_* columns are all NULL or all set, and only while enrolled; an unused
-- one expires after 7 days (checked by the registry, cleared by the daily housekeeping run).
-- next_base_serial is the cert_serial the renewing session held when the next one was issued: a
-- next is accepted and promoted only while cert_serial still equals it (a re-enrollment or another
-- promotion in between leaves a next that is never used).
-- last_addr and addr_changed_at are information only; takeover_at and old_cert_seen_at are the
-- two confirmed takeover signals that pause renewal (plan 0033 D4).

ALTER TABLE servers ADD COLUMN next_serial      TEXT;
ALTER TABLE servers ADD COLUMN next_sha256      TEXT;
ALTER TABLE servers ADD COLUMN next_not_after   TEXT;
ALTER TABLE servers ADD COLUMN next_base_serial TEXT;
ALTER TABLE servers ADD COLUMN next_issued_at   TEXT
	CHECK ((next_serial IS NULL) = (next_issued_at IS NULL) AND (next_serial IS NULL) = (next_sha256 IS NULL)
	       AND (next_serial IS NULL) = (next_not_after IS NULL) AND (next_serial IS NULL) = (next_base_serial IS NULL) AND (next_serial IS NULL OR state = 'enrolled'));
ALTER TABLE servers ADD COLUMN renewed_at       TEXT;
ALTER TABLE servers ADD COLUMN replaced_serial  TEXT;
ALTER TABLE servers ADD COLUMN replaced_at      TEXT;
ALTER TABLE servers ADD COLUMN last_addr        TEXT;
ALTER TABLE servers ADD COLUMN addr_changed_at  TEXT;
ALTER TABLE servers ADD COLUMN takeover_at      TEXT;
ALTER TABLE servers ADD COLUMN old_cert_seen_at TEXT;

CREATE UNIQUE INDEX servers_next_serial ON servers(next_serial) WHERE next_serial IS NOT NULL;
