import { dialog, main, press } from './_helpers.mjs';

export default [
	['ssh-protection-page', '/shield/ssh', null, main],
	['ssh-protection-confirm', '/shield/ssh', press(/^Turn root sign-in off/), dialog]
];
