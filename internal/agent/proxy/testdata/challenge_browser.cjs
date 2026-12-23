// The check page in Chromium (plan 0040, track 40-D). Run by TestChallengeInABrowser.
const { createRequire } = require('node:module');
const need = createRequire(process.argv[2] + '/package.json');
const { chromium } = need('@playwright/test');
const AxeBuilder = need('@axe-core/playwright').default;
const origin = process.argv[3];

const fail = (m) => { throw new Error(m); };
const axe = async (page, what) => {
  const r = await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa', 'wcag22aa']).analyze();
  if (r.violations.length) fail(what + ': ' + r.violations.map((v) => v.id + ' ' + v.help).join('; '));
};

(async () => {
  const browser = await chromium.launch({
    executablePath: process.env.E2E_CHROMIUM || undefined,
    args: ['--host-resolver-rules=MAP a.example.com 127.0.0.1', '--no-proxy-server'],
  });
  const open = async (options) => {
    const context = await browser.newContext({ ignoreHTTPSErrors: true, ...options });
    const page = await context.newPage();
    const problems = [];
    page.on('pageerror', (e) => problems.push(e.message));
    page.on('console', (m) => { if (/Content Security Policy/.test(m.text())) problems.push(m.text()); });
    return { context, page, problems };
  };

  // With JavaScript: the page goes on by itself, on slower processors too.
  for (const rate of [1, 6, 20]) {
    const times = [], work = [];
    for (let i = 0; i < 7; i++) {
      const { context, page, problems } = await open();
      const cdp = await context.newCDPSession(page);
      await cdp.send('Emulation.setCPUThrottlingRate', { rate });
      let shown, posted;
      page.on('response', (r) => { if (r.status() === 503) shown = Date.now(); });
      page.on('request', (r) => { if (r.method() === 'POST') posted = Date.now(); });
      const start = Date.now();
      await page.goto(origin + '/shop?x=1');
      await page.getByText('the app').waitFor({ timeout: 30000 });
      times.push(Date.now() - start);
      work.push(posted - shown);
      if (page.url() !== origin + '/shop?x=1') fail('sent to ' + page.url());
      const cookies = await context.cookies();
      if (cookies.length !== 1 || cookies[0].name !== '__Host-sd_pass') fail('cookies ' + JSON.stringify(cookies));
      if (problems.length) fail(problems.join('; '));
      await context.close();
    }
    times.sort((a, b) => a - b);
    work.sort((a, b) => a - b);
    console.log(`CPU slowed ${rate}x: asked to app, median ${times[3]} ms, slowest of 7 ${times[6]} ms; ` +
      `page to answer, median ${work[3]} ms, slowest ${work[6]} ms`);
  }

  // Without JavaScript, by keyboard only, narrow, dark, reduced motion.
  for (const colorScheme of ['light', 'dark']) {
    const { context, page, problems } = await open({ colorScheme, reducedMotion: 'reduce', viewport: { width: 320, height: 640 } });
    // Not javaScriptEnabled: false, since axe needs to run afterwards.
    const cdp = await context.newCDPSession(page);
    const scripting = (on) => cdp.send('Emulation.setScriptExecutionDisabled', { value: !on });
    await scripting(false);
    const response = await page.goto(origin + '/shop');
    if (response.status() !== 503) fail('status ' + response.status());
    await page.getByRole('heading', { level: 1, name: 'Checking your browser' }).waitFor();
    // Playwright's text search skips <noscript>.
    if (!await page.locator('noscript p').isVisible()) fail('no word on JavaScript being off');
    await scripting(true);
    await axe(page, 'no script, ' + colorScheme);
    await scripting(false);
    if (await page.evaluate(() => document.documentElement.scrollWidth) > 320) fail('scrolls sideways at 320 px');
    if (await page.evaluate(() => document.getAnimations().length)) fail('something moves');
    if (colorScheme === 'light') {
      await page.keyboard.press('Tab');
      if (await page.evaluate(() => document.activeElement.textContent) !== 'Continue') fail('Tab does not reach Continue');
      await page.keyboard.press('Enter');
      await page.getByRole('status').filter({ hasText: /Please wait \d+ seconds/ }).waitFor();
      await page.waitForTimeout(8500);
      await page.getByRole('button', { name: 'Continue' }).focus();
      await page.keyboard.press('Enter');
      await page.getByText('the app').waitFor();
    }
    if (problems.length) fail(problems.join('; '));
    await context.close();
  }

  // Cookies off: it says so and does not loop.
  {
    const { context, page } = await open();
    const cdp = await context.newCDPSession(page);
    await cdp.send('Emulation.setDocumentCookieDisabled', { disabled: true });
    await page.goto(origin + '/shop');
    await page.getByRole('status').filter({ hasText: 'Cookies are off' }).waitFor();
    if (await page.getByRole('button').count()) fail('a button that only repeats the message');
    await axe(page, 'cookies off');
    await context.close();
  }

  // A network that keeps changing: it solves once by itself again, then waits for a person.
  {
    const { context, page, problems } = await open();
    await context.addCookies([{ name: 'roam', value: '1', url: origin }]);
    let posts = 0;
    page.on('request', (r) => { if (r.method() === 'POST') posts++; });
    await page.goto(origin + '/shop');
    await page.getByRole('status').filter({ hasText: 'did not stick' }).waitFor({ timeout: 30000 });
    await page.getByRole('status').filter({ hasText: 'VPN or private relay' }).waitFor();
    const at = posts;
    await page.waitForTimeout(2000);
    if (posts !== at || posts > 3) fail('it loops: ' + posts + ' answers');
    await axe(page, 'a changed address');
    // Pressed, it says it is busy and keeps the focus.
    await page.getByRole('button', { name: 'Continue' }).focus();
    await page.keyboard.press('Enter');
    const busy = await page.evaluate(() => [document.activeElement.id, document.activeElement.getAttribute('aria-disabled')]).catch(() => null);
    if (busy && (busy[0] !== 'b' || busy[1] !== 'true') && posts === at) fail('the pressed button: ' + busy);
    await page.waitForTimeout(3000);
    if (posts !== at + 1) fail('the button did not try once: ' + posts + ' after ' + at);
    if (problems.length) fail(problems.join('; '));
    console.log(`a changing address: ${at} answers by itself, then the button`);
    await context.close();
  }

  // A checked path refuses a POST with a link to the check, which comes back.
  {
    const { context, page } = await open();
    await page.goto(origin + '/.well-known/serverdock/test-403');
    await axe(page, 'the refusal');
    await (await context.newCDPSession(page)).send('Emulation.setScriptExecutionDisabled', { value: true });
    await page.getByRole('link', { name: 'Do the check' }).click();
    await page.getByRole('button', { name: 'Continue' }).waitFor();
    await context.close();
  }
  await browser.close();
})().catch((e) => { console.error(e.message); process.exit(1); });
