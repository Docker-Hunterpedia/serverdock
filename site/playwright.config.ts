// One file of checks over the built site (npm run build first), under its real headers.
import { defineConfig, devices } from '@playwright/test';

export default defineConfig({
	testDir: 'tests',
	outputDir: 'tests/.results',
	fullyParallel: true,
	reporter: 'list',
	use: { baseURL: 'http://127.0.0.1:4329' },
	webServer: { command: 'node scripts/serve.mjs dist 4329', url: 'http://127.0.0.1:4329/', reuseExistingServer: false },
	projects: [
		{ name: 'desktop', use: { ...devices['Desktop Chrome'], viewport: { width: 1440, height: 900 } } },
		{ name: 'phone', use: { ...devices['Desktop Chrome'], viewport: { width: 320, height: 720 }, hasTouch: true } },
	],
});
