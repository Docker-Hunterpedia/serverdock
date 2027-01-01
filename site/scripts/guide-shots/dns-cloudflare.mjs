import { panel, dialog, press } from './_helpers.mjs';

export default [
	['dns-cloudflare-add-zone', '/settings/dns', press('Add zone'), dialog],
	['dns-cloudflare-zones', '/settings/dns', null, panel('Zones', "This server's address")],
];
