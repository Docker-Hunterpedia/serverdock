// What the two changes that wait for Keep share (plans 0050 and 0060): a time limit on every request and one set of
// words for how a wait ends. KeepBar.svelte is their bar.
import { giveUpAfter } from '../api';

/** No request waits for ever: the new settings may drop it without a word. */
export const limited = (signal: AbortSignal, ms = 5000) => AbortSignal.any([signal, giveUpAfter(ms)]);

export const KEPT = 'The change is kept.';
export const WENT_BACK = 'The change was not kept. The old settings are back.';
export const WAIT_OVER = 'The wait is over. See the settings below.';
export const NOT_KNOWN_KEPT = 'No answer, so it is not known whether the change was kept.';
export const NOT_KNOWN_BACK = 'No answer, so it is not known whether the change went back.';
