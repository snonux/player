import assert from 'node:assert/strict';
import { identityCandidates, identityConflictHtml } from '../admin.js';

// Candidate 7 is in Trash (empty path slot), candidate 8 is live.
const conflict = {
  id: 3,
  missing_media_id: 1,
  missing_path: 'old.mp3',
  candidate_media_ids: '[7,8]',
  candidate_paths: ['', 'live.mp3'],
  reason: 'ambiguous',
};

assert.deepEqual(identityCandidates(conflict), [
  { id: 7, path: '' },
  { id: 8, path: 'live.mp3' },
]);

const html = identityConflictHtml(conflict);
const buttons = [...html.matchAll(/<button[^>]*data-identity-merge[^>]*>[^<]*<\/button>/g)].map((m) => m[0]);
assert.equal(buttons.length, 1, 'a trashed candidate offers no merge button');
assert.match(buttons[0], /data-candidate="8"/);
assert.match(buttons[0], /Merge → live\.mp3/);
assert.match(buttons[0], /aria-label="Merge live\.mp3 into older song"/);
assert.doesNotMatch(html, /data-candidate="7"/, 'the trashed id cannot be merged');
assert.match(html, /Candidate 1 \(#7\) is missing or in Trash/);
assert.match(html, /Candidates: #7 \(missing\), live\.mp3/);

// A path list that does not match the ids (older server that skipped missing
// rows) is never paired by index: buttons fall back to the id.
const shifted = { ...conflict, candidate_paths: ['live.mp3'] };
assert.deepEqual(identityCandidates(shifted), [
  { id: 7, path: null },
  { id: 8, path: null },
]);
const shiftedHtml = identityConflictHtml(shifted);
assert.doesNotMatch(shiftedHtml, /data-candidate="7"[^>]*>Merge → live\.mp3/);
assert.match(shiftedHtml, /data-candidate="7"[\s\S]*?Merge → #7/);

// Malformed ids render no merge actions.
assert.deepEqual(identityCandidates({ candidate_media_ids: 'nope' }), []);
assert.match(identityConflictHtml({ id: 1, candidate_media_ids: '{}' }), /Candidates: unknown path/);

console.log('All admin identity conflict tests passed.');
