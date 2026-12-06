(() => {
  'use strict';
  const updateMetric = async (elementID, endpoint, transform) => {
    const element = document.getElementById(elementID);
    if (!element) return;
    try {
      element.classList.add('loading');
      const request = endpoint === '/api/backups/summary' && window.StepanelInventory
        ? window.StepanelInventory.getBackupSummaries()
        : StepanelAPI.request(endpoint);
      const value = transform(await request);
      element.textContent = value;
      element.classList.remove('loading', 'unavailable');
    } catch (error) {
      element.textContent = `Unavailable (${error.message})`;
      element.classList.remove('loading');
      element.classList.add('unavailable');
    }
  };
  const updateSiteMetrics = async () => {
    const sites = ['siteCount', 'domainCount'].map((id) => document.getElementById(id)).filter(Boolean);
    if (!sites.length) return;
    sites.forEach((element) => element.classList.add('loading'));
    try {
      const data = await (window.StepanelInventory?.getSites() || StepanelAPI.request('/api/sites/overview'));
      const activeSites = (data.sites || []).filter((site) => !site.deleted);
      const values = [activeSites.length, activeSites.reduce((count, site) => count + (site.routes || []).length, 0)];
      sites.forEach((element, index) => {
        element.textContent = String(values[index]);
        element.classList.remove('loading', 'unavailable');
      });
    } catch (error) {
      sites.forEach((element) => {
        element.textContent = `Unavailable (${error.message})`;
        element.classList.remove('loading');
        element.classList.add('unavailable');
      });
    }
  };
  const age = (date) => {
    const seconds = Math.max(0, Math.floor((Date.now() - date.getTime()) / 1000));
    if (seconds < 60) return 'Just now';
    if (seconds < 3600) return `${Math.floor(seconds / 60)}m ago`;
    if (seconds < 86400) return `${Math.floor(seconds / 3600)}h ago`;
    if (seconds < 604800) return `${Math.floor(seconds / 86400)}d ago`;
    return date.toLocaleDateString();
  };
  const refresh = () => {
    updateSiteMetrics();
    updateMetric('backupFreshness', '/api/backups/summary', (data) => {
      const summaries = (data.summaries || []).filter((summary) => summary.last_verified_backup);
      const latestSummary = summaries.sort((a, b) => Date.parse(b.last_verified_backup.verified_at) - Date.parse(a.last_verified_backup.verified_at))[0];
      if (!latestSummary) return 'No verified backups yet';
      const lastVerified = age(new Date(latestSummary.last_verified_backup.verified_at));
      if (latestSummary.verification_state === 'verification_failed') return `Backup changed since verification · last checked ${lastVerified}`;
      if (latestSummary.verification_state === 'verification_expired') return `Verification due · last checked ${lastVerified}`;
      return lastVerified;
    });
  };
  let timer;
  let inView = !('IntersectionObserver' in window);
  const start = () => {
    if (document.hidden || !inView || timer) return;
    refresh();
    timer = window.setInterval(refresh, 30000);
  };
  const stop = () => { if (timer) window.clearInterval(timer); timer = undefined; };
  if ('IntersectionObserver' in window) {
    const observer = new IntersectionObserver(([entry]) => {
      inView = entry.isIntersecting;
      if (inView) start(); else stop();
    });
    const metrics = document.querySelector('.metrics');
    if (metrics) observer.observe(metrics);
    else inView = true;
  }
  document.addEventListener('visibilitychange', () => { if (document.hidden) stop(); else start(); });
  start();
  window.dashboardUpdater = Object.freeze({ refresh, destroy: stop });
})();
