package stepanel

import (
	"context"
	"net/http"
	"sort"
	"time"

	"github.com/cyberducttape/StePanel/internal/recovery"
)

type installationProgressResponse struct {
	SiteCount          int `json:"site_count"`
	RehearsedSiteCount int `json:"rehearsed_site_count"`
	// ApplicationTestedSiteCount counts active sites whose newest attempted
	// full application restore passed. RehearsedSiteCount also counts
	// archive-only checks, which do not prove the application starts.
	ApplicationTestedSiteCount                int                    `json:"application_tested_site_count"`
	LatestBackupRestorePassedSiteCount        int                    `json:"latest_backup_restore_passed_site_count"`
	LatestBackupOffsiteRestorePassedSiteCount int                    `json:"latest_backup_offsite_restore_passed_site_count"`
	RecoveryEvidenceExpiredSiteCount          int                    `json:"recovery_evidence_expired_site_count"`
	RecoverySites                             []recoverySiteProgress `json:"recovery_sites"`
	FirstWebsiteComplete                      bool                   `json:"first_website_complete"`
	RecoveryVerificationComplete              bool                   `json:"recovery_verification_complete"`
	OffsiteRestoreVerified                    bool                   `json:"offsite_restore_verified"`
	LastVerifiedOffsiteRestore                *time.Time             `json:"last_verified_offsite_restore,omitempty"`
	NotificationTestComplete                  bool                   `json:"notification_test_complete"`
	LastNotificationTest                      *time.Time             `json:"last_notification_test,omitempty"`
	NotificationTestDetail                    string                 `json:"notification_test_detail"`
	// AdministratorMFAEnabled reports whether the administrator sign-in
	// requires an authenticator code.
	AdministratorMFAEnabled bool      `json:"administrator_mfa_enabled"`
	CheckedAt               time.Time `json:"checked_at"`
}

type recoverySiteProgress struct {
	Site                             string     `json:"site"`
	LatestBackup                     string     `json:"latest_backup,omitempty"`
	LatestBackupCreatedAt            *time.Time `json:"latest_backup_created_at,omitempty"`
	LatestBackupVerifiedAt           *time.Time `json:"latest_backup_verified_at,omitempty"`
	BackupIntegrityState             string     `json:"backup_integrity_state"`
	ApplicationRestoreBackup         string     `json:"application_restore_backup,omitempty"`
	ApplicationRestoreAt             *time.Time `json:"application_restore_at,omitempty"`
	LatestBackupRestorePassed        bool       `json:"latest_backup_restore_passed"`
	LatestBackupOffsiteRestorePassed bool       `json:"latest_backup_offsite_restore_passed"`
	OffsiteRestoreAt                 *time.Time `json:"offsite_restore_at,omitempty"`
	EvidenceExpired                  bool       `json:"evidence_expired"`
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
	activeNames := make([]string, 0, len(active))
	for site := range active {
		activeNames = append(activeNames, site)
	}
	sort.Strings(activeNames)
	var passed map[string]struct{}
	applicationProofs := map[string]recovery.Rehearsal{}
	if a.Recovery != nil {
		passed, err = a.Recovery.LatestPassingSites(ctx)
		if err == nil {
			applicationProofs, err = a.Recovery.LatestApplicationProofDetails(ctx)
		}
		if err != nil {
			http.Error(w, "installation recovery progress is unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	backupSites := make([]SiteCapability, 0, len(active))
	for _, site := range activeNames {
		backupSites = append(backupSites, AuthorizedSite{site: site})
	}
	backupSummaries, err := latestBackupSummariesForSites(a.Config.BackupRoot, backupSites, a.Config.backupVerificationKeys()...)
	if err != nil {
		http.Error(w, "installation backup progress is unavailable", http.StatusServiceUnavailable)
		return
	}
	backupBySite := make(map[string]SiteBackupSummary, len(backupSummaries))
	for _, summary := range backupSummaries {
		backupBySite[summary.Site] = summary
	}
	applicationTested, latestBackupRestorePassed, latestBackupOffsiteRestorePassed, expiredEvidence := 0, 0, 0, 0
	recoverySites := make([]recoverySiteProgress, 0, len(active))
	now := time.Now().UTC()
	var lastRestore *time.Time
	for _, site := range activeNames {
		progress := recoverySiteProgress{Site: site}
		policy := a.rehearsalPolicy(site)
		if summary, ok := backupBySite[site]; ok {
			progress.BackupIntegrityState = summary.VerificationState
			if summary.LatestBackup != nil {
				progress.LatestBackup = summary.LatestBackup.Name
				created := summary.LatestBackup.CreatedAt
				progress.LatestBackupCreatedAt = &created
				if summary.LatestBackup.VerifiedAt != nil {
					verified := *summary.LatestBackup.VerifiedAt
					progress.LatestBackupVerifiedAt = &verified
					progress.EvidenceExpired = summary.VerificationState == "verification_expired" || summary.VerificationState == "verification_failed"
				}
			}
		}
		if progress.LatestBackupCreatedAt != nil && policy.BackupMaxAge > 0 && now.Sub(*progress.LatestBackupCreatedAt) > policy.BackupMaxAge {
			progress.EvidenceExpired = true
		}
		if proof, ok := applicationProofs[site]; ok {
			applicationTested++
			progress.ApplicationRestoreBackup = proof.Backup
			at := proof.FinishedAt
			progress.ApplicationRestoreAt = &at
			progress.LatestBackupRestorePassed = progress.LatestBackup != "" && progress.LatestBackup == proof.Backup
			if policy.RehearsalMaxAge > 0 && now.Sub(at) > policy.RehearsalMaxAge {
				progress.EvidenceExpired = true
			}
		}
		if a.Config.OffsiteTarget != "" && a.BackupIndex != nil && progress.LatestBackup != "" {
			_, _, restoredAt, evidenceErr := a.BackupIndex.OffsiteBackupEvidence(a.Config.OffsiteTarget, site, progress.LatestBackup)
			if evidenceErr != nil {
				http.Error(w, "installation offsite recovery progress is unavailable", http.StatusServiceUnavailable)
				return
			}
			if restoredAt != nil {
				progress.LatestBackupOffsiteRestorePassed = true
				progress.OffsiteRestoreAt = restoredAt
				if lastRestore == nil || restoredAt.After(*lastRestore) {
					t := *restoredAt
					lastRestore = &t
				}
			}
		}
		if progress.LatestBackupRestorePassed {
			latestBackupRestorePassed++
		}
		if progress.LatestBackupOffsiteRestorePassed {
			latestBackupOffsiteRestorePassed++
		}
		if progress.EvidenceExpired {
			expiredEvidence++
		}
		recoverySites = append(recoverySites, progress)
	}
	rehearsedCount := 0
	offsiteVerified := latestBackupOffsiteRestorePassed > 0
	for _, site := range activeNames {
		if _, ok := passed[site]; ok {
			rehearsedCount++
		}
	}
	recoveryComplete := len(active) > 0 && latestBackupRestorePassed == len(active) && latestBackupOffsiteRestorePassed == len(active) && expiredEvidence == 0
	notificationStatus := operatorNotificationTestStatus{Detail: "notification test status is unavailable"}
	if a.Notifications != nil {
		notificationStatus, err = a.Notifications.testStatus(ctx, a.Config)
		if err != nil {
			http.Error(w, "installation notification progress is unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	writeJSON(w, http.StatusOK, installationProgressResponse{
		SiteCount:                                 len(active),
		RehearsedSiteCount:                        rehearsedCount,
		ApplicationTestedSiteCount:                applicationTested,
		LatestBackupRestorePassedSiteCount:        latestBackupRestorePassed,
		LatestBackupOffsiteRestorePassedSiteCount: latestBackupOffsiteRestorePassed,
		RecoveryEvidenceExpiredSiteCount:          expiredEvidence,
		RecoverySites:                             recoverySites,
		FirstWebsiteComplete:                      len(active) > 0,
		RecoveryVerificationComplete:              recoveryComplete,
		OffsiteRestoreVerified:                    offsiteVerified,
		LastVerifiedOffsiteRestore:                lastRestore,
		NotificationTestComplete:                  notificationStatus.Complete,
		LastNotificationTest:                      notificationStatus.TestedAt,
		NotificationTestDetail:                    notificationStatus.Detail,
		AdministratorMFAEnabled:                   a.Auth.Enabled && a.Auth.TOTPEnabled,
		CheckedAt:                                 time.Now().UTC(),
	})
}
