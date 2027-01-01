import { dialog, press } from './_helpers.mjs';

export default [
	['cli-create-token', '/settings/security/tokens', press(/Create a token/), dialog],
];
