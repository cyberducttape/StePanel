package stepanel

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/rand"
	"sort"
	"strings"
	"time"
)

// hostReconciler applies one domain of desired host state (routes, SSH
// access, workers, ...) and reports the resources it could not apply.
type hostReconciler struct {
	name string
	run  func(context.Context) ([]string, map[string]string)
}

func (a *App) hostReconcilers() []hostReconciler {
	return []hostReconciler{
		// Application activation journals can remain after a runtime rollback
		// could not finish. Recover them during the normal retry cycle as well
		// as startup, while holding the same per-site fenced mutation lock.
		{"application activation", a.reconcileAppActivations},
		// Suspension runs first so no later domain can bring a suspended
		// site back before its suspension is re-applied.
		{"site suspension", a.reconcileSiteSuspensions},
		{"routes", a.reconcileRoutes},
		{"SSH access", a.reconcileSiteAccess},
		{"workers", a.reconcileWorkers},
		{"PHP profile", a.reconcilePHPProfiles},
		{"Python application", a.reconcilePythonApps},
		{"scheduled task", a.reconcileTasks},
		{"resource profile", a.reconcileResourceProfiles},
		{"environment", a.reconcileEnvironments},
	}
}

// hostReconcileFailureLimit bounds how many failed resources one readiness
// detail names; the count still covers all of them.
const hostReconcileFailureLimit = 5

// runHostReconcilers runs each domain under its own deadline, so a slow
// helper in an early domain cannot starve the later ones. It returns the
// domains that left any resource unapplied, with one error per domain.
func runHostReconcilers(domains []hostReconciler, timeout time.Duration) ([]hostReconciler, []error) {
	return runHostReconcilersContext(context.Background(), domains, timeout)
}

func runHostReconcilersContext(parent context.Context, domains []hostReconciler, timeout time.Duration) ([]hostReconciler, []error) {
	var failedDomains []hostReconciler
	var errs []error
	for _, domain := range domains {
		if parent.Err() != nil {
			break
		}
		ctx, cancel := context.WithTimeout(parent, timeout)
		reconciled, failed := domain.run(ctx)
		cancel()
		dropSuspendedSiteRefusals(failed)
		if len(failed) == 0 {
			continue
		}
		log.Printf("%s reconciliation incomplete: reconciled=%d failed=%d", domain.name, len(reconciled), len(failed))
		failedDomains = append(failedDomains, domain)
		errs = append(errs, hostReconcileError(domain.name, len(reconciled), failed))
	}
	return failedDomains, errs
}

// dropSuspendedSiteRefusals removes resources that a domain skipped because
// their site is suspended (ADR-0008). They are intentionally not applied; the
// site suspension domain owns that site's host state until it is resumed.
func dropSuspendedSiteRefusals(failed map[string]string) {
	for key, message := range failed {
		if strings.Contains(message, errSiteSuspended.Error()) {
			delete(failed, key)
		}
	}
}

func hostReconcileError(name string, reconciled int, failed map[string]string) error {
	keys := make([]string, 0, len(failed))
	for key := range failed {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	details := make([]string, 0, hostReconcileFailureLimit)
	for _, key := range keys {
		if len(details) == hostReconcileFailureLimit {
			details = append(details, fmt.Sprintf("and %d more", len(keys)-hostReconcileFailureLimit))
			break
		}
		details = append(details, key+": "+failed[key])
	}
	return fmt.Errorf("%s reconciliation failed for %d of %d resource(s): %s", name, len(failed), len(failed)+reconciled, strings.Join(details, "; "))
}

// Host reconciliation retries back off from the first delay to the maximum.
var (
	hostReconcileRetryFirst    = 30 * time.Second
	hostReconcileRetryMax      = 10 * time.Minute
	hostReconcileHealthyPeriod = 5 * time.Minute
	hostReconcileRetryLimit    = 12
)

func jitteredHostReconcileDelay(delay time.Duration) time.Duration {
	spread := delay / 5
	if spread <= 0 {
		return delay
	}
	return delay - spread + time.Duration(rand.Int63n(int64(2*spread+1)))
}

// retryHostReconcilers re-runs the domains that failed at startup until
// each applies cleanly, publishing the remaining failures to readiness after
// every pass. Readiness recovers without a restart once the host converges.
func (a *App) retryHostReconcilers(ctx context.Context, domains []hostReconciler, timeout time.Duration) {
	delay := hostReconcileRetryFirst
	for attempt := 0; len(domains) > 0 && attempt < hostReconcileRetryLimit; attempt++ {
		timer := time.NewTimer(jitteredHostReconcileDelay(delay))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		var errs []error
		domains, errs = runHostReconcilersContext(ctx, domains, timeout)
		a.startup.setHostState(errors.Join(errs...))
		if len(domains) == 0 {
			log.Printf("host reconciliation recovered; startup readiness no longer degraded by host state")
		}
		delay = min(2*delay, hostReconcileRetryMax)
	}
	if len(domains) > 0 {
		log.Printf("host reconciliation retry window exhausted after %d attempts; durable desired state remains pending for the next reconciliation cycle", hostReconcileRetryLimit)
	}
}

// monitorHostReconcilers revisits durable host state during normal operation.
// Reconciler implementations apply only pending or missing state and take the
// existing per-site locks before mutation. After a bounded retry burst, a
// slower full pass starts a new cycle; failures remain durable and visible in
// readiness between cycles.
func (a *App) monitorHostReconcilers(ctx context.Context, initial []hostReconciler, timeout time.Duration) {
	monitorHostReconcilerLoop(ctx, initial, timeout, a.hostReconcilers, func(err error, pending int) {
		a.startup.setHostState(err)
		if a.Metrics != nil {
			a.Metrics.ObserveHostReconcile(pending, err)
		}
	})
}

func monitorHostReconcilerLoop(ctx context.Context, initial []hostReconciler, timeout time.Duration,
	allDomains func() []hostReconciler, publish func(error, int),
) {
	domains := initial
	delay := hostReconcileHealthyPeriod
	if len(domains) > 0 {
		delay = hostReconcileRetryFirst
	}
	for {
		timer := time.NewTimer(jitteredHostReconcileDelay(delay))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if len(domains) == 0 {
			domains = allDomains()
		}
		domains, errs := runHostReconcilersContext(ctx, domains, timeout)
		publish(errors.Join(errs...), len(domains))
		if len(domains) == 0 {
			delay = hostReconcileHealthyPeriod
			continue
		}
		log.Printf("runtime host reconciliation has %d domain(s) pending", len(domains))
		delay = hostReconcileRetryFirst
		for attempt := 0; len(domains) > 0 && attempt < hostReconcileRetryLimit; attempt++ {
			timer := time.NewTimer(jitteredHostReconcileDelay(delay))
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			domains, errs = runHostReconcilersContext(ctx, domains, timeout)
			publish(errors.Join(errs...), len(domains))
			if len(domains) == 0 {
				log.Printf("runtime host reconciliation recovered")
			}
			delay = min(2*delay, hostReconcileRetryMax)
		}
		if len(domains) > 0 {
			log.Printf("runtime host reconciliation retry window exhausted after %d attempts; pending state remains durable and will be retried during the next full pass", hostReconcileRetryLimit)
		}
		domains = nil
		delay = hostReconcileHealthyPeriod
	}
}
