import assert from 'node:assert/strict';

function classList() {
  const values = new Set();
  return {
    add(c) { values.add(c); },
    remove(c) { values.delete(c); },
    contains(c) { return values.has(c); },
    toggle(c, on) {
      if (on) values.add(c); else values.delete(c);
    },
  };
}

function mockElement() {
  return {
    classList: classList(),
    className: '',
    innerHTML: '',
    textContent: '',
    dataset: {},
    hidden: false,
    addEventListener() {},
    querySelectorAll() { return []; },
    querySelector() { return null },
    append() {},
    setAttribute() {},
    closest() { return null; },
  };
}

const setList = mockElement();
const grid = mockElement();
const toastEl = mockElement();
let selectedCard = null;
let keydownHandler = null;

globalThis.matchMedia = () => ({
  matches: false,
  addEventListener() {},
  removeEventListener() {},
});
globalThis.location = { pathname: '/index.html', href: '', search: '' };
globalThis.localStorage = { getItem: () => null, setItem() {} };
globalThis.document = {
  activeElement: { closest: () => null },
  addEventListener(type, fn) {
    if (type === 'keydown') keydownHandler = fn;
  },
  dispatchEvent() {},
  getElementById(id) {
    if (id === 'set-list') return setList;
    if (id === 'media-grid') return grid;
    if (id === 'toast') return toastEl;
    if (id === 'result-count') return mockElement();
    if (id === 'breadcrumb-bar' || id === 'empty-hint') return mockElement();
    return null;
  },
  querySelector(sel) {
    if (String(sel).includes('.set-card.selected')) return selectedCard;
    return null;
  },
  querySelectorAll() { return []; },
  createElement() {
    return { className: '', textContent: '', addEventListener() {} };
  },
};

const { state } = await import('../state.js');
const { API } = await import('../api.js');
const sets = await import('../views/sets.js');
const { loadMedia } = await import('../views/media-grid.js');
const { initKeyboard } = await import('../keyboard.js');

const hiddenCalls = [];
API.setHidden = async (id, hidden) => {
  hiddenCalls.push({ id, hidden });
  return { hidden };
};

state.sets = [
  { id: 1, name: 'Archive', hidden: true },
  { id: 2, name: 'Movies', hidden: false },
];
state.selectedSetId = null;
state.selectedSetIds = [];
state.showHiddenSets = false;
state.music = null;
state.virtualSet = '';
state.folderPath = '';
state.mediaPage = 0;
state.filters = {
  type: '', search: '', favorites: false, tags: '', sort: '',
  minDuration: '', maxDuration: '', minFileSize: '', maxFileSize: '',
};

sets.initSets({ onLoadMedia: () => loadMedia() });
sets.renderSets();

assert.match(setList.innerHTML, /Movies/);
assert.doesNotMatch(setList.innerHTML, /Archive/);
assert.match(setList.innerHTML, /Hidden sets \(1\)/);
assert.equal(sets.setsOnDisplay().map((set) => set.name).join(), 'Movies');

await loadMedia();
assert.match(grid.innerHTML, /Movies/);
assert.match(grid.innerHTML, /Hide set/);
assert.doesNotMatch(grid.innerHTML, /Archive/);

await sets.openHiddenSets();
assert.equal(state.showHiddenSets, true);
assert.match(grid.innerHTML, /Archive/);
assert.match(grid.innerHTML, /Show set/);
assert.doesNotMatch(grid.innerHTML, /Movies/);
assert.deepEqual(sets.setsOnDisplay().map((set) => set.id), [1]);

assert.equal(sets.selectSetByHotkey('1'), true);
assert.equal(state.selectedSetId, 2, 'number keys follow the visible Sets list');
assert.equal(state.showHiddenSets, false);

await sets.openHiddenSets();
selectedCard = { dataset: { setId: '1' } };
let toggled = 0;
let pending = Promise.resolve();
initKeyboard({
  toggleSetHidden: () => {
    toggled += 1;
    pending = sets.toggleHiddenTarget();
  },
});

const event = {
  key: 'H',
  shiftKey: true,
  target: { tagName: 'DIV', isContentEditable: false, closest: () => null },
  preventDefault() { event.defaultPrevented = true; },
};
keydownHandler(event);
await pending;

assert.equal(toggled, 1);
assert.equal(event.defaultPrevented, true);
assert.deepEqual(hiddenCalls, [{ id: 1, hidden: false }]);
assert.equal(state.sets.find((set) => set.id === 1).hidden, false);
assert.match(toastEl.textContent, /Showing Archive/);
assert.doesNotMatch(grid.innerHTML, /Archive/, 'shown set leaves the Hidden sets grid');
assert.match(setList.innerHTML, /Archive/);
assert.doesNotMatch(setList.innerHTML, /Hidden sets/);

event.key = 'h';
event.defaultPrevented = false;
keydownHandler(event);
await Promise.resolve();
assert.equal(toggled, 1, 'lowercase h stays move-left and does not hide a set');
