// The server switcher (ServerSwitcher.svelte): open it and choose a server by its name; '' or 'local' is this one.
import type { Page } from '@playwright/test';

export const switcher = (page: Page) => page.getByRole('button', { name: /^Server shown/ });

export async function pickServer(page: Page, name: string) {
	await switcher(page).click();
	const shown = !name || name === 'local' ? 'This server' : name;
	await page.getByRole('group', { name: 'Show pages for' }).getByRole('button', { name: new RegExp(`^${shown} `) }).click();
}
