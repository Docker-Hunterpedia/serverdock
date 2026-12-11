-- 0013: alert urgency and the daily digest (plan 0018 N-2, ShieldDock revision 2).
-- Written only when an alert is raised or the daily digest runs: no new background
-- work. Never edited once merged: later changes get the next number.
--
-- Additive only (no table rebuild). Times are INTEGER unix seconds (UTC).

-- 1: the alert is known not to need action at once (sent silently). The default keeps
-- every existing row, and every kind that does not say otherwise, loud.
ALTER TABLE alerts ADD COLUMN quiet INTEGER NOT NULL DEFAULT 0 CHECK (quiet IN (0, 1));

-- When the daily digest reported the alert (a handled alert has send_state = 'digest',
-- which 0012 already allows). NULL: not reported yet. A repeat of the alert clears it,
-- so the repeat is in the next digest.
ALTER TABLE alerts ADD COLUMN digested_at INTEGER;
