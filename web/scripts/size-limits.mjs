// The size limits (plans 0003 and 0016), apart from the check so the tests can read them.
//
// The baselines are the figures measured on main (eb1c317) before plan 0016 changed anything:
// total gzip of everything under build/_app/immutable (CSS summed per file).
// Raising one needs a written reason in the plan or an ADR, and a `footprint` review.
export const BUDGET = 250 * 1000; // 250 KB of gzip, 1 KB = 1000 bytes like the bench
// Raised by 5,400 bytes for the Phase 1 completion track (plans 0011 and 0013): the passkey screens
// (M4b) and the Usage card (M8) measured +5.4 KB gzip over main 8321899 (186.5 KB -> 191.9 KB), which
// would otherwise use up the restyle's own allowance. Needs the `footprint` review (a maintainer item).
export const JS_BASELINE = 178_418 + 5_400;
export const JS_ALLOWANCE = 12 * 1000;
export const CSS_BASELINE = 12_567;
export const CSS_ALLOWANCE = 8 * 1000;
