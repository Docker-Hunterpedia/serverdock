import { panel } from './_helpers.mjs';

export default [
	['public-ports-open', '/services/shop/web/settings?part=network', null, panel('TCP and UDP ports')],
	['public-ports-database', '/databases/shop/db', null, panel('Access from outside')],
];
