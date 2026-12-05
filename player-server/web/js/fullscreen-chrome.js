// Fullscreen video chrome: the controls overlay (transport, progress bar and
// its hover frame preview) stays hidden so the picture fills the screen, and
// appears only when the listener asks for it:
//  - a mouse entering the bottom band of the screen (where the bar lives)
//    reveals it; it stays while the pointer is in that band or over the
//    controls, and fades shortly after the pointer leaves;
//  - touch and pen have no hover, so a tap anywhere reveals it briefly;
//  - keyboard focus inside the controls keeps them visible (CSS
//    :focus-visible rule in player.css), so Tab never lands on an invisible
//    control.
// Shared by the main page (playback.js) and the detached popup
// (detachPopup.js) so both players behave the same.

// Height of the mouse reveal band: the controls' own height plus some slack,
// but never less than this, so a small bar is still easy to reach.
const MIN_REVEAL_BAND_PX = 96;
const REVEAL_BAND_SLACK_PX = 32;
// How long the bar lingers after the mouse leaves the band.
const MOUSE_LINGER_MS = 800;
// How long a tap reveal lasts without further interaction.
const TAP_LINGER_MS = 2500;

export const FS_SHOW_CLASS = 'fs-show-controls';

function isFullscreenVideo(player) {
  return player.classList.contains('is-fullscreen') && player.classList.contains('has-video');
}

// True when a mouse at clientY is in the bottom band that reveals the bar.
export function inRevealBand(playerRect, controlsHeight, clientY) {
  const band = Math.max(MIN_REVEAL_BAND_PX, (controlsHeight || 0) + REVEAL_BAND_SLACK_PX);
  return clientY >= playerRect.bottom - band && clientY <= playerRect.bottom;
}

export function bindFullscreenVideoChrome(player, doc = document) {
  if (!player?.dataset || player.dataset.fsChromeBound) return;
  player.dataset.fsChromeBound = '1';
  const controls = player.querySelector('.controls');
  let timer = 0;

  const hide = () => {
    clearTimeout(timer);
    timer = 0;
    player.classList.remove(FS_SHOW_CLASS);
  };
  // Show now; hide after `ms`, or stay until the next event when ms is 0.
  const show = (ms) => {
    if (!isFullscreenVideo(player)) return;
    player.classList.add(FS_SHOW_CLASS);
    clearTimeout(timer);
    timer = ms ? setTimeout(hide, ms) : 0;
  };
  const scheduleHide = (ms) => {
    if (!player.classList.contains(FS_SHOW_CLASS) || timer) return;
    timer = setTimeout(hide, ms);
  };

  player.addEventListener('pointermove', (ev) => {
    if (!isFullscreenVideo(player)) return;
    if (ev.pointerType && ev.pointerType !== 'mouse') return;
    const overControls = controls?.contains(ev.target);
    if (overControls || inRevealBand(player.getBoundingClientRect(), controls?.offsetHeight, ev.clientY)) {
      show(0);
    } else {
      scheduleHide(MOUSE_LINGER_MS);
    }
  }, { passive: true });
  player.addEventListener('pointerleave', (ev) => {
    if (!ev.pointerType || ev.pointerType === 'mouse') scheduleHide(MOUSE_LINGER_MS);
  }, { passive: true });
  player.addEventListener('pointerdown', (ev) => {
    if (ev.pointerType && ev.pointerType !== 'mouse') show(TAP_LINGER_MS);
  }, { passive: true });

  doc.addEventListener('fullscreenchange', () => {
    // Entering or leaving fullscreen always starts chrome-free.
    hide();
  });
}
