import { panel, dialog, press } from './_helpers.mjs';

export default [
	['mcp-create-token', '/settings/security/tokens', press(/Create a token/), dialog],
	['mcp-change-request', '/changes', null, panel('Request 1: Deploy shop/web')],
];
