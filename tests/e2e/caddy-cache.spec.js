const path = require('node:path');
const { test, expect } = require('@playwright/test');

test('Caddy cache control reports clear success and failure', async ({ page }) => {
  await page.setContent(`
    <section aria-label="Caddy cache controls">
      <button id="clearCaddyCache" type="button">Clear Caddy cache</button>
      <output id="caddyCacheStatus" role="status" aria-live="polite"></output>
    </section>
  `);
  await page.evaluate(() => {
    window.cacheClearResponseStatus = 200;
    window.StepanelAPI = {
      post: async (url, payload) => {
        if (url !== '/api/caddy/cache/clear' || Object.keys(payload).length !== 0) {
          throw new Error('unexpected cache clear request');
        }
        if (window.cacheClearResponseStatus !== 200) {
          throw new Error('Caddy cache could not be cleared');
        }
      },
    };
  });
  await page.addScriptTag({ path: path.join(__dirname, '../../web/static/caddy-cache.js') });

  const button = page.getByRole('button', { name: 'Clear Caddy cache' });
  const status = page.locator('#caddyCacheStatus');
  await button.click();
  await expect(status).toHaveText('Caddy cache cleared.');
  await page.evaluate(() => { window.cacheClearResponseStatus = 503; });
  await button.click();
  await expect(status).toHaveText('Caddy cache could not be cleared');
  await expect(status).toHaveClass(/error/);
});
