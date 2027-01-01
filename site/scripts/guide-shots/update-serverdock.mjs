import { panel, dialog, press, offerUpdate, button } from './_helpers.mjs';

export default [
	['update-serverdock-page', '/settings/updates', offerUpdate(), panel('ServerDock updates')],
	['update-serverdock-dialog', '/settings/updates', offerUpdate(async (p) => (await press('Update to 0.4.0')(p), await p.getByRole('dialog').getByRole('button', { name: 'Update now' }).waitFor())), dialog],
];
