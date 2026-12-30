(() => {
  'use strict';
  const reviewDispositions = new Set(['skipped', 'staged', 'unsupported', 'failed']);
  window.StepanelCPMoveReview = Object.freeze({
    requiresReview(jobState, value = {}) {
      return Boolean(jobState !== 'completed'
        || (value.components || []).some((item) => reviewDispositions.has(item.disposition))
        || (value.migration_evidence || []).some((item) => reviewDispositions.has(item.disposition) || ['partial', 'not_inspected'].includes(item.status))
        || (value.application_rehearsal && value.application_rehearsal.status !== 'passed'));
    },
  });
})();
