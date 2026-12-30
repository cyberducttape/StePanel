const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, '../../web/static/cpmove-review.js'), 'utf8');
const window = {};
vm.runInNewContext(source, { window });
const requiresReview = window.StepanelCPMoveReview.requiresReview;

test('cPanel migration review state remains clear only when nothing needs operator follow-up', () => {
  assert.equal(requiresReview('completed', { components: [{ disposition: 'imported' }] }), false);
  assert.equal(requiresReview('completed', { components: [{ category: 'mailboxes', disposition: 'staged' }] }), true);
  for (const disposition of ['skipped', 'unsupported', 'failed']) {
    assert.equal(requiresReview('completed', { components: [{ disposition }] }), true, disposition);
  }
  assert.equal(requiresReview('failed', {}), true);
  assert.equal(requiresReview('completed', { migration_evidence: [{ status: 'partial' }] }), true);
  assert.equal(requiresReview('completed', { migration_evidence: [{ status: 'not_inspected' }] }), true);
  assert.equal(requiresReview('completed', { migration_evidence: [{ status: 'completed', disposition: 'staged' }] }), true);
  assert.equal(requiresReview('completed', { application_rehearsal: { status: 'failed' } }), true);
  assert.equal(requiresReview('completed', { application_rehearsal: { status: 'passed' } }), false);
});
