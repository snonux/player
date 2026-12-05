import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { bindFullscreenVideoChrome, inRevealBand, FS_SHOW_CLASS } from '../fullscreen-chrome.js';

const root = join(dirname(fileURLToPath(import.meta.url)), '..');
const css = readFileSync(join(root, '../css/player.css'), 'utf8');
const playback = readFileSync(join(root, 'playback.js'), 'utf8');
const detach = readFileSync(join(root, 'detachPopup.js'), 'utf8');

// Both the main page and the detached popup use the shared chrome module.
assert.match(css, /is-fullscreen\.has-video \.controls/);
assert.match(css, /fs-show-controls/);
assert.match(css, /\.controls:has\(:focus-visible\)/);
assert.match(playback, /has-video/);
assert.match(playback, /bindFullscreenVideoChrome\(e\.player\)/);
assert.match(detach, /bindFullscreenVideoChrome\(/);

// Reveal band: at least 96px, or the controls' height plus slack.
const rect = { top: 0, bottom: 1000 };
assert.equal(inRevealBand(rect, 60, 950), true);
assert.equal(inRevealBand(rect, 60, 903), false);
assert.equal(inRevealBand(rect, 200, 801), true);
assert.equal(inRevealBand(rect, 200, 500), false);

// Minimal DOM fakes for the behaviour checks.
function target() {
  const handlers = {};
  return {
    handlers,
    addEventListener(type, fn) { (handlers[type] ||= []).push(fn); },
    fire(type, ev = {}) { (handlers[type] || []).forEach((fn) => fn(ev)); },
  };
}
const doc = target();
const controls = { offsetHeight: 60, contains: (n) => n === controlsChild };
const controlsChild = {};
const classes = new Set(['is-fullscreen', 'has-video']);
const player = Object.assign(target(), {
  dataset: {},
  classList: {
    contains: (c) => classes.has(c),
    add: (c) => classes.add(c),
    remove: (...cs) => cs.forEach((c) => classes.delete(c)),
  },
  querySelector: (s) => (s === '.controls' ? controls : null),
  getBoundingClientRect: () => rect,
});
bindFullscreenVideoChrome(player, doc);
const shown = () => classes.has(FS_SHOW_CLASS);
const wait = (ms) => new Promise((r) => setTimeout(r, ms));

// Mouse in the middle of the picture: chrome stays hidden.
player.fire('pointermove', { pointerType: 'mouse', clientY: 400, target: {} });
assert.equal(shown(), false);
// Mouse at the bottom: progress bar and controls appear and stay.
player.fire('pointermove', { pointerType: 'mouse', clientY: 980, target: {} });
assert.equal(shown(), true);
await wait(900);
assert.equal(shown(), true, 'stays while the mouse rests in the band');
// Over the controls (e.g. hovering the progress bar for a preview): stays.
player.fire('pointermove', { pointerType: 'mouse', clientY: 600, target: controlsChild });
assert.equal(shown(), true);
// Mouse moves back up: fades after a short linger.
player.fire('pointermove', { pointerType: 'mouse', clientY: 400, target: {} });
assert.equal(shown(), true);
await wait(900);
assert.equal(shown(), false);

// Touch has no hover: a tap anywhere reveals briefly.
player.fire('pointerdown', { pointerType: 'touch' });
assert.equal(shown(), true);
// Leaving or entering fullscreen resets to chrome-free.
doc.fire('fullscreenchange');
assert.equal(shown(), false);

// Not fullscreen video (windowed, or audio): nothing changes.
classes.delete('is-fullscreen');
player.fire('pointermove', { pointerType: 'mouse', clientY: 980, target: {} });
assert.equal(shown(), false);

console.log('video-fullscreen-chrome checks passed');
process.exit(0);
