import { dialog, press } from './_helpers.mjs';

export default [
	['stop-and-start-dialog', '/services/shop/web', press(/^Stop$/), dialog],
];
