package stepanel

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"syscall"
)

type cpmovePlanRequest struct {
	UploadID         string `json:"upload_id"`
	User             string `json:"username"`
	RestoreDatabases bool   `json:"restore_databases"`
}

type cpmoveDestinationPlan struct {
	Status            string                   `json:"status"`
	TargetAccount     string                   `json:"target_account"`
	RestoreDatabases  bool                     `json:"restore_databases"`
	ArchiveBytes      int64                    `json:"archive_bytes"`
	ExpandedBytes     int64                    `json:"expanded_bytes"`
	DatabaseBytes     int64                    `json:"database_bytes"`
	RequiredFreeBytes uint64                   `json:"required_free_bytes"`
	Mappings          []MigrationDomainMapping `json:"domain_mappings"`
	Blockers          []string                 `json:"blockers"`
	Warnings          []string                 `json:"warnings"`
	RollbackPlan      []string                 `json:"rollback_plan"`
	PreviewToken      string                   `json:"preview_token,omitempty"`
}

// makeCPMoveDestinationPlan rebuilds the destination view using the
// caller's lifetime. The site inventory may wait on the control-plane DB and
// scan the managed-root directory, so HTTP cancellation and worker shutdown
// must be able to stop that work.
func (a *App) makeCPMoveDestinationPlan(ctx context.Context, upload cpmoveUpload, user string, restoreDB bool) (cpmoveDestinationPlan, error) {
	if err := ctx.Err(); err != nil {
		return cpmoveDestinationPlan{}, err
	}
	if user == "" || safeUser(user) != user {
		return cpmoveDestinationPlan{}, errors.New("invalid destination account")
	}
	p := cpmoveDestinationPlan{Status: "ready", TargetAccount: user, RestoreDatabases: restoreDB, ArchiveBytes: upload.Size, ExpandedBytes: upload.ExpandedBytes, DatabaseBytes: upload.DatabaseBytes,
		Mappings:     append([]MigrationDomainMapping(nil), upload.DomainMappings...),
		RollbackPlan: []string{"A pre-import safety backup is created by the restore workflow before replacing the target site.", "Filesystem and database recovery journals are retained for interrupted operations; inspect them before retrying after an interruption.", "DNS changes are not applied by this import. Keep the source DNS active until destination HTTPS and application checks pass."}}
	if restoreDB && !mysqlCompatible(a.Config) {
		p.Blockers = append(p.Blockers, "Destination database is not MySQL/MariaDB compatible with cPanel SQL restore.")
	}
	if err := a.checkCPMoveCapacity(upload.ExpandedBytes, upload.DatabaseBytes, restoreDB, upload.PathObjects); err != nil {
		p.Blockers = append(p.Blockers, "Capacity admission failed: "+err.Error())
	}
	if a.Accounts != nil {
		if owner, exists, err := a.Accounts.OwnerOfSiteWithError(user); err != nil {
			return p, fmt.Errorf("check destination ownership: %w", err)
		} else if exists && owner != user {
			p.Blockers = append(p.Blockers, fmt.Sprintf("Target site name %q is owned by account %q.", user, owner))
		}
	}
	if upload.DomainInventoryStatus != "complete" {
		p.Warnings = append(p.Warnings, "Source domain inventory is incomplete or unknown; verify domain and document-root mappings manually.")
	}
	if len(upload.DomainMappings) == 0 {
		p.Warnings = append(p.Warnings, "No source domain mappings were identified; destination routing must be configured and verified manually.")
	}
	// Mirror restoreCPMoveDomainSites: a domain already placed in this
	// account is reported and left untouched by the import, so it is not a
	// conflict. That keeps re-imports and durable-job retries admissible.
	existingPlacements := map[string]string{}
	var layoutDB *sql.DB
	if a.Jobs != nil {
		layoutDB = a.Jobs.db
	}
	needsDomainSiteNames := false
	for _, mapping := range p.Mappings {
		if mapping.Kind == "addon" || mapping.Kind == "subdomain" {
			needsDomainSiteNames = true
			break
		}
	}
	var inventory cpmoveSiteNameInventory
	if needsDomainSiteNames {
		var err error
		inventory, err = loadCPMoveSiteNameInventory(ctx, a.Config.WebRoot, layoutDB)
		if err != nil {
			return p, fmt.Errorf("verify destination site inventory: %w", err)
		}
		for _, placement := range inventory.placements {
			if placement.Account == user {
				existingPlacements[strings.ToLower(placement.Directory)] = placement.Site
			}
		}
	}
	plannedSites := map[string]bool{}
	destinationSites := make([]string, len(p.Mappings))
	for i := range p.Mappings {
		if err := ctx.Err(); err != nil {
			return p, fmt.Errorf("plan destination sites: %w", err)
		}
		m := &p.Mappings[i]
		destinationSites[i] = user
		if m.Kind == "main" || m.Kind == "parked" {
			m.Destination = "account " + user + " / public_html"
			continue
		}
		if m.Kind != "addon" && m.Kind != "subdomain" {
			destinationSites[i] = ""
			continue
		}
		if site, found := existingPlacements[strings.ToLower(m.SourceDomain)]; found {
			destinationSites[i] = site
			m.Destination = "site " + site + " (account " + user + ")"
			m.Status = "warning"
			m.Details = "Already served by existing site " + site + " in this account; the import leaves it unchanged."
			p.Warnings = append(p.Warnings, fmt.Sprintf("%s is already served by site %s and will not be overwritten.", m.SourceDomain, site))
			continue
		}
		name, err := siteNameForDomainChecked(m.SourceDomain, func(candidate string) (bool, error) {
			if plannedSites[candidate] {
				return true, nil
			}
			return inventory.taken(candidate, user)
		})
		if err != nil {
			destinationSites[i] = ""
			m.Status = "blocked"
			m.Details = err.Error()
			p.Blockers = append(p.Blockers, m.SourceDomain+": "+err.Error())
			continue
		}
		plannedSites[name] = true
		destinationSites[i] = name
		m.Destination = "site " + name + " (account " + user + ")"
		if m.Status == "planned" {
			m.Details = "Destination site name checked against current site placements and filesystem; DNS and route activation remain separate."
		}
	}
	if a.Routes != nil {
		routes := a.Routes.list()
		sort.Slice(routes, func(i, j int) bool { return routes[i].Name < routes[j].Name })
		// Index once by folded domain; each bucket keeps route-name order so
		// conflict messages, including several owners of one domain, stay
		// deterministic.
		routesByDomain := make(map[string][]RouteDesired, len(routes))
		for _, route := range routes {
			key := cpmoveDomainKey(route.Domain)
			routesByDomain[key] = append(routesByDomain[key], route)
		}
		for i, m := range p.Mappings {
			if err := ctx.Err(); err != nil {
				return p, fmt.Errorf("check existing routes: %w", err)
			}
			destinationSite := destinationSites[i]
			if destinationSite == "" {
				continue
			}
			for _, route := range routesByDomain[cpmoveDomainKey(m.SourceDomain)] {
				if strings.EqualFold(route.Domain, m.SourceDomain) && route.Site != destinationSite {
					p.Blockers = append(p.Blockers, fmt.Sprintf("Domain %s is already routed to site %s (planned destination %s).", m.SourceDomain, route.Site, destinationSite))
				}
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return p, fmt.Errorf("plan import: %w", err)
	}
	if len(p.Blockers) > 0 {
		p.Status = "blocked"
	}
	if required, _, err := cpmoveRequiredFreeBytes(a.Config, upload.Size, upload.ExpandedBytes, upload.PathObjects); err == nil {
		p.RequiredFreeBytes = required
	}
	return p, nil
}

// cpmovePlanDigest is a canonical hash of what an approved destination plan
// will do: the target account, the database choice, and where each source
// domain lands. The import stores it in the durable job, and the worker
// rebuilds the plan immediately before mutating and refuses to run when the
// digest differs, so a mapping cannot change between approval and execution
// without a fresh review.
//
// Mapping status is deliberately excluded: a domain this job already created
// on an earlier attempt turns from "planned" into "already served by the same
// site", which is the same destination and must stay admissible on retry.
func cpmovePlanDigest(plan cpmoveDestinationPlan) string {
	type mapping struct {
		Domain      string `json:"domain"`
		Kind        string `json:"kind"`
		Destination string `json:"destination"`
	}
	mappings := make([]mapping, 0, len(plan.Mappings))
	for _, m := range plan.Mappings {
		mappings = append(mappings, mapping{Domain: strings.ToLower(m.SourceDomain), Kind: m.Kind, Destination: m.Destination})
	}
	sort.Slice(mappings, func(i, j int) bool {
		if mappings[i].Domain != mappings[j].Domain {
			return mappings[i].Domain < mappings[j].Domain
		}
		return mappings[i].Kind < mappings[j].Kind
	})
	canonical, err := json.Marshal(struct {
		Version          int       `json:"v"`
		TargetAccount    string    `json:"target_account"`
		RestoreDatabases bool      `json:"restore_databases"`
		Mappings         []mapping `json:"mappings"`
	}{1, plan.TargetAccount, plan.RestoreDatabases, mappings})
	if err != nil {
		// Marshalling plain strings and bools cannot fail.
		panic(err)
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

// revalidateApprovedCPMovePlan rebuilds the destination plan and requires it
// to be unblocked and identical to the one approved for this job. A changed
// plan needs a fresh operator review, so it is never retried.
func (a *App) revalidateApprovedCPMovePlan(ctx context.Context, upload cpmoveUpload, request durableCPMoveRequest) error {
	plan, err := a.makeCPMoveDestinationPlan(ctx, upload, request.User, request.RestoreDBs)
	if err != nil {
		return fmt.Errorf("revalidate cpmove destination: %w", err)
	}
	if plan.Status == "blocked" {
		return errors.New("cpmove destination has a conflict or insufficient capacity; rebuild the migration plan")
	}
	if request.PlanDigest == "" || cpmovePlanDigest(plan) != request.PlanDigest {
		return doNotRetry(errors.New("cpmove destination plan changed after it was approved; build and review the migration plan again"))
	}
	return nil
}

func cpmovePlanPreviewState(upload cpmoveUpload, plan cpmoveDestinationPlan) map[string]any {
	plan.PreviewToken = ""
	return map[string]any{"upload_id": upload.ID, "sha256": upload.SHA256, "size": upload.Size, "destination_plan": plan}
}

// cpmoveUploadHasCurrentInspectionEvidence validates the persisted inspection
// against the archive bytes and identity without relying on lifecycle state.
// Reconciliation uses it to recover a completed job whose metadata promotion
// was interrupted.
func cpmoveUploadHasCurrentInspectionEvidence(upload cpmoveUpload) bool {
	if upload.Inspection == nil {
		return false
	}
	info, err := os.Stat(upload.Path)
	return err == nil && info.Mode().IsRegular() && info.Size() == upload.Size && upload.FileModTimeUnixNano == info.ModTime().UnixNano()
}

func cpmoveUploadHasCurrentInspection(upload cpmoveUpload) bool {
	return upload.InspectionState == "ready" && cpmoveUploadHasCurrentInspectionEvidence(upload)
}

func (a *App) cpmovePlan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	if !a.Auth.CSRF(r) {
		http.Error(w, "invalid CSRF token", 403)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var request cpmovePlanRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, "invalid migration plan request", 400)
		return
	}
	actor := a.Auth.UsernameForRequest(r)
	upload, err := readCPMoveUpload(a.Config.ImportRoot, strings.TrimSpace(request.UploadID))
	if err != nil || upload.Owner != actor {
		http.Error(w, "upload is missing, expired, or belongs to another operator", 404)
		return
	}
	if request.User == "" || safeUser(request.User) != request.User {
		http.Error(w, "enter a valid destination account name", http.StatusUnprocessableEntity)
		return
	}
	if upload.InspectionState == "failed" {
		http.Error(w, "archive failed inspection and cannot be imported", http.StatusUnprocessableEntity)
		return
	}
	if upload.InspectionState == "pending" && upload.InspectionJobID != "" {
		if _, active, jobErr := activeCPMoveInspectionJob(a.Jobs, upload.InspectionJobID); jobErr != nil {
			http.Error(w, "archive inspection status is unavailable", http.StatusServiceUnavailable)
			return
		} else if active {
			writeCPMoveInspectionAccepted(w, upload.ID, upload.InspectionJobID)
			return
		}
	}
	if !cpmoveUploadHasCurrentInspection(upload) {
		lock, lockErr := acquireCPMoveUploadLock(a.Config.ImportRoot, upload.ID, true)
		if lockErr != nil {
			if errors.Is(lockErr, syscall.EWOULDBLOCK) || errors.Is(lockErr, syscall.EAGAIN) {
				if latest, readErr := readCPMoveUpload(a.Config.ImportRoot, upload.ID); readErr == nil && latest.Owner == actor {
					if cpmoveUploadHasCurrentInspection(latest) {
						a.writeCPMoveDestinationPlan(r.Context(), w, latest, request)
						return
					}
					if latest.InspectionState == "pending" && latest.InspectionJobID != "" {
						if _, active, jobErr := activeCPMoveInspectionJob(a.Jobs, latest.InspectionJobID); jobErr == nil && active {
							writeCPMoveInspectionAccepted(w, latest.ID, latest.InspectionJobID)
							return
						}
					}
				}
				w.Header().Set("Retry-After", "1")
				http.Error(w, "archive inspection is being scheduled; retry shortly", http.StatusConflict)
				return
			}
			http.Error(w, "archive inspection is unavailable", http.StatusServiceUnavailable)
			return
		}
		latest, readErr := readCPMoveUpload(a.Config.ImportRoot, upload.ID)
		if readErr != nil || latest.Owner != actor {
			_ = lock.Close()
			http.Error(w, "upload is missing, expired, or belongs to another operator", http.StatusNotFound)
			return
		}
		if latest.InspectionState == "failed" {
			_ = lock.Close()
			http.Error(w, latest.InspectionError, http.StatusUnprocessableEntity)
			return
		}
		if cpmoveUploadHasCurrentInspection(latest) {
			closeErr := lock.Close()
			if closeErr != nil {
				http.Error(w, "could not release archive verification lock", http.StatusServiceUnavailable)
				return
			}
			// Inspection may finish between the first metadata read and this
			// locked reread. Return the real plan rather than a pending
			// response with an empty inspection job ID.
			a.writeCPMoveDestinationPlan(r.Context(), w, latest, request)
			return
		}
		job, queueErr := a.ensureCPMoveInspectionJobLocked(&latest)
		if queueErr == nil && job.ID == "" && cpmoveUploadHasCurrentInspection(latest) {
			closeErr := lock.Close()
			if closeErr != nil {
				http.Error(w, "could not release archive verification lock", http.StatusServiceUnavailable)
				return
			}
			a.writeCPMoveDestinationPlan(r.Context(), w, latest, request)
			return
		}
		closeErr := lock.Close()
		if queueErr != nil || closeErr != nil || job.ID == "" {
			http.Error(w, "could not queue archive verification", http.StatusServiceUnavailable)
			return
		}
		writeCPMoveInspectionAccepted(w, latest.ID, job.ID)
		return
	}
	a.writeCPMoveDestinationPlan(r.Context(), w, upload, request)
}

func (a *App) writeCPMoveDestinationPlan(ctx context.Context, w http.ResponseWriter, upload cpmoveUpload, request cpmovePlanRequest) {
	if !cpmoveUploadHasCurrentInspection(upload) {
		w.Header().Set("Retry-After", "1")
		http.Error(w, "archive inspection is no longer current; verify the archive again", http.StatusConflict)
		return
	}
	plan, err := a.makeCPMoveDestinationPlan(ctx, upload, request.User, request.RestoreDatabases)
	if err != nil {
		http.Error(w, "could not validate destination plan", http.StatusServiceUnavailable)
		return
	}
	if plan.Status != "blocked" {
		before := cpmovePlanPreviewState(upload, plan)
		proposed := map[string]any{"user": request.User, "restore_databases": request.RestoreDatabases}
		preview, err := a.makeChangePreview("cpmove.import:"+upload.ID, before, proposed, []string{"Extract up to the inspected expanded-size and entry limits.", "Replace or create the target site and optionally restore the listed SQL databases.", "No DNS change is made; TLS and live HTTP validation remain cutover steps."}, plan.RollbackPlan)
		if err != nil {
			http.Error(w, "could not sign migration plan", 500)
			return
		}
		plan.PreviewToken = preview.PreviewToken
	}
	writeJSON(w, 200, plan)
}

// cpmoveDomainKey folds a domain for indexing. Upper- then lower-casing maps
// every rune that strings.EqualFold treats as equal to one key, so the index
// never misses a match the previous linear EqualFold scan found.
func cpmoveDomainKey(domain string) string {
	return strings.ToLower(strings.ToUpper(domain))
}
