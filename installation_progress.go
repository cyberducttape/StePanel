package stepanel

import (
	"context"
	"net/http"
	"time"
)

type installationProgressResponse struct {
	SiteCount          int `json:"site_count"`
	RehearsedSiteCount int `json:"rehearsed_site_count"`
	// ApplicationTestedSiteCount counts active sites whose newest attempted
	// full application restore passed. RehearsedSiteCount also counts
	// archive-only checks, which do not prove the application starts.
	ApplicationTestedSiteCount   int        `json:"application_tested_site_count"`
	FirstWebsiteComplete         bool       `json:"first_website_complete"`
	RecoveryVerificationComplete bool       `json:"recovery_verification_complete"`
	OffsiteRestoreVerified       bool       `json:"offsite_restore_verified"`
	LastVerifiedOffsiteRestore   *time.Time `json:"last_verified_offsite_restore,omitempty"`
	NotificationTestComplete     bool       `json:"notification_test_complete"`
	LastNotificationTest         *time.Time `json:"last_notification_test,omitempty"`
	NotificationTestDetail       string     `json:"notification_test_detail"`
	CheckedAt                    time.Time  `json:"checked_at"`
}

// installationProgress returns aggregate evidence for the notifications,
// first-website, and recovery installation phases. It is administrator-only and omits site
// names and credentials so it is safe to combine with the public status file.
func (a *App) installationProgress(w http.ResponseWriter, r *http.Request) {
	if !a.requireCustomerScope(w, r, "admin:read") {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), overviewBuildTimeout)
	defer cancel()
	var sites []siteOverview
	var err error
	if a.MetadataCache != nil {
		sites, err = a.MetadataCache.GetOrBuildSiteOverviews(ctx, a.buildSiteOverviewSnapshotContext)
	} else {
		sites, err = a.buildSiteOverviewSnapshotContext(ctx)
	}
	if err != nil {
		http.Error(w, "installation site progress is unavailable", http.StatusServiceUnavailable)
		return
	}
	active := make(map[string]struct{}, len(sites))
	for _, site := range sites {
		if site.Exists && site.Site != "" {
			active[site.Site] = struct{}{}
		}
	}
	var passed map[string]struct{}
	var applicationProofs map[string]time.Time
	if a.Recovery != nil {
		passed, err = a.Recovery.LatestPassingSites(ctx)
		if err == nil {
			applicationProofs, err = a.Recovery.LatestApplicationProofs(ctx)
		}
		if err != nil {
			http.Error(w, "installation recovery progress is unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	applicationTested := 0
	for site := range active {
		if _, ok := applicationProofs[site]; ok {
			applicationTested++
		}
	}
	rehearsedCount := 0
	offsiteVerified := false
	var lastRestore *time.Time
	for site := range active {
		if _, ok := passed[site]; ok {
			rehearsedCount++
			if a.Config.OffsiteTarget == "" || a.BackupIndex == nil {
				continue
			}
			summary, summaryErr := a.BackupIndex.OffsiteSummaryForSite(a.Config.OffsiteTarget, site)
			if summaryErr != nil || summary.LastVerifiedRestore == nil {
				continue
			}
			offsiteVerified = true
			if lastRestore == nil || summary.LastVerifiedRestore.After(*lastRestore) {
				t := *summary.LastVerifiedRestore
				lastRestore = &t
			}
		}
	}
	recoveryComplete := len(active) > 0 && rehearsedCount > 0 && offsiteVerified
	notificationStatus := operatorNotificationTestStatus{Detail: "notification test status is unavailable"}
	if a.Notifications != nil {
		notificationStatus, err = a.Notifications.testStatus(ctx, a.Config)
		if err != nil {
			http.Error(w, "installation notification progress is unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	writeJSON(w, http.StatusOK, installationProgressResponse{
		SiteCount:                    len(active),
		RehearsedSiteCount:           rehearsedCount,
		ApplicationTestedSiteCount:   applicationTested,
		FirstWebsiteComplete:         len(active) > 0,
		RecoveryVerificationComplete: recoveryComplete,
		OffsiteRestoreVerified:       offsiteVerified,
		LastVerifiedOffsiteRestore:   lastRestore,
		NotificationTestComplete:     notificationStatus.Complete,
		LastNotificationTest:         notificationStatus.TestedAt,
		NotificationTestDetail:       notificationStatus.Detail,
		CheckedAt:                    time.Now().UTC(),
	})
}
