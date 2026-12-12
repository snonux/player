let els = () => ({});
let isImageMode = () => false;
let playNext = () => {};
let playPrevious = () => {};

let zoomScale = 1;
let panX = 0;
let panY = 0;
let isPanning = false;
let panStart = { x: 0, y: 0 };
let slideshowTimer = null;
let slideshowPausedUntil = 0;
let cropMode = false;
let cropPositionX = 50;
let cropPositionY = 50;
const CROP_PRESETS = [
  { x: 50, y: 50, label: 'C' },
  { x: 50, y: 0, label: 'T' },
  { x: 50, y: 100, label: 'B' },
  { x: 0, y: 50, label: 'L' },
  { x: 100, y: 50, label: 'R' },
];
let cropPresetIndex = 0;

export function initImageViewer(options = {}) {
  els = typeof options.els === 'function' ? options.els : els;
  isImageMode = typeof options.isImageMode === 'function' ? options.isImageMode : isImageMode;
  playNext = typeof options.playNext === 'function' ? options.playNext : playNext;

  playPrevious = typeof options.playPrevious === 'function' ? options.playPrevious : playPrevious;

  const e = els();
  e.btnZoomIn?.addEventListener('click', zoomIn);
  e.btnZoomOut?.addEventListener('click', zoomOut);
  e.btnSlideshow?.addEventListener('click', toggleSlideshow);

  // One gesture owns either navigation, zoom, or pan until all fingers lift.
  let gesture = null;
  const distance = touches => Math.hypot(touches[0].clientX - touches[1].clientX, touches[0].clientY - touches[1].clientY);
  e.image?.addEventListener('touchstart', ev => {
    if (!isImageMode() || cropMode) return;
    ev.preventDefault();
    pauseSlideshow();
    const first = ev.touches[0];
    if (!gesture) gesture = { x: first.clientX, y: first.clientY, lastX: first.clientX, lastY: first.clientY, swipe: zoomScale <= 1, multi: false };
    if (ev.touches.length > 1) {
      gesture.multi = true;
      gesture.distance = distance(ev.touches);
      gesture.scale = zoomScale;
    }
  }, { passive: false });
  e.image?.addEventListener('touchmove', ev => {
    if (!gesture) return;
    ev.preventDefault();
    const first = ev.touches[0];
    if (ev.touches.length > 1) {
      if (gesture.distance > 0) setImageZoom(gesture.scale * distance(ev.touches) / gesture.distance);
    } else if (!gesture.multi && !gesture.swipe) {
      panX += first.clientX - gesture.lastX;
      panY += first.clientY - gesture.lastY;
      applyImageTransform();
    }
    gesture.lastX = first.clientX;
    gesture.lastY = first.clientY;
  }, { passive: false });
  e.image?.addEventListener('touchend', ev => {
    if (!gesture || ev.touches.length) return;
    const dx = gesture.lastX - gesture.x;
    const dy = gesture.lastY - gesture.y;
    if (gesture.swipe && !gesture.multi && Math.abs(dx) >= 64 && Math.abs(dx) > Math.abs(dy) * 1.5) {
      if (dx < 0) playNext({ manual: true });
      else playPrevious();
    }
    gesture = null;
  });
  e.image?.addEventListener('touchcancel', () => { gesture = null; });

  e.image?.addEventListener('mousedown', (ev) => {
    if (zoomScale > 1) {
      isPanning = true;
      panStart = { x: ev.clientX - panX, y: ev.clientY - panY };
      e.image.style.cursor = 'grabbing';
      ev.preventDefault();
    }
  });
  e.image?.addEventListener('wheel', (ev) => {
    ev.preventDefault();
    if (ev.deltaY < 0) zoomIn();
    else zoomOut();
  }, { passive: false });
  window.addEventListener('mousemove', (ev) => {
    if (!isPanning) return;
    panX = ev.clientX - panStart.x;
    panY = ev.clientY - panStart.y;
    applyImageTransform();
  });
  window.addEventListener('mouseup', () => {
    if (isPanning) {
      isPanning = false;
      const image = els().image;
      if (image) image.style.cursor = zoomScale > 1 ? 'grab' : 'zoom-in';
    }
  });
}

function setImageZoom(s) {
  zoomScale = Math.max(0.5, Math.min(s, 5));
  applyImageTransform();
}

function applyImageTransform() {
  const e = els();
  if (!e.image) return;
  e.image.style.transform = `translate(${panX}px, ${panY}px) scale(${zoomScale})`;
  e.image.style.cursor = zoomScale > 1 ? 'grab' : 'zoom-in';
}

export function resetImageZoom() {
  zoomScale = 1;
  panX = 0;
  panY = 0;
  applyImageTransform();
}

export function zoomIn() {
  setImageZoom(zoomScale * 1.25);
  pauseSlideshow();
}

export function zoomOut() {
  setImageZoom(zoomScale / 1.25);
  pauseSlideshow();
}

export function resetZoom() {
  resetImageZoom();
  pauseSlideshow();
}

// Positive directions move the viewport right/down through the zoomed image.
export function panImage(dx, dy) {
  if (!isImageMode() || zoomScale <= 1 || cropMode) return false;
  panX -= dx;
  panY -= dy;
  applyImageTransform();
  pauseSlideshow();
  return true;
}

export function toggleSlideshow() {
  if (!isImageMode()) return;
  if (slideshowTimer) stopSlideshow();
  else startSlideshow();
}

export function isSlideshowActive() {
  return !!slideshowTimer;
}

function startSlideshow() {
  if (slideshowTimer) clearInterval(slideshowTimer);
  slideshowPausedUntil = 0;
  slideshowTimer = setInterval(() => {
    if (Date.now() < slideshowPausedUntil) return;
    if (!isImageMode()) { stopSlideshow(); return; }
    playNext();
  }, 5000);
  const btn = els().btnSlideshow;
  if (btn) { btn.textContent = '⏸'; btn.setAttribute('aria-label', 'Pause slideshow'); }
}

export function stopSlideshow() {
  clearInterval(slideshowTimer);
  slideshowTimer = null;
  const btn = els().btnSlideshow;
  if (btn) { btn.textContent = '⏵'; btn.setAttribute('aria-label', 'Start slideshow'); }
}

export function pauseSlideshow() {
  slideshowPausedUntil = Date.now() + 10000;
}

export function toggleCrop() {
  const e = els();
  if (!e.player) return;
  if (!document.fullscreenElement) return;
  cropMode = !cropMode;
  e.player.classList.toggle('crop-mode', cropMode);
  updateCropButton();
  if (!cropMode) {
    resetCropPosition();
  } else {
    applyCropPosition();
  }
}

function applyCropPosition() {
  const e = els();
  if (!e.player) return;
  e.player.style.setProperty('--crop-x', cropPositionX + '%');
  e.player.style.setProperty('--crop-y', cropPositionY + '%');
  updateCropIndicator();
}

// The fullscreen ✂️ toggle reports its state to assistive technology and
// flips its label to the action the next press performs.
function updateCropButton() {
  const btn = els().btnCrop;
  if (!btn?.setAttribute) return;
  btn.setAttribute('aria-pressed', String(cropMode));
  const label = cropMode ? 'Show whole picture (c)' : 'Crop to screen (c)';
  btn.setAttribute('aria-label', label);
  btn.title = label;
}

function updateCropIndicator() {
  const e = els();
  if (!e.cropIndicator) return;
  if (!cropMode) {
    e.cropIndicator.classList.add('hidden');
    return;
  }
  const snap = 5;
  let label = '';
  if (Math.abs(cropPositionX - 50) <= snap && Math.abs(cropPositionY - 50) <= snap) label = 'C';
  else if (Math.abs(cropPositionX - 50) <= snap && cropPositionY <= snap) label = 'T';
  else if (Math.abs(cropPositionX - 50) <= snap && cropPositionY >= 95) label = 'B';
  else if (cropPositionX <= snap && Math.abs(cropPositionY - 50) <= snap) label = 'L';
  else if (cropPositionX >= 95 && Math.abs(cropPositionY - 50) <= snap) label = 'R';
  else label = Math.round(cropPositionX) + ',' + Math.round(cropPositionY);
  e.cropIndicator.textContent = label;
  e.cropIndicator.classList.remove('hidden');
}

export function resetCropPosition() {
  cropPositionX = 50;
  cropPositionY = 50;
  cropPresetIndex = 0;
  applyCropPosition();
}

export function clearCropMode() {
  cropMode = false;
  const e = els();
  e.player?.classList.remove('crop-mode');
  updateCropButton();
  resetCropPosition();
}

export function shiftCropPosition(dx, dy) {
  if (!cropMode) return false;
  cropPositionX = Math.max(0, Math.min(100, cropPositionX + dx));
  cropPositionY = Math.max(0, Math.min(100, cropPositionY + dy));
  applyCropPosition();
  return true;
}

export function cycleCropPosition() {
  if (!cropMode) return;
  cropPresetIndex = (cropPresetIndex + 1) % CROP_PRESETS.length;
  const preset = CROP_PRESETS[cropPresetIndex];
  cropPositionX = preset.x;
  cropPositionY = preset.y;
  applyCropPosition();
}
