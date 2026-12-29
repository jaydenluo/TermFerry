const assert = require('node:assert/strict');
const { test } = require('node:test');
const { buildSync } = require('esbuild');
const { chromium } = require('playwright');

const fixture = buildSync({
  stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
    import { flushSync } from 'react-dom';
    import { createRoot } from 'react-dom/client';
    import SponsorCard from '../src/components/SponsorCard';
    const root = createRoot(document.getElementById('root'));
    window.showSponsorPage = page => flushSync(() => root.render(<>
      <SponsorCard page={page} />
      <SponsorCard page="workspace" />
    </>));
    window.showSponsorPage('servers');
  ` },
  bundle: true, write: false, jsx: 'automatic', loader: { '.webp': 'dataurl' },
}).outputFiles[0].text;

test('the sponsor ad appears once across pages and reloads per local calendar day', async t => {
  const browser = await chromium.launch();
  t.after(() => browser.close());
  const page = await browser.newPage({ timezoneId: 'Asia/Shanghai', locale: 'zh-CN' });
  await page.addInitScript(() => { document.hasFocus = () => true; });
  await page.clock.install({ time: new Date('2026-05-12T23:53:59+08:00') });
  await page.clock.pauseAt(new Date('2026-05-12T23:54:00+08:00'));
  await page.route('https://sponsor.test/', route => route.fulfill({
    contentType: 'text/html', body: `<div id="root"></div><script>${fixture}</script>`,
  }));
  await page.goto('https://sponsor.test/');
  const ad = page.getByRole('complementary', { name: '赞助广告' });

  await page.clock.runFor(3100);
  assert.equal(await ad.count(), 1);
  await ad.getByRole('button', { name: '关闭广告' }).click();
  await page.clock.fastForward(350_000);
  await page.evaluate(() => window.showSponsorPage('sync'));
  await page.clock.runFor(3100);
  assert.equal(await ad.count(), 0);

  await page.reload();
  await page.clock.runFor(3100);
  assert.equal(await ad.count(), 0);

  // Midnight in Shanghai is still the same UTC date.
  await page.clock.fastForward(7000);
  await page.evaluate(() => window.dispatchEvent(new Event('focus')));
  await page.clock.runFor(3100);
  assert.equal(await ad.count(), 1);
});
