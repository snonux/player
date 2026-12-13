import { API } from '../api.js';
import { state } from '../state.js';
import { escapeHtml, toast } from '../utils.js';
import { dismissSidebarAfterNav } from './help.js';

let loadMediaCallback = () => {};

export function initSets({ onLoadMedia } = {}) {
  loadMediaCallback = onLoadMedia || (() => {});
}

// Hidden sets stay in state.sets so playback and search can still name them.
// The sidebar and the number keys use only the ones on display.
export function visibleSets() {
  return state.sets.filter((set) => !set.hidden);
}

export function hiddenSets() {
  return state.sets.filter((set) => set.hidden);
}

export function setsOnDisplay() {
  return state.showHiddenSets ? hiddenSets() : visibleSets();
}

function setRowHtml(set, index) {
  const key = index < 9 ? `<kbd class="nav-kbd" aria-hidden="true">${index + 1}</kbd>` : '';
  return `<div class="set-row" tabindex="0" role="button" data-id="${set.id}" aria-label="Set ${escapeHtml(set.name)}">
        <span class="set-item flex-1-18" data-id="${set.id}"><span class="set-name">${escapeHtml(set.name)}</span>${key}</span>
      </div>`;
}

function hiddenSetsButton() {
  const count = hiddenSets().length;
  if (!count) return '';
  const active = state.showHiddenSets ? ' active' : '';
  return `<button type="button" class="btn btn-ghost nav-item${active}" id="hidden-sets" aria-pressed="${state.showHiddenSets}">Hidden sets (${count})</button>`;
}

export function renderSets() {
  const el = document.getElementById('set-list');
  if (el) {
    // Sidebar stays navigation-only; regenerate-cover lives on set cards → More.
    // The first nine visible sets show their number key (1–9 opens them).
    el.innerHTML = visibleSets().map(setRowHtml).join('') + hiddenSetsButton();
    el.querySelectorAll('.set-row').forEach((row) => {
      row.addEventListener('click', (e) => {
        e.preventDefault();
        if (selectSet(parseInt(row.dataset.id, 10))) dismissSidebarAfterNav();
      });
    });
    el.querySelector('#hidden-sets')?.addEventListener('click', () => {
      if (openHiddenSets()) dismissSidebarAfterNav();
    });
  }
  updateSetRowsUI();
}

export async function openHiddenSets() {
  state.showHiddenSets = true;
  state.selectedSetId = null;
  state.selectedSetIds = [];
  state.folderPath = '';
  state.mediaPage = 0;
  renderSets();
  await loadMediaCallback();
  return true;
}

export function selectSet(id) {
  if (!Number.isFinite(id)) return false;
  const set = state.sets.find(set => set.id === id);
  if (!set) return false;
  state.showHiddenSets = false;
  state.selectedSetIds = [id];
  state.selectedSetId = id;
  state.folderPath = '';
  updateSetRowsUI();
  loadMediaCallback();
  return true;
}

export function selectSetByHotkey(key) {
  const sets = visibleSets();
  const index = parseInt(key, 10) - 1;
  if (!Number.isFinite(index) || index < 0 || index >= 9 || index >= sets.length) {
    return false;
  }
  if (!selectSet(sets[index].id)) return false;
  dismissSidebarAfterNav();
  return true;
}

// H toggles one set: the focused sidebar row, else the selected set card,
// else the set that is already open. Nothing selected does nothing.
export function hideTargetSetId() {
  const row = document.activeElement?.closest?.('#sidebar .set-row, #set-list .set-row');
  const rowId = parseInt(row?.dataset?.id, 10);
  if (Number.isFinite(rowId)) return rowId;
  const card = document.querySelector('#media-grid .set-card.selected');
  const cardId = parseInt(card?.dataset?.setId, 10);
  if (Number.isFinite(cardId)) return cardId;
  return state.selectedSetId;
}

export async function toggleSetHidden(id) {
  const set = state.sets.find((item) => item.id === id);
  if (!set) return false;
  const hidden = !set.hidden;
  try {
    const result = await API.setHidden(id, hidden);
    set.hidden = typeof result?.hidden === 'boolean' ? result.hidden : hidden;
  } catch (err) {
    toast(err.message || 'Could not update the set', 'error');
    return false;
  }
  toast(set.hidden ? `Hidden ${set.name}` : `Showing ${set.name}`);
  renderSets();
  await loadMediaCallback();
  return true;
}

export async function toggleHiddenTarget() {
  const id = hideTargetSetId();
  if (!Number.isFinite(id)) return false;
  return toggleSetHidden(id);
}

export function updateSetRowsUI() {
  document.querySelectorAll('#set-list .set-row').forEach((row) => {
    const id = parseInt(row.dataset.id, 10);
    const item = row.querySelector('.set-item');
    if (!item) return;
    item.classList.toggle('active', id === state.selectedSetId);
    item.classList.toggle('selected', state.selectedSetIds.includes(id));
  });
  const hiddenBtn = document.getElementById('hidden-sets');
  hiddenBtn?.classList.toggle('active', state.showHiddenSets);
  hiddenBtn?.setAttribute('aria-pressed', String(Boolean(state.showHiddenSets)));
}

export function toggleSetSelection() {
  const sidebar = document.getElementById('sidebar');
  if (!sidebar) return;
  const focused = document.activeElement.closest('.set-row');
  if (!focused) return;
  const id = parseInt(focused.dataset.id, 10);
  const idx = state.selectedSetIds.indexOf(id);
  if (idx >= 0) {
    state.selectedSetIds.splice(idx, 1);
  } else {
    state.selectedSetIds.push(id);
  }
  if (state.selectedSetIds.length) {
    state.selectedSetId = state.selectedSetIds[state.selectedSetIds.length - 1];
  } else {
    state.selectedSetId = null;
  }
  state.folderPath = '';
  updateSetRowsUI();
  loadMediaCallback();
}

export function setSetByDelta(dx) {
  const sets = visibleSets();
  if (!sets.length) return;
  let idx = sets.findIndex((s) => s.id === state.selectedSetId);
  if (idx < 0) idx = 0;
  const nextIdx = (idx + dx + sets.length) % sets.length;
  selectSet(sets[nextIdx].id);
}
