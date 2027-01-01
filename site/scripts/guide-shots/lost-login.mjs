import { authCard } from './_helpers.mjs';

export default [
	['lost-login-signin', '/login', (p) => p.getByText('Can\'t sign in?').click(), authCard],
	['lost-login-code', '/reset', null, authCard],
];
