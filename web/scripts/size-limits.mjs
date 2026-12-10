// The size limits (plans 0003 and 0016), apart from the check so the tests can read them.
//
// The baselines are the figures measured on main (eb1c317) before plan 0016 changed anything:
// total gzip of everything under build/_app/immutable (CSS summed per file).
// Raising one needs a written reason in the plan or an ADR, and a `footprint` review.
export const BUDGET = 250 * 1000; // 250 KB of gzip, 1 KB = 1000 bytes like the bench
export const JS_BASELINE = 178_418;
// Plan 0010 (M7b) raised the JS allowance from 12 to 16 KB: the Backups and updates page and its Overview items add
// about 6.5 KB of gzip, and main had 3.9 KB left. Written reason: plan 0010, Footprint budget (footprint review open).
export const JS_ALLOWANCE = 16 * 1000;
export const CSS_BASELINE = 12_567;
export const CSS_ALLOWANCE = 8 * 1000;
