import { panel, dialog, press } from './_helpers.mjs';

export default [
	['notifications-list', '/settings/notifications', null, panel('Channels')],
	['notifications-form', '/settings/notifications', press(/Add channel/), dialog],
];
