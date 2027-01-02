import { expect, expectNoAxeViolations, signIn, test, rowButton } from './fixtures';
import { mockAction, serviceFixture } from './seed';

// Plan 0038 C: the five new channel kinds and channels for chosen projects, on Settings > Notifications. What is
// sent and refused is tested in Go; here the actions are faked and the form is what is under test.
test.use({ storageState: { cookies: [], origins: [] } });

const CH = { name: 'ops', kind: 'discord', enabled: true, settings: { host: 'discord.com' }, has_secret: true, projects: ['shop'], updated_at: '2026-12-10T10:00:00Z' };

test('alert channels: add a Slack and an ntfy channel for a project; axe', async ({ page, server, admin }) => {
	const sets: Record<string, unknown>[] = [];
	await mockAction(page, 'notify.list', { channels: [CH] });
	await mockAction(page, 'alerts.recent', { alerts: [] });
	await mockAction(page, 'projects.list', { projects: [{ name: 'shop' }, { name: 'blog' }] });
	await page.route('**/api/v1/actions/notify.set', (r) => {
		sets.push(r.request().postDataJSON());
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: { channel: CH } }) });
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings/notifications`);
	await expect(page.getByTestId('channels').getByText('Only projects: shop').filter({ visible: true }).first()).toBeVisible();

	await page.getByRole('button', { name: 'Add channel' }).click();
	const dlg = page.getByRole('dialog', { name: 'Add a channel' });
	// On a phone the dialog's button bar is pinned: audit from the end of the form, where it covers no control.
	const toEnd = () => dlg.evaluate((d) => d.scrollTo(0, d.scrollHeight));
	await dlg.getByRole('radio', { name: 'Slack' }).check();
	await expect(dlg.getByText('Slack has no silent messages')).toBeVisible();
	await dlg.getByLabel('Name', { exact: true }).fill('team');
	await dlg.getByLabel('Webhook URL').fill('https://example.com/hook');
	await dlg.getByRole('button', { name: 'Add channel' }).click();
	await expect(dlg.getByRole('alert')).toContainText('https://hooks.slack.com/');
	await expect(dlg.getByLabel('Webhook URL')).toHaveAttribute('aria-invalid', 'true');
	expect(sets).toHaveLength(0);

	// "ops" gets shop only and this one nothing yet but blog: no project is left out; unticked, it gets everything.
	const none = dlg.getByText('No channel gets the alerts of');
	await dlg.getByRole('checkbox', { name: 'blog' }).check();
	await expect(none).toHaveCount(0);
	await dlg.getByRole('checkbox', { name: 'blog' }).uncheck();
	await dlg.getByRole('checkbox', { name: 'shop' }).check();
	await expect(none).toHaveText('No channel gets the alerts of: blog.');
	await toEnd();
	await expectNoAxeViolations(page, 'alert channels, Slack form');
	await dlg.getByLabel('Webhook URL').fill('https://hooks.slack.com/services/T/B/x');
	await dlg.getByRole('button', { name: 'Add channel' }).click();
	await expect(dlg).toBeHidden();
	expect(sets[0]).toEqual({ name: 'team', kind: 'slack', disabled: false, projects: ['shop'], url: 'https://hooks.slack.com/services/T/B/x' });

	await page.getByRole('button', { name: 'Add channel' }).click();
	await dlg.getByRole('radio', { name: 'ntfy' }).check();
	await dlg.getByLabel('Name', { exact: true }).fill('phone');
	await dlg.getByLabel('Server address').fill('https://ntfy.sh');
	await dlg.getByLabel('Topic').fill('my-alerts');
	await toEnd();
	await expectNoAxeViolations(page, 'alert channels, ntfy form');
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
	await dlg.getByRole('button', { name: 'Add channel' }).click();
	await expect(dlg).toBeHidden();
	expect(sets[1]).toEqual({ name: 'phone', kind: 'ntfy', disabled: false, projects: [], server: 'https://ntfy.sh', topic: 'my-alerts' });

	// Editing keeps the saved URL and the chosen projects.
	await rowButton(page, page.getByTestId('channels').getByRole('button', { name: 'Edit ops' }).filter({ visible: true }).first(), 'ops', 'Edit').press();
	const edit = page.getByRole('dialog', { name: 'Edit ops' });
	await expect(edit.getByRole('checkbox', { name: 'shop' })).toBeChecked();
	await expect(edit.getByText('gets only the alerts about the server')).toBeVisible();
	await edit.getByRole('button', { name: 'Save changes' }).click();
	await expect(edit).toBeHidden();
	expect(sets[2]).toEqual({ name: 'ops', kind: 'discord', disabled: false, projects: ['shop'], keep_secret: true });
});

test('alert channels: apps beside projects, and a channel whose list is all deleted says so', async ({ page, server, admin }) => {
	const sets: Record<string, unknown>[] = [];
	const gone = { ...CH, name: 'old', projects: undefined, limited: true };
	await mockAction(page, 'notify.list', { channels: [gone, { ...CH, name: 'api', projects: undefined, apps: ['shop/api'], limited: true }] });
	await mockAction(page, 'alerts.recent', { alerts: [] });
	await mockAction(page, 'projects.list', { projects: [{ name: 'shop' }] });
	await mockAction(page, 'services.list', { services: [serviceFixture({ project: 'shop', name: 'api' }), serviceFixture({ project: 'shop', name: 'web' })] });
	await page.route('**/api/v1/actions/notify.set', (r) => {
		sets.push(r.request().postDataJSON());
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: { channel: gone } }) });
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings/notifications`);
	const list = page.getByTestId('channels');
	await expect(list.getByText('Only alerts about the server: its projects and apps are all deleted.').filter({ visible: true }).first()).toBeVisible();
	await expect(list.getByText('Only apps: shop/api').filter({ visible: true }).first()).toBeVisible();

	await rowButton(page, list.getByRole('button', { name: 'Edit old' }).filter({ visible: true }).first(), 'old', 'Edit').press();
	const dlg = page.getByRole('dialog', { name: 'Edit old' });
	await expect(dlg.getByText('Saved with nothing ticked, it gets every alert again.')).toBeVisible();
	await dlg.getByRole('checkbox', { name: 'shop/web' }).check();
	// Each app of shop is named by some channel now.
	await expect(dlg.getByText('No channel gets the alerts of')).toHaveCount(0);
	await dlg.getByRole('checkbox', { name: 'shop/web' }).uncheck();
	await dlg.getByRole('checkbox', { name: 'shop/api' }).check();
	await expect(dlg.getByText('No channel gets the alerts of')).toHaveText('No channel gets the alerts of: shop/web.');
	await dlg.evaluate((d) => d.scrollTo(0, d.scrollHeight));
	await expectNoAxeViolations(page, 'alert channels, apps');
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
	await dlg.getByRole('button', { name: 'Save changes' }).click();
	await expect(dlg).toBeHidden();
	expect(sets[0]).toEqual({ name: 'old', kind: 'discord', disabled: false, projects: [], apps: ['shop/api'], keep_secret: true });
});

test('alert channels: an app deleted while the form is open is unticked and named, and the save goes through', async ({ page, server, admin }) => {
	const sets: Record<string, unknown>[] = [];
	let gone = false;
	const ch = { ...CH, name: 'api', projects: undefined, apps: ['shop/api'], limited: true };
	await mockAction(page, 'notify.list', { channels: [ch] });
	await mockAction(page, 'alerts.recent', { alerts: [] });
	await mockAction(page, 'projects.list', { projects: [{ name: 'shop' }] });
	await page.route('**/api/v1/actions/services.list', (r) =>
		r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { services: (gone ? ['web'] : ['api', 'web']).map((name) => serviceFixture({ project: 'shop', name })) } }) })
	);
	await page.route('**/api/v1/actions/notify.set', (r) => {
		sets.push(r.request().postDataJSON());
		if (sets.length === 1) {
			gone = true;
			return r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'conflict', message: 'no app shop/api.' } }) });
		}
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: { channel: ch } }) });
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings/notifications`);
	await rowButton(page, page.getByTestId('channels').getByRole('button', { name: 'Edit api' }).filter({ visible: true }).first(), 'api', 'Edit').press();
	const dlg = page.getByRole('dialog', { name: 'Edit api' });
	await dlg.getByRole('button', { name: 'Save changes' }).click();
	await expect(dlg.getByText('Deleted meanwhile, and no longer ticked: shop/api.')).toBeVisible();
	await expect(dlg.getByText('Saved with nothing ticked, it gets every alert again.')).toBeVisible();
	await expect(dlg.getByRole('checkbox', { name: 'shop/api' })).toHaveCount(0);
	await expectNoAxeViolations(page, 'alert channels, an app gone');
	await dlg.getByRole('button', { name: 'Save changes' }).click();
	await expect(dlg).toBeHidden();
	expect(sets[1]).toEqual({ name: 'api', kind: 'discord', disabled: false, projects: [], keep_secret: true });
});

test('alert channels: the deploy messages are off for a new channel and kept on edit, by keyboard', async ({ page, server, admin }) => {
	const sets: Record<string, unknown>[] = [];
	await mockAction(page, 'notify.list', { channels: [{ ...CH, projects: undefined, deploys: true }] });
	await mockAction(page, 'alerts.recent', { alerts: [] });
	await mockAction(page, 'projects.list', { projects: [] });
	await mockAction(page, 'services.list', { services: [] });
	await page.route('**/api/v1/actions/notify.set', (r) => {
		sets.push(r.request().postDataJSON());
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: { channel: CH } }) });
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings/notifications`);
	const list = page.getByTestId('channels');
	await expect(list.getByText('Also told when deploys start and end').filter({ visible: true }).first()).toBeVisible();
	await expect(list.getByRole('link', { name: 'Guide to notifications (opens in a new tab)' })).toHaveAttribute('href', /guides\/notifications\/$/);

	const name = 'Also tell this channel when a deploy starts and how it ends';
	await list.getByRole('button', { name: 'Add channel' }).click();
	const added = page.getByRole('dialog', { name: 'Add a channel' });
	await expect(added.getByRole('checkbox', { name })).not.toBeChecked();
	await added.getByRole('button', { name: 'Cancel' }).click();

	await rowButton(page, list.getByRole('button', { name: `Edit ${CH.name}` }).filter({ visible: true }).first(), `${CH.name}`, 'Edit').press();
	const dlg = page.getByRole('dialog', { name: `Edit ${CH.name}` });
	const box = dlg.getByRole('checkbox', { name });
	await expect(box).toBeChecked();
	await dlg.getByRole('button', { name: 'Save changes' }).click();
	await expect.poll(() => sets.length).toBe(1);
	expect(sets[0]).toMatchObject({ deploys: true });

	await rowButton(page, list.getByRole('button', { name: `Edit ${CH.name}` }).filter({ visible: true }).first(), `${CH.name}`, 'Edit').press();
	await box.focus();
	await page.keyboard.press('Space');
	await expect(box).not.toBeChecked();
	await dlg.getByRole('button', { name: 'Save changes' }).click();
	await expect.poll(() => sets.length).toBe(2);
	expect(sets[1]).not.toHaveProperty('deploys'); // left out means off
});
