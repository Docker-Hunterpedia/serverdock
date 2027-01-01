import { panel, press } from './_helpers.mjs';

export default [
	['request-logs-search', '/services/shop/web/requests', press('Search requests'), panel('Requests')],
	['request-logs-settings', '/services/shop/web/requests', null, panel('Request log and ID settings')],
	['request-logs-cloudflare', '/shield/cloudflare', null, panel('Zones', 'Look up')],
];
