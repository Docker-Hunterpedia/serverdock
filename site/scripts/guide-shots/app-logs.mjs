import { panel } from './_helpers.mjs';

export default [
	['app-logs-by-time', '/services/shop/web/logs?since=2026-12-26T09:57:00Z&until=2026-12-26T10:02:10Z#search', (p) => p.getByText('Read 6 lines').waitFor(), panel('Read or search output')],
];
