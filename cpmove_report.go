package stepanel

// cPanel migration report: the import result and migration evidence model,
// the inspection report builders (mailboxes, domain mappings, database
// versions, DNS), the component and evidence builders, and cron schedule
// parsing for the cron inventory.

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/domainname"
)

type ImportResult struct {
	User              string   `json:"user"`
	Home              string   `json:"home"`
	FilesRestored     bool     `json:"files_restored"`
	DatabasesRestored []string `json:"databases_restored"`
	DatabaseErrors    []string `json:"database_errors,omitempty"`
	MailStaged        bool     `json:"mail_staged"`
	MailboxesStaged   []string `json:"mailboxes_staged,omitempty"`
	MailErrors        []string `json:"mail_errors,omitempty"`
	StagedAt          string   `json:"staged_at"`
	// Account and the domain fields describe a restore into a hosting
	// account (ADR-0007): the main domain is served from public_html, addon
	// and subdomains become their own sites beside it, and parked domains
	// are aliases of the main site waiting for a route.
	Account                  string                       `json:"account,omitempty"`
	MainDomain               string                       `json:"main_domain,omitempty"`
	ParkedDomains            []string                     `json:"parked_domains,omitempty"`
	Domains                  []ImportedDomain             `json:"domains,omitempty"`
	DomainsUnchanged         []ImportedDomain             `json:"domains_unchanged,omitempty"`
	DomainErrors             []string                     `json:"domain_errors,omitempty"`
	Evidence                 []MigrationEvidence          `json:"migration_evidence,omitempty"`
	Components               []MigrationComponent         `json:"components,omitempty"`
	Compatibility            []MigrationCheck             `json:"compatibility,omitempty"`
	PostMigrationChecks      []MigrationCheck             `json:"post_migration_checks,omitempty"`
	DatabaseVersions         []MigrationDatabaseVersion   `json:"database_versions,omitempty"`
	DomainMappings           []MigrationDomainMapping     `json:"domain_mappings,omitempty"`
	MailboxValidation        []MigrationMailboxValidation `json:"mailbox_validation,omitempty"`
	DNSCutoverChecklist      []MigrationChecklistItem     `json:"dns_cutover_checklist,omitempty"`
	DNSComparisons           []MigrationDNSComparison     `json:"dns_comparisons,omitempty"`
	TLSCertificates          []MigrationTLSCertificate    `json:"tls_certificates,omitempty"`
	RollbackCheckpoints      []MigrationCheckpoint        `json:"rollback_checkpoints,omitempty"`
	RecoveryTransactionID    string                       `json:"recovery_transaction_id,omitempty"`
	Rehearsal                *MigrationRehearsal          `json:"application_rehearsal,omitempty"`
	ReportCreatedAt          time.Time                    `json:"report_created_at,omitempty"`
	SourceArchive            string                       `json:"source_archive,omitempty"`
	ArchiveSHA256            string                       `json:"archive_sha256,omitempty"`
	ArchiveBytes             int64                        `json:"archive_bytes,omitempty"`
	ExpandedBytes            int64                        `json:"expanded_bytes,omitempty"`
	StartedAt                time.Time                    `json:"started_at,omitempty"`
	FinishedAt               time.Time                    `json:"finished_at,omitempty"`
	DatabaseRestoreRequested bool                         `json:"database_restore_requested"`
	OmittedComponentCount    int                          `json:"omitted_component_count,omitempty"`
	DatabasesRestoredTotal   int                          `json:"databases_restored_total,omitempty"`
	DatabaseErrorCount       int                          `json:"database_error_count,omitempty"`
	MailboxesStagedTotal     int                          `json:"mailboxes_staged_total,omitempty"`
	MailErrorCount           int                          `json:"mail_error_count,omitempty"`
	DomainsImportedTotal     int                          `json:"domains_imported_total,omitempty"`
	DomainErrorCount         int                          `json:"domain_error_count,omitempty"`
}

// MigrationDisposition is the final operator-facing outcome for one source
// component. Planned actions are represented separately in preview responses.
type MigrationDisposition string

const (
	MigrationImported    MigrationDisposition = "imported"
	MigrationTransformed MigrationDisposition = "transformed"
	MigrationStaged      MigrationDisposition = "staged"
	MigrationSkipped     MigrationDisposition = "skipped"
	// MigrationUnchanged is a component the destination already provides
	// (for example a domain already served in the account on re-import);
	// the import deliberately left it as it was.
	MigrationUnchanged   MigrationDisposition = "unchanged"
	MigrationUnsupported MigrationDisposition = "unsupported"
	MigrationFailed      MigrationDisposition = "failed"
)

type MigrationComponent struct {
	Category    string               `json:"category"`
	Source      string               `json:"source"`
	Target      string               `json:"target,omitempty"`
	Disposition MigrationDisposition `json:"disposition"`
	Details     string               `json:"details,omitempty"`
}

type MigrationPreviewComponent struct {
	Category           string               `json:"category"`
	Source             string               `json:"source"`
	PlannedDisposition MigrationDisposition `json:"planned_disposition"`
	Details            string               `json:"details,omitempty"`
}

type MigrationDatabaseVersion struct {
	Database           string `json:"database"`
	SourceVersion      string `json:"source_version,omitempty"`
	SourceFamily       string `json:"source_family,omitempty"`
	DestinationVersion string `json:"destination_version,omitempty"`
	Status             string `json:"status"` // passed, warning, unknown
	Details            string `json:"details"`
}

type MigrationDomainMapping struct {
	SourceDomain       string `json:"source_domain"`
	Kind               string `json:"kind"`
	SourceDocumentRoot string `json:"source_document_root,omitempty"`
	Destination        string `json:"destination"`
	Status             string `json:"status"` // planned, warning, unknown, imported, unchanged
	Details            string `json:"details"`
}

type MigrationMailboxValidation struct {
	Address       string `json:"address"`
	Status        string `json:"status"` // valid, warning
	MaildirLayout string `json:"maildir_layout"`
	MessageFiles  int    `json:"message_files"`
	Bytes         int64  `json:"bytes"`
	Details       string `json:"details"`
}

type MigrationChecklistItem struct {
	Step   string `json:"step"`
	Status string `json:"status"` // required, unknown, pending
	Detail string `json:"detail"`
}

type MigrationDNSComparison struct {
	Zone              string `json:"zone"`
	SourceStatus      string `json:"source_status"`
	DestinationStatus string `json:"destination_status"`
	Details           string `json:"details"`
}

// MigrationTLSCertificate contains public certificate metadata only. PEM
// contents and private keys are never included in migration evidence.
type MigrationTLSCertificate struct {
	Domains           []string  `json:"domains,omitempty"`
	FingerprintSHA256 string    `json:"fingerprint_sha256,omitempty"`
	NotAfter          time.Time `json:"not_after,omitempty"`
	Status            string    `json:"status"` // valid, expired, invalid
	DestinationStatus string    `json:"destination_status"`
	Details           string    `json:"details"`
}

type MigrationCheckpoint struct {
	Name      string    `json:"name"`
	Status    string    `json:"status"` // available, completed, committed, not_needed, not_reached, rolled_back, recovery_required, skipped, failed
	At        time.Time `json:"at"`
	JournalID string    `json:"journal_id,omitempty"`
	Details   string    `json:"details"`
}

func setMigrationCheckpoint(result *ImportResult, name, status, journalID, details string) {
	if result == nil {
		return
	}
	now := time.Now().UTC()
	for i := range result.RollbackCheckpoints {
		if result.RollbackCheckpoints[i].Name == name {
			result.RollbackCheckpoints[i] = MigrationCheckpoint{Name: name, Status: status, At: now, JournalID: journalID, Details: details}
			return
		}
	}
	if len(result.RollbackCheckpoints) < 16 {
		result.RollbackCheckpoints = append(result.RollbackCheckpoints, MigrationCheckpoint{Name: name, Status: status, At: now, JournalID: journalID, Details: details})
	}
}

func hasMigrationCheckpoint(result ImportResult, name string) bool {
	for _, checkpoint := range result.RollbackCheckpoints {
		if checkpoint.Name == name {
			return true
		}
	}
	return false
}

type MigrationCheck struct {
	Name    string `json:"name"`
	Status  string `json:"status"` // passed, warning, blocked, unknown
	Details string `json:"details"`
}

type MigrationRehearsal struct {
	Status      string    `json:"status"` // passed, unsupported, skipped, failed
	CompletedAt time.Time `json:"completed_at,omitempty"`
	DurationMS  int64     `json:"duration_ms,omitempty"`
	Checks      []string  `json:"checks,omitempty"`
	Details     string    `json:"details,omitempty"`
}

// MigrationEvidence preserves the category-oriented report for API clients.
// Components is the authoritative item-by-item disposition inventory.
type MigrationEvidence struct {
	Category         string               `json:"category"`
	Status           string               `json:"status"` // completed, partial, not_selected, not_inspected
	Disposition      MigrationDisposition `json:"disposition,omitempty"`
	SourceItems      []string             `json:"source_items,omitempty"`
	ImportedItems    []string             `json:"imported_items,omitempty"`
	SkippedItems     []string             `json:"skipped_items,omitempty"`
	OmittedItemCount int                  `json:"omitted_item_count,omitempty"`
	Details          string               `json:"details,omitempty"`
}

const maxMigrationEvidenceItems = 500

func boundMigrationStrings(values []string) ([]string, int) {
	if len(values) <= maxMigrationEvidenceItems {
		return values, 0
	}
	return values[:maxMigrationEvidenceItems], len(values) - maxMigrationEvidenceItems
}

func boundImportedDomains(values []ImportedDomain) ([]ImportedDomain, int) {
	if len(values) <= maxMigrationEvidenceItems {
		return values, 0
	}
	return values[:maxMigrationEvidenceItems], len(values) - maxMigrationEvidenceItems
}

// ImportedDomain is an addon or subdomain restored as its own site.
type ImportedDomain struct {
	Domain       string `json:"domain"`
	Site         string `json:"site"`
	Kind         string `json:"kind"`
	DocumentRoot string `json:"document_root"`
}

type mailboxInventory struct {
	address  string
	valid    bool
	folders  map[string]bool
	messages int
	bytes    int64
}

func buildCPMoveMailboxValidation(inventory map[string]*mailboxInventory) []MigrationMailboxValidation {
	result := make([]MigrationMailboxValidation, 0, len(inventory))
	for address, item := range inventory {
		layout := "complete"
		status := "valid"
		details := "Mailbox path and Maildir folders are present in the archive. Data will be staged; identities, passwords, aliases, and delivery are not activated."
		if !item.valid {
			status, layout = "warning", "invalid-address"
			details = "Archive path does not form a valid mailbox local-part and domain; do not create a destination mailbox from this entry without operator review."
		} else if !item.folders["cur"] || !item.folders["new"] || !item.folders["tmp"] {
			status, layout = "warning", "incomplete"
			details = "One or more Maildir folders (cur, new, tmp) were not found. Mailbox staging may be incomplete; validate with a real mail client after provisioning."
		}
		result = append(result, MigrationMailboxValidation{Address: address, Status: status, MaildirLayout: layout, MessageFiles: item.messages, Bytes: item.bytes, Details: details})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Address < result[j].Address })
	return result
}

func buildCPMoveDomainMappings(user string, userdata map[string][]byte, incomplete bool) ([]MigrationDomainMapping, string, string) {
	mainData, ok := userdata["main"]
	if !ok {
		if incomplete {
			return nil, "warning", "Domain metadata exceeded inspection limits; domain mapping is incomplete."
		}
		return nil, "unknown", "No userdata/main domain inventory was found; inspect source domains and document roots manually."
	}
	main, err := parseCPMoveUserdataMain(mainData)
	if err != nil {
		return nil, "warning", "Domain metadata could not be parsed safely: " + err.Error()
	}
	status, details := "complete", "Domain names and planned account placements were read from cPanel userdata. Site-name collisions are resolved during import; DNS and route activation are separate."
	if incomplete {
		status, details = "warning", "Domain metadata was partially omitted by inspection limits; review this mapping against the source control panel."
	}
	var mappings []MigrationDomainMapping
	add := func(domain, kind, metadataName, destination string) {
		domain = strings.ToLower(strings.TrimSpace(domain))
		if domain == "" || domainname.Validate(domain) != nil {
			return
		}
		sourceRoot := ""
		mappingStatus := "planned"
		mappingDetails := "Target location is provisional until destination ownership and site-name collision checks run."
		if metadataName != "" {
			if data, found := userdata[metadataName]; found {
				root, rootErr := parseCPMoveDocumentRoot(data, user, metadataName)
				if rootErr != nil {
					mappingStatus, mappingDetails = "warning", "Source document-root metadata is invalid: "+rootErr.Error()
				} else if root != "" {
					sourceRoot = root
				} else {
					mappingStatus, mappingDetails = "warning", "Source document root is not declared; verify where this domain's content resides before import."
				}
			} else if kind == "addon" || kind == "subdomain" {
				mappingStatus, mappingDetails = "warning", "Domain has no per-domain userdata document-root record."
			}
		}
		mappings = append(mappings, MigrationDomainMapping{SourceDomain: domain, Kind: kind, SourceDocumentRoot: sourceRoot, Destination: destination, Status: mappingStatus, Details: mappingDetails})
	}
	if main.MainDomain != "" {
		add(main.MainDomain, "main", main.MainDomain, "account "+user+" / public_html (main site)")
	}
	parked := append([]string(nil), main.Parked...)
	sort.Strings(parked)
	for _, domain := range parked {
		add(domain, "parked", "", "main site "+user+" / public_html (parked-domain alias)")
	}
	addons := make([]string, 0, len(main.Addons))
	for domain := range main.Addons {
		addons = append(addons, domain)
	}
	sort.Strings(addons)
	aliases := map[string]bool{}
	for _, domain := range addons {
		alias := main.Addons[domain]
		aliases[alias] = true
		metadataName := alias
		if metadataName == "" {
			metadataName = domain
		}
		add(domain, "addon", metadataName, "account "+user+" / "+domain+" (separate site; final site name assigned during import)")
	}
	subdomains := append([]string(nil), main.Subdomains...)
	sort.Strings(subdomains)
	for _, domain := range subdomains {
		if aliases[domain] {
			continue
		}
		add(domain, "subdomain", domain, "account "+user+" / "+domain+" (separate site; final site name assigned during import)")
	}
	if main.MainDomain == "" {
		status, details = "warning", "userdata/main exists but does not declare a valid main_domain; validate the account's primary domain manually."
	}
	sort.Slice(mappings, func(i, j int) bool { return mappings[i].SourceDomain < mappings[j].SourceDomain })
	if len(mappings) > maxCPMoveDomains {
		mappings = mappings[:maxCPMoveDomains]
		status, details = "warning", "Domain mapping list exceeded the supported preview limit; inspect the complete source inventory before importing."
	}
	return mappings, status, details
}

func assessCPMoveDatabaseVersions(cfg Config, info CPMoveInfo) []MigrationDatabaseVersion {
	versions := append([]MigrationDatabaseVersion(nil), info.DatabaseVersions...)
	byName := make(map[string]bool, len(versions))
	for i := range versions {
		byName[versions[i].Database] = true
	}
	for _, database := range info.Databases {
		if !byName[database] {
			versions = append(versions, MigrationDatabaseVersion{Database: database, Status: "unknown", Details: "No server-version comment was found in the SQL dump header."})
		}
	}
	destinationFamily := strings.ToLower(cfg.DBEngine)
	if destinationFamily == "mysql" || destinationFamily == "mariadb" {
		if destinationFamily == "mysql" {
			destinationFamily = "mysql"
		} else {
			destinationFamily = "mariadb"
		}
	}
	for i := range versions {
		versions[i].DestinationVersion = cfg.DBVersion
		if versions[i].SourceVersion == "" || cfg.DBVersion == "" || destinationFamily == "" {
			versions[i].Status = "unknown"
			versions[i].Details = "Source dump version or configured destination database version is unavailable; verify the live server versions and SQL features before cutover."
			continue
		}
		sourceFamily := strings.ToLower(versions[i].SourceFamily)
		if sourceFamily == "mariadb" && destinationFamily != "mariadb" || sourceFamily == "mysql" && destinationFamily != "mysql" {
			versions[i].Status = "warning"
			versions[i].Details = fmt.Sprintf("Source dump identifies %s %s while the destination is configured as %s %s. Import may work, but cross-family compatibility is not inferred; rehearse the import and validate collations, routines, and SQL mode.", versions[i].SourceFamily, versions[i].SourceVersion, cfg.DBEngine, cfg.DBVersion)
			continue
		}
		sourceMajor := strings.Split(versions[i].SourceVersion, ".")[0]
		destinationMajor := strings.Split(cfg.DBVersion, ".")[0]
		if sourceMajor != destinationMajor {
			versions[i].Status = "warning"
			versions[i].Details = fmt.Sprintf("Source %s %s and destination %s %s have different major versions; rehearse SQL import and validate collations, routines, and SQL mode.", versions[i].SourceFamily, versions[i].SourceVersion, cfg.DBEngine, cfg.DBVersion)
		} else {
			versions[i].Status = "passed"
			versions[i].Details = fmt.Sprintf("Source dump and destination are configured for the %s %s major line. This does not replace schema, collation, SQL-mode, and application restore tests.", cfg.DBEngine, cfg.DBVersion)
		}
	}
	sort.Slice(versions, func(i, j int) bool { return versions[i].Database < versions[j].Database })
	return versions
}

func cpmoveDNSCutoverChecklist(info CPMoveInfo) []MigrationChecklistItem {
	zoneDetail := "No zone file was detected in the archive; export the authoritative provider zone directly."
	if len(info.DNSZones) > 0 || info.DNSZoneOmitted > 0 {
		zoneDetail = "Zone filenames were detected, but records were not imported. Compare the live authoritative zone and archive records before changing DNS."
	}
	return []MigrationChecklistItem{
		{Step: "Domain records", Status: "required", Detail: zoneDetail + " Review A, AAAA, CNAME, redirects, and destination routes."},
		{Step: "Mail routing", Status: "required", Detail: "Validate MX, SPF, DKIM, DMARC, mailboxes, aliases, and forwarders with the destination mail operator; mail is staged, not activated."},
		{Step: "TTL and propagation", Status: "required", Detail: "Record current TTLs, lower them at least one TTL period before cutover, and monitor authoritative answers and resolver propagation."},
		{Step: "TLS and application", Status: "required", Detail: "Issue/validate destination TLS and test the site over HTTPS before publishing production A/AAAA changes."},
		{Step: "Rollback", Status: "required", Detail: "Save current DNS values and retain the source host until application, database, and mail acceptance is complete."},
	}
}

func cpmoveDNSComparisons(info CPMoveInfo) []MigrationDNSComparison {
	comparisons := make([]MigrationDNSComparison, 0, max(1, len(info.DNSZones)))
	for _, zone := range info.DNSZones {
		comparisons = append(comparisons, MigrationDNSComparison{
			Zone: zone, SourceStatus: "archive_zone_found", DestinationStatus: "not_compared",
			Details: "This archive includes a zone file, but records have not been compared with authoritative destination DNS. No DNS records were changed; compare provider records and TTLs before cutover.",
		})
	}
	if len(comparisons) == 0 {
		comparisons = append(comparisons, MigrationDNSComparison{
			Zone: "—", SourceStatus: "not_found", DestinationStatus: "not_compared",
			Details: "No source zone file was found. Export the authoritative source zone and compare its records with the destination before cutover.",
		})
	}
	if info.DNSZoneOmitted > 0 {
		comparisons = append(comparisons, MigrationDNSComparison{Zone: fmt.Sprintf("%d additional zones", info.DNSZoneOmitted), SourceStatus: "omitted_by_limit", DestinationStatus: "not_compared", Details: "Additional zone filenames were omitted by the bounded inspection report."})
	}
	return comparisons
}

func buildMigrationComponents(info CPMoveInfo, result ImportResult, databasesSelected bool, operationErr error) ([]MigrationComponent, int) {
	components := make([]MigrationComponent, 0, len(info.Databases)+len(info.Mailboxes)+len(info.DNSZones)+len(info.CronSchedules)+4)
	counts := map[string]int{}
	omitted := map[string]map[MigrationDisposition]int{}
	add := func(category, source, target string, disposition MigrationDisposition, details string) {
		if counts[category] >= maxMigrationEvidenceItems {
			if omitted[category] == nil {
				omitted[category] = map[MigrationDisposition]int{}
			}
			omitted[category][disposition]++
			return
		}
		counts[category]++
		components = append(components, MigrationComponent{Category: category, Source: source, Target: target, Disposition: disposition, Details: details})
	}
	failed := operationErr != nil
	accountTarget := result.Account
	if accountTarget == "" {
		accountTarget = result.User
	}
	accountDisposition := MigrationTransformed
	accountDetails := "Source account mapped to the selected destination account."
	if failed {
		accountDisposition, accountDetails = MigrationFailed, "Import did not complete; inspect job diagnostics and recovery state."
	}
	add("account", info.User, accountTarget, accountDisposition, accountDetails)
	if info.HasHome {
		disposition, target, details := MigrationImported, "main site document root", "Website files were activated through the site staging workflow."
		if failed {
			disposition, target, details = MigrationFailed, "", "The import did not complete; inspect job diagnostics and recovery state."
		} else if !result.FilesRestored {
			disposition, target, details = MigrationSkipped, "", "No public_html document root was present."
		}
		add("website_files", "cPanel home directory", target, disposition, details)
	}
	restoredDatabaseNames := make(map[string]struct{}, len(result.DatabasesRestored))
	for _, name := range result.DatabasesRestored {
		restoredDatabaseNames[name] = struct{}{}
	}
	for _, source := range info.Databases {
		switch {
		case !databasesSelected:
			add("databases", source, "", MigrationSkipped, "Database restoration was not selected.")
		case failed:
			add("databases", source, "", MigrationFailed, "The database restore operation did not complete; inspect the durable job and recovery state.")
		default:
			target := ""
			if _, ok := restoredDatabaseNames[source]; ok {
				target = source
			} else if _, ok := restoredDatabaseNames[result.User+"_"+source]; ok {
				target = result.User + "_" + source
			}
			if target == "" {
				disposition, details := MigrationFailed, "No successful destination database was recorded."
				if failed {
					details = "Database import did not complete; consult job diagnostics and recovery state."
				}
				add("databases", source, "", disposition, details)
			} else {
				add("databases", source, target, MigrationTransformed, "Imported under a destination-managed database identity.")
			}
		}
	}
	for _, source := range info.Mailboxes {
		if failed {
			add("mailboxes", source, "", MigrationFailed, "The import did not complete; inspect the durable job and recovery state.")
		} else if slices.Contains(result.MailboxesStaged, source) || result.MailStaged && len(result.MailErrors) == 0 && result.MailErrorCount == 0 {
			add("mailboxes", source, source, MigrationStaged, "Mailbox data was staged privately; delivery and credentials require separate setup.")
		} else if len(result.MailErrors) > 0 || result.MailErrorCount > 0 {
			add("mailboxes", source, "", MigrationFailed, "Mailbox staging did not complete cleanly; review the sanitized job diagnostics and retry after correcting the staging issue.")
		} else {
			add("mailboxes", source, "", MigrationSkipped, "Mailbox data was not staged on this destination.")
		}
	}
	for _, evidence := range result.Evidence {
		if evidence.Category != "domains" {
			continue
		}
		for _, source := range evidence.SourceItems {
			if source == "" {
				continue
			}
			found := false
			if source == result.MainDomain && source != "" {
				disposition, details := MigrationTransformed, "Main domain content was placed in the destination account; DNS and route cutover are separate."
				if failed {
					disposition, details = MigrationFailed, "Domain import did not complete; inspect job diagnostics."
				}
				add("domains", source, result.User, disposition, details)
				found = true
			}
			for _, parked := range result.ParkedDomains {
				if source == parked {
					disposition, details := MigrationTransformed, "Parked-domain mapping was recorded; DNS and route activation remain separate."
					if failed {
						disposition, details = MigrationFailed, "Domain import did not complete; inspect job diagnostics."
					}
					add("domains", source, result.User+" (route pending)", disposition, details)
					found = true
					break
				}
			}
			for _, domain := range result.DomainsUnchanged {
				if !found && domain.Domain == source {
					add("domains", source, domain.Site, MigrationUnchanged, "Domain was already served by this site in the destination account; the import left it unchanged.")
					found = true
				}
			}
			for _, domain := range result.Domains {
				if found {
					break
				}
				if domain.Domain == source {
					disposition, details := MigrationTransformed, "Domain content was placed in its own destination site; route and DNS cutover are separate."
					if failed {
						disposition, details = MigrationFailed, "Domain import did not complete; inspect job diagnostics."
					}
					add("domains", source, domain.Site, disposition, details)
					found = true
					break
				}
			}
			if !found {
				disposition, details := MigrationSkipped, "Domain is not activated by this import workflow."
				for _, skipped := range evidence.SkippedItems {
					if strings.HasPrefix(skipped, source+":") {
						details = strings.TrimSpace(strings.TrimPrefix(skipped, source+":"))
						break
					}
				}
				if failed {
					disposition, details = MigrationFailed, "Domain import did not complete; inspect job diagnostics."
				}
				add("domains", source, "", disposition, details)
			}
		}
		break
	}
	for _, domain := range result.Domains {
		add("domains", domain.Domain, domain.Site, MigrationTransformed, "Domain files were placed into a separate destination site; DNS and route cutover remain separate.")
	}
	for _, zone := range info.DNSZones {
		add("dns", zone, "", MigrationUnsupported, "DNS records are not imported; review and apply them at the authoritative DNS provider.")
	}
	for _, schedule := range info.CronSchedules {
		add("cron_jobs", schedule, "", MigrationUnsupported, "Command text is intentionally not retained or executed; review and recreate this schedule explicitly.")
	}
	totalOmitted := 0
	for category, byDisposition := range omitted {
		for disposition, count := range byDisposition {
			totalOmitted += count
			details := fmt.Sprintf("%d additional items with disposition %q are omitted from the bounded itemized report.", count, disposition)
			components = append(components, MigrationComponent{Category: category, Source: fmt.Sprintf("%d additional items (bounded report)", count), Disposition: disposition, Details: details})
		}
	}
	return components, totalOmitted
}

func buildCPMoveMigrationEvidence(info CPMoveInfo, result ImportResult, databasesSelected bool, plan cpmoveDomainPlan, domainInventoryErr error) []MigrationEvidence {
	accountTarget := result.Account
	if accountTarget == "" {
		accountTarget = result.User
	}
	evidence := []MigrationEvidence{boundMigrationEvidence(MigrationEvidence{
		Category:      "account",
		Status:        "completed",
		SourceItems:   []string{info.User},
		ImportedItems: []string{accountTarget},
		Details:       "The source account was mapped to the destination account shown.",
	})}

	website := MigrationEvidence{Category: "website_files", Status: "completed", Details: fmt.Sprintf("Inspected %d archive entries (%d expanded bytes); file-level names are not retained in the migration report.", info.Entries, info.ExpandedBytes)}
	if info.HasHome {
		website.SourceItems = append(website.SourceItems, "cPanel home directory")
	}
	if result.FilesRestored {
		website.ImportedItems = append(website.ImportedItems, "main site document root")
	} else if info.HasHome {
		website.SkippedItems = append(website.SkippedItems, "main site document root: no public_html tree was present")
	}
	for _, domain := range plan.Sites {
		website.SourceItems = append(website.SourceItems, domain.Domain)
		if domain.Source == "" {
			website.SkippedItems = append(website.SkippedItems, domain.Domain+": source document root was absent")
		}
	}
	for _, domain := range result.Domains {
		website.ImportedItems = append(website.ImportedItems, domain.Domain)
	}
	evidence = append(evidence, boundMigrationEvidence(website))

	db := MigrationEvidence{Category: "databases", Status: "completed", SourceItems: append([]string(nil), info.Databases...), ImportedItems: append([]string(nil), result.DatabasesRestored...)}
	if !databasesSelected {
		db.Status = "not_selected"
		for _, name := range info.Databases {
			db.SkippedItems = append(db.SkippedItems, name+": database restore was not selected")
		}
	} else if len(result.DatabaseErrors) > 0 {
		db.Details = "The job failed during database restore; inspect its error and retry/recovery state."
	}

	mail := MigrationEvidence{Category: "mailboxes", Status: "not_present", SourceItems: append([]string(nil), info.Mailboxes...), Details: "No mailbox data was detected in the archive."}
	if len(result.MailErrors) > 0 || result.MailErrorCount > 0 {
		mail.Status = "partial"
		mail.Details = "Mailbox staging did not complete cleanly. Review the sanitized job diagnostics and retry after correcting the staging issue."
	} else if info.HasMail && len(info.Mailboxes) == 0 {
		mail.Status = "not_inspected"
		mail.Details = "Mail data was indicated by the archive, but no mailbox inventory was available to verify or stage."
	} else if len(info.Mailboxes) > 0 && !result.MailStaged {
		mail.Status = "not_selected"
		mail.Details = "Mail data was present but was not staged on the destination."
	} else if result.MailStaged {
		mail.Status = "completed"
		mail.ImportedItems = append([]string(nil), result.MailboxesStaged...)
		mail.Details = "Mailbox data is staged privately; mail delivery, credentials, aliases, forwarding, and MX records are not activated by this import."
	}

	domains := []string{}
	if plan.MainDomain != "" {
		domains = append(domains, plan.MainDomain)
	}
	domains = append(domains, plan.Parked...)
	for _, domain := range plan.Sites {
		domains = append(domains, domain.Domain)
	}
	destinationDomains := []string{}
	if result.MainDomain != "" {
		destinationDomains = append(destinationDomains, result.MainDomain)
	}
	for _, domain := range result.ParkedDomains {
		destinationDomains = append(destinationDomains, domain+" (route pending)")
	}
	for _, domain := range result.Domains {
		destinationDomains = append(destinationDomains, domain.Domain)
	}
	domainEvidence := MigrationEvidence{Category: "domains", Status: "completed", SourceItems: domains, ImportedItems: destinationDomains, Details: "Destination routes are separate from public DNS changes."}
	switch {
	case domainInventoryErr != nil:
		domainEvidence.Status = "not_inspected"
		domainEvidence.Details = "Could not safely read domain declarations from the archive; inspect userdata/main before cutover."
	case !plan.InventoryAvailable:
		domainEvidence.Status = "not_inspected"
		domainEvidence.Details = "The archive did not include a readable userdata/main domain inventory."
	case result.Account == "" && len(domains) > 0:
		domainEvidence.Status = "not_selected"
		for _, domain := range domains {
			domainEvidence.SkippedItems = append(domainEvidence.SkippedItems, domain+": addon/parked-domain placement was not part of this legacy-layout import")
		}
	case result.Account != "":
		for _, domain := range plan.Sites {
			if containsImportedDomain(result.Domains, domain.Domain) {
				continue
			}
			unchangedPlacement := false
			for _, unchanged := range result.DomainsUnchanged {
				if unchanged.Domain == domain.Domain {
					domainEvidence.ImportedItems = append(domainEvidence.ImportedItems, domain.Domain+" (already served by site "+unchanged.Site+"; left unchanged)")
					unchangedPlacement = true
					break
				}
			}
			if unchangedPlacement {
				continue
			}
			reason := domain.Domain + ": domain site was not restored"
			for _, failure := range result.DomainErrors {
				if strings.HasPrefix(failure, domain.Domain+":") {
					reason = failure
					break
				}
			}
			domainEvidence.SkippedItems = append(domainEvidence.SkippedItems, reason)
		}
	}
	if domainEvidence.Status == "completed" && (len(domainEvidence.SkippedItems) > 0 || result.DomainErrorCount > 0 || len(result.DomainErrors) > 0) {
		domainEvidence.Status = "partial"
		domainEvidence.Details = "Some source domains were not placed on the destination. Review each skipped item and resolve any site-name or document-root conflict before cutover."
	}
	domainEvidence = boundMigrationEvidence(domainEvidence)
	evidence = append(evidence, boundMigrationEvidence(db), boundMigrationEvidence(mail), domainEvidence)
	dns := MigrationEvidence{Category: "dns", Status: "observed_not_migrated", SourceItems: append([]string(nil), info.DNSZones...), OmittedItemCount: info.DNSZoneOmitted, Details: "The archive contains these DNS zone files. Individual records were not parsed or changed; compare authoritative A/AAAA, CNAME, MX, SPF, DKIM, DMARC, CAA, and TTL values before cutover."}
	for _, zone := range info.DNSZones {
		dns.SkippedItems = append(dns.SkippedItems, zone+": DNS records require explicit review and were not changed")
	}
	if len(info.DNSZones) == 0 {
		dns.Status = "not_inspected"
		dns.Details = "No DNS zone files were found in the archive. Inventory records at the authoritative DNS provider before cutover."
	}
	cron := MigrationEvidence{Category: "cron_jobs", Status: "observed_not_migrated", SourceItems: append([]string(nil), info.CronSchedules...), OmittedItemCount: info.CronOmitted, Details: "Schedules were read from the cPanel archive; command text is intentionally omitted because it may contain credentials. Tasks were not installed. Review source commands, paths, environment, and permissions, then recreate and test them on the destination."}
	for _, schedule := range info.CronSchedules {
		cron.SkippedItems = append(cron.SkippedItems, schedule+": command was not migrated")
	}
	if len(info.CronSchedules) == 0 {
		cron.Status = "not_inspected"
		cron.Details = "No readable scheduled tasks were found in the archive. Verify the source account crontab before cutover."
	}
	evidence = append(evidence, boundMigrationEvidence(dns), boundMigrationEvidence(cron))
	for i := range evidence {
		switch {
		case evidence[i].Category == "dns" || evidence[i].Category == "cron_jobs":
			if len(evidence[i].SourceItems) > 0 {
				evidence[i].Disposition = MigrationUnsupported
			} else {
				evidence[i].Disposition = MigrationSkipped
			}
		case evidence[i].Status == "not_selected" || evidence[i].Status == "not_inspected" || evidence[i].Status == "not_present":
			evidence[i].Disposition = MigrationSkipped
		case evidence[i].Category == "mailboxes" && evidence[i].Status == "partial":
			evidence[i].Disposition = MigrationFailed
		case evidence[i].Category == "mailboxes" && evidence[i].Status == "completed":
			evidence[i].Disposition = MigrationStaged
		case evidence[i].Category == "account" || evidence[i].Category == "databases" || evidence[i].Category == "mailboxes" || evidence[i].Category == "domains":
			evidence[i].Disposition = MigrationTransformed
		default:
			evidence[i].Disposition = MigrationImported
		}
	}
	return evidence
}

var (
	cronNumericField = regexp.MustCompile(`^[0-9*/,-]{1,64}$`)
	cronNamedField   = regexp.MustCompile(`^(?:[0-9*]+|[A-Za-z]{3})(?:[-/,](?:[0-9*]+|[A-Za-z]{3})){0,15}$`)
	cronMacros       = map[string]bool{"@reboot": true, "@yearly": true, "@annually": true, "@monthly": true, "@weekly": true, "@daily": true, "@midnight": true, "@hourly": true}
)

// cronSchedule returns the schedule of a crontab job line. A line whose
// leading fields are not schedule syntax (an environment assignment or a
// malformed entry) is rejected rather than reporting part of its command.
func cronSchedule(line string) (string, bool) {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return "", false
	}
	if strings.HasPrefix(fields[0], "@") {
		macro := strings.ToLower(fields[0])
		return macro, cronMacros[macro]
	}
	if len(fields) < 6 {
		return "", false
	}
	for i, field := range fields[:5] {
		// Only month and weekday may use names (jan, mon).
		pattern := cronNumericField
		if i >= 3 {
			pattern = cronNamedField
		}
		if !pattern.MatchString(field) {
			return "", false
		}
	}
	return strings.Join(fields[:5], " "), true
}

func containsImportedDomain(imported []ImportedDomain, domain string) bool {
	for _, item := range imported {
		if item.Domain == domain {
			return true
		}
	}
	return false
}

func boundMigrationEvidence(item MigrationEvidence) MigrationEvidence {
	for _, values := range []*[]string{&item.SourceItems, &item.ImportedItems, &item.SkippedItems} {
		if len(*values) > maxMigrationEvidenceItems {
			item.OmittedItemCount += len(*values) - maxMigrationEvidenceItems
			*values = (*values)[:maxMigrationEvidenceItems]
		}
	}
	return item
}
