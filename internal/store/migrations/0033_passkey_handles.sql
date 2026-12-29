-- 0033: passkeys saved before the handle was fixed (ADR 0057). Never edited once merged:
-- later changes get the next number. Additive only.
--
-- Until now the first passkey of an account was stored with another user handle than the
-- browser was sent. The right one is not known here, and a wrong row looks like a right
-- one, so every passkey that exists is marked. The first sign-in that passes every other
-- check settles the handle and takes the mark away. New rows are never marked.
ALTER TABLE passkeys ADD COLUMN handle_unsure INTEGER NOT NULL DEFAULT 0 CHECK (handle_unsure IN (0, 1));
UPDATE passkeys SET handle_unsure = 1;
