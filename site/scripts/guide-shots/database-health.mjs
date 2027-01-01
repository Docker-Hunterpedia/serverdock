import { panel, main } from './_helpers.mjs';

export default [
	['database-health-page', '/databases/shop/db/health', null, main],
	['database-health-slow', '/databases/shop/db/health', null, panel('Slow queries')]
];
