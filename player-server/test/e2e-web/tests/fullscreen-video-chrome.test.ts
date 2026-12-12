import { test, expect, type Page } from '@playwright/test';
import { bootstrap, triggerRescan, waitForScanIdle, waitForServer } from './helpers/server';

// In fullscreen video the controls stay hidden until the mouse reaches the
// bottom of the screen; then the progress bar (with its frame preview) shows.
test.use({ serviceWorkers: 'block' });
const baseURL = process.env.PLAYER_URL || 'http://localhost:8080';
let adminCookie: string;

test.beforeAll(async () => {
  test.setTimeout(100_000);
  await waitForServer();
  adminCookie = await bootstrap();
  await triggerRescan(adminCookie);
  await waitForScanIdle(adminCookie);
});

test.beforeEach(async ({ page }) => {
  await page.context().addCookies([{
    name: 'session', value: adminCookie.slice('session='.length),
    domain: new URL(baseURL).hostname, path: '/', sameSite: 'Strict',
  }]);
  await page.goto('/');
});

const controlsShown = (page: Page) => page.locator('#player .controls').evaluate((c) => {
  const s = getComputedStyle(c);
  return s.opacity === '1' && s.pointerEvents !== 'none';
});

async function playFixtureVideo(page: Page) {
  const response = await page.request.get('/api/v1/media?limit=500');
  const item = (await response.json()).find((m: { type: string; file_name: string }) => m.type === 'video' && m.file_name.endsWith('.mp4'));
  expect(item, 'fixture library must contain an MP4').toBeTruthy();
  await page.evaluate(async (media) => {
    // @ts-expect-error Browser-native module URL is intentionally runtime-only.
    const playback = await import('/js/playback.js');
    playback.selectAndPlay(media, -1);
  }, item);
  const video = page.locator('#media-video');
  await expect.poll(() => video.evaluate((v: HTMLVideoElement) => Number.isFinite(v.duration) && v.duration > 0 && v.readyState >= 2)).toBe(true);
  await video.evaluate((v: HTMLVideoElement) => v.pause());
  return video;
}

test('fullscreen video reveals the progress bar and preview when the mouse reaches the bottom', async ({ page }) => {
  const video = await playFixtureVideo(page);

  await page.locator('#btn-fullscreen').click();
  await expect.poll(() => page.evaluate(() => document.fullscreenElement?.id)).toBe('player');
  const player = page.locator('#player');
  await expect(player).toHaveClass(/is-fullscreen/);
  // Default: chrome-free, even with the mouse in the middle of the picture.
  const box = (await player.boundingBox())!;
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await page.mouse.move(box.x + box.width / 2 + 10, box.y + box.height / 2 + 10);
  await expect.poll(() => controlsShown(page)).toBe(false);

  // Mouse at the bottom edge: controls and progress bar appear and stay.
  await page.mouse.move(box.x + box.width / 2, box.y + box.height - 4);
  await expect.poll(() => controlsShown(page)).toBe(true);
  await page.waitForTimeout(1200);
  expect(await controlsShown(page)).toBe(true);

  // Hovering the progress bar shows the frame preview above it.
  const track = page.locator('#progress-track');
  await expect(track).toBeVisible();
  const rect = (await track.boundingBox())!;
  await page.mouse.move(rect.x + rect.width * 0.7, rect.y + rect.height / 2);
  const preview = page.locator('.seek-preview');
  await expect(preview).toBeVisible();
  await expect(preview.locator('canvas')).toBeVisible({ timeout: 10_000 });
  await expect(preview.locator('.seek-preview-time')).toHaveText(/\d+:\d+/);
  expect(await controlsShown(page)).toBe(true);

  // Clicking the bar seeks while it remains visible.
  await page.mouse.click(rect.x + rect.width / 2, rect.y + rect.height / 2);
  await expect.poll(() => video.evaluate((v: HTMLVideoElement) => Math.abs(v.currentTime - v.duration / 2))).toBeLessThan(0.5);
  expect(await controlsShown(page)).toBe(true);

  // Moving back up into the picture hides the chrome again shortly after.
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 3);
  await expect(preview).toBeHidden();
  await expect.poll(() => controlsShown(page), { timeout: 3_000 }).toBe(false);

  await page.keyboard.press('Escape');
  await expect.poll(() => page.evaluate(() => Boolean(document.fullscreenElement))).toBe(false);
});

// Crop to screen: a labelled ✂️ toggle in the fullscreen controls fills the
// display (object-fit: cover) and is released again when fullscreen ends.
test('fullscreen crop-to-screen button fills the display and resets on exit', async ({ page }) => {
  const video = await playFixtureVideo(page);
  const crop = page.locator('#btn-crop');
  // Windowed: crop has no meaning, so the button stays out of the strip.
  await expect(crop).toBeHidden();

  await page.locator('#btn-fullscreen').click();
  await expect.poll(() => page.evaluate(() => document.fullscreenElement?.id)).toBe('player');
  const box = (await page.locator('#player').boundingBox())!;
  await page.mouse.move(box.x + box.width / 2, box.y + box.height - 4);
  await expect.poll(() => controlsShown(page)).toBe(true);
  await expect(crop).toBeVisible();
  await expect(crop).toHaveAttribute('aria-pressed', 'false');
  await expect(crop).toHaveAccessibleName('Crop to screen (c)');
  const size = (await crop.boundingBox())!;
  expect(Math.min(size.width, size.height)).toBeGreaterThanOrEqual(44);
  const fit = () => video.evaluate((v) => getComputedStyle(v).objectFit);
  expect(await fit()).toBe('contain');

  await crop.click();
  await expect(crop).toHaveAttribute('aria-pressed', 'true');
  await expect(crop).toHaveAccessibleName('Show whole picture (c)');
  expect(await fit()).toBe('cover');
  // The c key and the button share one state.
  await page.keyboard.press('c');
  await expect(crop).toHaveAttribute('aria-pressed', 'false');
  expect(await fit()).toBe('contain');
  await crop.click();
  expect(await fit()).toBe('cover');

  await page.keyboard.press('Escape');
  await expect.poll(() => page.evaluate(() => Boolean(document.fullscreenElement))).toBe(false);
  await expect(crop).toHaveAttribute('aria-pressed', 'false');
  expect(await fit()).not.toBe('cover');
  await expect(crop).toBeHidden();
});
