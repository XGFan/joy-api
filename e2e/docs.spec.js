const { test, expect } = require('@playwright/test');

test('RapiDoc lists operations and executes a GET under CSP', async ({ page }) => {
  const errors = [];
  page.on('pageerror', err => errors.push(err.message));
  page.on('console', msg => {
    if (msg.type() === 'error' || /content security policy/i.test(msg.text())) errors.push(msg.text());
  });
  await page.addInitScript(() => {
    document.addEventListener('securitypolicyviolation', e => console.error(e.violatedDirective));
  });
  const docs = await page.goto('/docs');
  expect(docs.headers()['content-security-policy']).toContain("script-src 'self'");
  await expect(page.getByText('Generate a completion').first()).toBeVisible();
  await page.locator('[data-action=navigate]').filter({ hasText: 'List models' }).click();
  const result = page.waitForResponse(r => r.url().endsWith('/v1/models') && r.request().method() === 'GET');
  await page.getByRole('button', { name: /try/i }).click();
  expect((await result).status()).toBe(200);
  await expect(page.getByText(/fixture-model/).first()).toBeVisible();
  expect(errors).toEqual([]);
});

test('CSP blocks inline handlers in an untrusted description', async ({ page }) => {
  await page.setExtraHTTPHeaders({ 'X-Fixture': 'hostile' });
  await page.addInitScript(() => {
    window.violations = [];
    document.addEventListener('securitypolicyviolation', e => {
      if (e.disposition === 'enforce' && e.blockedURI === 'inline') {
        window.violations.push(e.effectiveDirective);
      }
    });
  });
  await page.goto('/docs');
  await expect(page.getByText('Untrusted description')).toBeVisible();
  await expect.poll(() => page.evaluate(() => window.violations)).toContain('script-src-attr');
  expect(await page.evaluate(() => window.__pwned)).toBeUndefined();
});
