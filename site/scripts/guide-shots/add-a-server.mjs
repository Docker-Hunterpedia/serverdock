import { dialog, main, press } from './_helpers.mjs';

export default [
	['add-a-server-dialog', '/servers', press(/Add server/), dialog],
	['add-a-server-list', '/servers', null, main],
];
