import { panel, dialog, press } from './_helpers.mjs';

export default [
	['people-list', '/settings/people', null, panel('People', 'Open invitations')],
	['people-invite', '/settings/people', press(/Invite someone/), dialog],
];
