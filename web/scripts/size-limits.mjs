// The size limits (plans 0003 and 0016), apart from the check so the tests can read them.
//
// The baselines are the figures measured on main (eb1c317) before plan 0016 changed anything:
// total gzip of everything under build/_app/immutable (CSS summed per file).
// Raising one needs a written reason in the plan or an ADR, and a `footprint` review.
export const BUDGET = 250 * 1000; // 250 KB of gzip, 1 KB = 1000 bytes like the bench
// Raised by 7,000 bytes for the ShieldDock track (plan 0015 P1-4): the ShieldDock page, its Overview
// card and the shared chunk the step-up dialog moved into measured +7.0 KB gzip over main 8321899
// (186.5 KB -> 193.5 KB). Needs the `footprint` review (a maintainer item).
export const JS_BASELINE = 178_418 + 7_000;
export const JS_ALLOWANCE = 12 * 1000;
export const CSS_BASELINE = 12_567;
export const CSS_ALLOWANCE = 8 * 1000;
