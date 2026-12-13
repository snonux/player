import { test, expect, admin } from './helpers/scenario-fixture';

// Hides one library set and brings it back. The scenario fixture starts a
// disposable server, so this does not change a shared library.
test.use({ serviceWorkers: 'block' });

test('Shift+H hides a set; Hidden sets and Show set bring it back', async ({ page }) => {
  const session = await admin();
  const origin = new URL(process.env.PLAYER_URL || 'http://127.0.0.1:18083');
  await page.context().addCookies([{
    name: 'session',
    value: session.cookie.slice('session='.length),
    domain: origin.hostname,
    path: '/',
    sameSite: 'Strict',
  }]);
  await page.goto('/');
  await expect(page.locator('#media-grid .set-card', { hasText: 'images' })).toBeVisible();

  await page.locator('#sidebar-toggle').click();
  const row = page.locator('#set-list .set-row', { hasText: 'images' });
  await expect(row).toBeVisible();
  await row.focus();
  await page.keyboard.press('Shift+H');
  await expect(page.locator('#toast')).toContainText('Hidden images');
  await expect(page.locator('#media-grid .set-card', { hasText: 'images' })).toHaveCount(0);
  await expect(page.locator('#set-list .set-row', { hasText: 'images' })).toHaveCount(0);

  await page.locator('#hidden-sets').click();
  const hiddenCard = page.locator('#media-grid .set-card', { hasText: 'images' });
  await expect(hiddenCard).toBeVisible();
  await expect(page.locator('#media-grid .set-card', { hasText: 'audiobooks' })).toHaveCount(0);

  // Nothing is selected yet. Right arrow selects the hidden card, then H shows it.
  await page.keyboard.press('ArrowRight');
  await expect(hiddenCard).toHaveClass(/selected/);
  await page.keyboard.press('Shift+H');
  await expect(page.locator('#toast')).toContainText('Showing images');
  await expect(hiddenCard).toHaveCount(0);

  await page.keyboard.press('Backspace');
  await expect(page.locator('#media-grid .set-card', { hasText: 'images' })).toBeVisible();
  await expect(page.locator('#set-list .set-row', { hasText: 'images' })).toBeVisible();
  await expect(page.locator('#hidden-sets')).toHaveCount(0);
});
