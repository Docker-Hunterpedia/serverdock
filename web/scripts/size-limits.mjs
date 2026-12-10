// The size limits (plans 0003 and 0016), apart from the check so the tests can read them.
//
// The baselines are the figures measured on main (eb1c317) before plan 0016 changed anything:
// total gzip of everything under build/_app/immutable (CSS summed per file).
// Raising one needs a written reason in the plan or an ADR, and a `footprint` review.
export const BUDGET = 250 * 1000; // 250 KB of gzip, 1 KB = 1000 bytes like the bench
// Raised by 7,000 bytes for the ShieldDock track (plan 0015 P1-4): the ShieldDock page, its Overview
// card and the shared chunk the step-up dialog moved into measured +7.0 KB gzip over main 8321899
// (186.5 KB -> 193.5 KB). Needs the `footprint` review (a maintainer item).
// Raised by 5,400 bytes for the Phase 1 completion track (plans 0011 and 0013): the passkey screens
// (M4b) and the Usage card (M8) measured +5.4 KB gzip over main 8321899 (186.5 KB -> 191.9 KB).
// Raised by 15,100 bytes more for the rest of M8 (plan 0011 steps 2 to 4): Settings > Notifications,
// Settings > Housekeeping, the service's Logs tab and the Image updates card measured +15.0 KB gzip.
export const JS_BASELINE = 178_418 + 7_000 + 5_400 + 15_100;
// Plan 0010 (M7b) raised the JS allowance from 12 to 16 KB: the Backups and updates page and its Overview items add
// about 6.5 KB of gzip, and main had 3.9 KB left. Written reason: plan 0010, Footprint budget (footprint review open).
// Plan 0008 (M6) adds four screens (Databases, one database, Settings › Backups, Compose stack), measured at
// 13.9 KB gzip on 2026-12-10; the written reason is in plan 0008 "Footprint budget" (footprint review pending).
// Phase 1 integration: every track entry kept as written; no new raise.
export const M6_SCREENS = 15 * 1000;
export const JS_ALLOWANCE = 16 * 1000 + M6_SCREENS;
export const CSS_BASELINE = 12_567;
export const CSS_ALLOWANCE = 8 * 1000;
