package stepanel

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"mime/multipart"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/archivesafe"
	"github.com/cyberducttape/StePanel/internal/domainname"
	"github.com/cyberducttape/StePanel/internal/sitelayout"
)

type CPMoveInfo struct {
	Archive                string                       `json:"archive"`
	UploadID               string                       `json:"upload_id,omitempty"`
	ArchiveBytes           int64                        `json:"archive_bytes"`
	ExpandedBytes          int64                        `json:"expanded_bytes"`
	DatabaseBytes          int64                        `json:"database_bytes"`
	RequiredFreeBytes      int64                        `json:"required_free_bytes"`
	Entries                int                          `json:"entries"`
	User                   string                       `json:"detected_user"`
	HasHome                bool                         `json:"has_home"`
	HasMySQL               bool                         `json:"has_mysql"`
	HasMail                bool                         `json:"has_mail"`
	Mailboxes              []string                     `json:"mailboxes,omitempty"`
	DNSZones               []string                     `json:"dns_zones,omitempty"`
	DNSComparisons         []MigrationDNSComparison     `json:"dns_comparisons,omitempty"`
	TLSCertificates        []MigrationTLSCertificate    `json:"tls_certificates,omitempty"`
	TLSCertificatesOmitted int                          `json:"tls_certificate_omitted_count,omitempty"`
	CronSchedules          []string                     `json:"cron_schedules,omitempty"`
	DNSZoneOmitted         int                          `json:"dns_zone_omitted_count,omitempty"`
	CronOmitted            int                          `json:"cron_omitted_count,omitempty"`
	Databases              []string                     `json:"databases"`
	DatabaseVersions       []MigrationDatabaseVersion   `json:"database_versions,omitempty"`
	DomainMappings         []MigrationDomainMapping     `json:"domain_mappings,omitempty"`
	MailboxValidation      []MigrationMailboxValidation `json:"mailbox_validation,omitempty"`
	DomainInventoryStatus  string                       `json:"domain_inventory_status"`
	DomainInventoryDetails string                       `json:"domain_inventory_details,omitempty"`
	pathObjects            int
}

// CPMoveInspectionResponse contains bounded archive metadata for the import
// form. Names rendered by the browser are text, and source paths are only
// exposed as validated document-root evidence in the domain mapping report.
type CPMoveInspectionResponse struct {
	UploadID               string                       `json:"upload_id,omitempty"`
	DetectedUser           string                       `json:"detected_user,omitempty"`
	ArchiveBytes           int64                        `json:"archive_bytes"`
	ExpandedBytes          int64                        `json:"expanded_bytes"`
	DatabaseBytes          int64                        `json:"database_bytes"`
	RequiredFreeBytes      int64                        `json:"required_free_bytes"`
	Entries                int                          `json:"entries"`
	HasHome                bool                         `json:"has_home"`
	HasMySQL               bool                         `json:"has_mysql"`
	HasMail                bool                         `json:"has_mail"`
	DatabaseCount          int                          `json:"database_count"`
	MailboxCount           int                          `json:"mailbox_count"`
	DNSZoneCount           int                          `json:"dns_zone_count"`
	CronJobCount           int                          `json:"cron_job_count"`
	Components             []MigrationPreviewComponent  `json:"components"`
	Compatibility          []MigrationCheck             `json:"compatibility"`
	DatabaseVersions       []MigrationDatabaseVersion   `json:"database_versions,omitempty"`
	DomainMappings         []MigrationDomainMapping     `json:"domain_mappings,omitempty"`
	MailboxValidation      []MigrationMailboxValidation `json:"mailbox_validation,omitempty"`
	DNSCutoverChecklist    []MigrationChecklistItem     `json:"dns_cutover_checklist"`
	DNSComparisons         []MigrationDNSComparison     `json:"dns_comparisons"`
	TLSCertificates        []MigrationTLSCertificate    `json:"tls_certificates,omitempty"`
	TLSCertificatesOmitted int                          `json:"tls_certificate_omitted_count,omitempty"`
	SourceScanRecommended  bool                         `json:"source_scan_recommended"`
}

func (info CPMoveInfo) response(uploadID string, cfg Config) CPMoveInspectionResponse {
	response := CPMoveInspectionResponse{
		UploadID:          uploadID,
		DetectedUser:      safeUser(info.User),
		ArchiveBytes:      info.ArchiveBytes,
		ExpandedBytes:     info.ExpandedBytes,
		DatabaseBytes:     info.DatabaseBytes,
		RequiredFreeBytes: info.RequiredFreeBytes,
		Entries:           info.Entries,
		HasHome:           info.HasHome,
		HasMySQL:          info.HasMySQL,
		HasMail:           info.HasMail,
		DatabaseCount:     len(info.Databases),
		MailboxCount:      len(info.Mailboxes),
		DNSZoneCount:      len(info.DNSZones) + info.DNSZoneOmitted,
		CronJobCount:      len(info.CronSchedules) + info.CronOmitted,
	}
	response.Components = previewCPMoveComponents(info)
	response.DatabaseVersions = assessCPMoveDatabaseVersions(cfg, info)
	response.DomainMappings = append([]MigrationDomainMapping(nil), info.DomainMappings...)
	response.MailboxValidation = append([]MigrationMailboxValidation(nil), info.MailboxValidation...)
	response.DNSCutoverChecklist = cpmoveDNSCutoverChecklist(info)
	response.DNSComparisons = cpmoveDNSComparisons(info)
	response.TLSCertificates = append([]MigrationTLSCertificate(nil), info.TLSCertificates...)
	response.TLSCertificatesOmitted = info.TLSCertificatesOmitted
	response.SourceScanRecommended = true
	return response
}

func previewCPMoveComponents(info CPMoveInfo) []MigrationPreviewComponent {
	var components []MigrationPreviewComponent
	appendItems := func(category string, values []string, disposition MigrationDisposition, details string) {
		shown := min(len(values), maxMigrationEvidenceItems)
		for _, name := range values[:shown] {
			components = append(components, MigrationPreviewComponent{Category: category, Source: name, PlannedDisposition: disposition, Details: details})
		}
		if omitted := len(values) - shown; omitted > 0 {
			components = append(components, MigrationPreviewComponent{Category: category, Source: fmt.Sprintf("%d additional items", omitted), PlannedDisposition: disposition, Details: "The preview list is bounded; the import report includes a bounded item list and omitted count."})
		}
	}
	if info.HasHome {
		components = append(components, MigrationPreviewComponent{Category: "website_files", Source: "cPanel home directory", PlannedDisposition: MigrationImported, Details: "Public document roots are scanned and activated into isolated site directories."})
	} else {
		components = append(components, MigrationPreviewComponent{Category: "website_files", Source: "website files", PlannedDisposition: MigrationSkipped, Details: "No home directory entries were found."})
	}
	appendItems("databases", info.Databases, MigrationTransformed, "Database names and credentials are mapped to destination-managed identities; import is optional.")
	appendItems("mailboxes", info.Mailboxes, MigrationTransformed, "Mailbox files are staged privately; delivery, credentials, aliases, and MX are not activated.")
	appendItems("dns", info.DNSZones, MigrationUnsupported, "DNS zone records are not imported and require provider-side cutover review.")
	appendItems("cron_jobs", info.CronSchedules, MigrationUnsupported, "Cron commands are intentionally not imported; review them and recreate explicitly.")
	if info.DNSZoneOmitted > 0 || info.CronOmitted > 0 {
		components = append(components, MigrationPreviewComponent{Category: "archive_inventory", Source: "additional inventory entries", PlannedDisposition: MigrationSkipped, Details: "The inspection report bounds displayed items; omitted counts are shown in the summary."})
	}
	return components
}

func cpmoveCompatibilityChecks(cfg Config, info CPMoveInfo) []MigrationCheck {
	checks := []MigrationCheck{{Name: "Archive structure", Status: "passed", Details: fmt.Sprintf("Validated %d archive entries and %s expanded content against archive path and type policies.", info.Entries, humanBytes(info.ExpandedBytes))}}
	if mysqlCompatible(cfg) {
		checks = append(checks, MigrationCheck{Name: "Database engine", Status: "passed", Details: "Destination supports MySQL/MariaDB cPanel dumps; each database is still validated during import."})
	} else if len(info.Databases) > 0 {
		checks = append(checks, MigrationCheck{Name: "Database engine", Status: "blocked", Details: "Destination database engine cannot import cPanel MySQL/MariaDB dumps. Website files may be imported without databases."})
	} else {
		checks = append(checks, MigrationCheck{Name: "Database engine", Status: "unknown", Details: "No database dumps were found in the archive."})
	}
	versions := assessCPMoveDatabaseVersions(cfg, info)
	versionStatus, versionDetails := "passed", "Source dump headers and the configured destination database version were compared."
	if len(versions) == 0 {
		versionStatus, versionDetails = "unknown", "No database dumps were found."
	} else {
		for _, version := range versions {
			if version.Status == "warning" {
				versionStatus = "warning"
			} else if version.Status == "unknown" && versionStatus != "warning" {
				versionStatus = "unknown"
			}
		}
		versionDetails = fmt.Sprintf("%d dump(s) assessed. %s", len(versions), versions[0].Details)
	}
	domainStatus, domainDetails := info.DomainInventoryStatus, info.DomainInventoryDetails
	if domainStatus == "complete" {
		domainStatus = "passed"
	} else if domainStatus == "partial" {
		domainStatus = "warning"
	} else if domainStatus == "" {
		domainStatus, domainDetails = "unknown", "Domain mapping inventory is unavailable."
	}
	mailStatus, mailDetails := "unknown", "No mailbox data was found; confirm whether mail is hosted elsewhere or was omitted from the archive."
	if len(info.MailboxValidation) > 0 {
		mailDetails = fmt.Sprintf("Validated Maildir structure for %d mailbox path(s); mailbox credentials, aliases, delivery, TLS, and DNS remain separate.", len(info.MailboxValidation))
		for _, mailbox := range info.MailboxValidation {
			if mailbox.Status != "valid" {
				mailStatus = "warning"
				mailDetails = fmt.Sprintf("%s %s: %s", mailbox.Address, mailbox.MaildirLayout, mailbox.Details)
				break
			}
		}
	}
	checks = append(checks,
		MigrationCheck{Name: "Application compatibility", Status: "unknown", Details: "A cpmove archive cannot prove the source site's active PHP version or loaded extensions. Run the source-server compatibility scan and compare its modules with the destination; WordPress rehearsal is a separate post-import check."},
		MigrationCheck{Name: "PHP extensions", Status: "unknown", Details: "Source PHP extensions are not reliably encoded in cpmove archives. Run the read-only SSH source scan to compare source modules with the destination CLI runtime; per-site PHP-FPM pools may still differ."},
		MigrationCheck{Name: "Database versions", Status: versionStatus, Details: versionDetails},
		MigrationCheck{Name: "Domain mapping", Status: domainStatus, Details: domainDetails},
		MigrationCheck{Name: "Mailbox structure", Status: mailStatus, Details: mailDetails},
		MigrationCheck{Name: "DNS and scheduled tasks", Status: "warning", Details: "DNS records and cron commands are not activated by import; the report includes manual cutover dispositions."},
		MigrationCheck{Name: "TLS certificate differences", Status: "warning", Details: cpmoveTLSCompatibilityDetails(info)},
		MigrationCheck{Name: "Mail service", Status: "warning", Details: "Mailbox data can be staged, but mail identities, delivery configuration, aliases, and DNS cutover are not migrated."},
	)
	if info.RequiredFreeBytes > 0 {
		checks = append(checks, MigrationCheck{Name: "Storage admission", Status: "passed", Details: fmt.Sprintf("Current archive staging admission passed at an estimated %s; space is checked again immediately before import.", humanBytes(info.RequiredFreeBytes))})
	}
	return checks
}

func cpmoveTLSCompatibilityDetails(info CPMoveInfo) string {
	certificates := info.TLSCertificates
	if len(certificates) == 0 {
		if info.TLSCertificatesOmitted > 0 {
			return fmt.Sprintf("%d source certificate file(s) were omitted by inspection limits. Destination certificate coverage has not been compared; issue or install TLS for each mapped hostname and verify HTTPS before DNS cutover.", info.TLSCertificatesOmitted)
		}
		return "No readable public certificate was found in the archive. Destination certificate coverage has not been compared; issue or install TLS for each mapped hostname and verify HTTPS before DNS cutover."
	}
	valid, expired, invalid := 0, 0, 0
	for _, certificate := range certificates {
		switch certificate.Status {
		case "valid":
			valid++
		case "expired":
			expired++
		default:
			invalid++
		}
	}
	return fmt.Sprintf("Found %d public source certificate(s): %d currently valid, %d expired, %d unreadable, %d omitted. Certificates and private keys are not imported. Destination certificate coverage has not been compared; issue or install TLS for each mapped hostname and verify HTTPS before DNS cutover.", len(certificates), valid, expired, invalid, info.TLSCertificatesOmitted)
}

func inspectCPMoveTLSCertificate(data []byte) MigrationTLSCertificate {
	result := MigrationTLSCertificate{Status: "invalid", DestinationStatus: "not_imported", Details: "Public source certificate metadata could not be parsed; destination TLS was not compared."}
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" {
		return result
	}
	certificate, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return result
	}
	domains := make([]string, 0, len(certificate.DNSNames)+1)
	seen := make(map[string]bool)
	for _, candidate := range append(append([]string(nil), certificate.DNSNames...), certificate.Subject.CommonName) {
		candidate = strings.ToLower(strings.TrimSpace(candidate))
		if strings.HasPrefix(candidate, "*.") {
			candidate = "*." + strings.TrimPrefix(candidate, "*.")
			if domainname.Validate(strings.TrimPrefix(candidate, "*.")) != nil {
				continue
			}
		} else if domainname.Validate(candidate) != nil {
			continue
		}
		if !seen[candidate] {
			seen[candidate] = true
			domains = append(domains, candidate)
		}
	}
	sort.Strings(domains)
	fingerprint := sha256.Sum256(certificate.Raw)
	result.Domains = domains
	result.FingerprintSHA256 = hex.EncodeToString(fingerprint[:])
	result.NotAfter = certificate.NotAfter.UTC()
	result.Status = "valid"
	result.Details = "Public certificate metadata was inspected only. The certificate, private key, and chain were not installed; verify destination TLS independently."
	if time.Now().After(certificate.NotAfter) {
		result.Status = "expired"
		result.Details = "The source public certificate is expired. It was not imported; issue and verify destination TLS before cutover."
	}
	return result
}

func applyRehearsalCompatibility(checks []MigrationCheck, rehearsal *MigrationRehearsal) {
	if rehearsal == nil {
		return
	}
	for i := range checks {
		if checks[i].Name != "Application compatibility" {
			continue
		}
		switch rehearsal.Status {
		case "passed":
			checks[i].Status, checks[i].Details = "passed", "Disposable WordPress database restore and application HTTP checks passed."
		case "failed":
			checks[i].Status, checks[i].Details = "blocked", "The disposable WordPress application rehearsal failed; inspect the report and job diagnostics."
		case "unsupported":
			checks[i].Status, checks[i].Details = "warning", rehearsal.Details
		case "skipped":
			checks[i].Status, checks[i].Details = "unknown", rehearsal.Details
		}
		return
	}
}

func realizedCPMoveDomainMappings(info CPMoveInfo, result ImportResult) []MigrationDomainMapping {
	planned := append([]MigrationDomainMapping(nil), info.DomainMappings...)
	byDomain := make(map[string]int, len(planned))
	for i := range planned {
		byDomain[strings.ToLower(planned[i].SourceDomain)] = i
	}
	for _, imported := range result.Domains {
		key := strings.ToLower(imported.Domain)
		mapping, ok := byDomain[key]
		if !ok {
			planned = append(planned, MigrationDomainMapping{SourceDomain: imported.Domain, Kind: imported.Kind, SourceDocumentRoot: imported.DocumentRoot, Destination: imported.Site, Status: "imported", Details: "Domain was created as a separate destination site."})
			byDomain[key] = len(planned) - 1
			continue
		}
		planned[mapping].Destination = imported.Site
		planned[mapping].Status = "imported"
		planned[mapping].Details = "Domain was created as a separate destination site; verify its route and HTTPS response before DNS cutover."
	}
	for _, unchanged := range result.DomainsUnchanged {
		if i, ok := byDomain[strings.ToLower(unchanged.Domain)]; ok {
			planned[i].Destination = unchanged.Site
			planned[i].Status = "unchanged"
			planned[i].Details = "Domain was already served by site " + unchanged.Site + " in this account; the import left it unchanged."
		}
	}
	for _, domain := range result.DomainErrors {
		name := strings.TrimSpace(strings.SplitN(domain, ":", 2)[0])
		if i, ok := byDomain[strings.ToLower(name)]; ok {
			planned[i].Status = "warning"
			planned[i].Details = "Destination domain creation reported an error: " + domain
		}
	}
	if result.MainDomain != "" {
		for i := range planned {
			if planned[i].Kind == "main" && strings.EqualFold(planned[i].SourceDomain, result.MainDomain) {
				planned[i].Destination = "account " + result.Account + " / public_html (main site)"
				planned[i].Status = "imported"
				planned[i].Details = "Main-site files were restored to the hosting account; verify the destination virtual host and application response."
			}
			if planned[i].Kind == "parked" {
				planned[i].Status = "planned"
				planned[i].Details = "Parked domain is retained as an alias candidate; route/DNS activation requires operator validation."
			}
		}
	}
	return planned
}

func cpmovePostMigrationChecks(info CPMoveInfo, result ImportResult) []MigrationCheck {
	checks := []MigrationCheck{
		{Name: "Website files", Status: "passed", Details: "The archive file tree passed import validation and was staged into the destination account."},
		{Name: "Database restore", Status: "unknown", Details: "Database restore outcome is not recorded in this import result."},
		{Name: "Domain routes", Status: "unknown", Details: "Verify destination routes and request each hostname before DNS cutover."},
		{Name: "Mailbox delivery", Status: "unknown", Details: "Maildir data may be staged; verify identities, aliases, SMTP delivery, IMAP login, and mailbox message counts."},
		{Name: "DNS and TLS cutover", Status: "unknown", Details: "Complete the DNS checklist only after application and mail checks pass."},
	}
	if !result.FilesRestored {
		checks[0].Status = "warning"
		checks[0].Details = "No website files were recorded as restored; confirm the selected archive contents and destination."
	}
	if !result.DatabaseRestoreRequested {
		checks[1].Status, checks[1].Details = "warning", "Database restoration was not selected; source databases remain outside this import."
	} else if result.DatabaseErrorCount > 0 || len(result.DatabaseErrors) > 0 {
		checks[1].Status, checks[1].Details = "blocked", fmt.Sprintf("%d database restore error(s) were recorded; resolve these before application verification.", max(result.DatabaseErrorCount, len(result.DatabaseErrors)))
	} else if result.DatabasesRestoredTotal > 0 || len(result.DatabasesRestored) > 0 {
		checks[1].Status, checks[1].Details = "passed", "Database import completed. Run application queries and validate routines, grants, character sets, and data counts."
	}
	if len(result.DomainErrors) > 0 || result.DomainErrorCount > 0 {
		checks[2].Status, checks[2].Details = "blocked", fmt.Sprintf("%d domain mapping error(s) were recorded; resolve them and verify destination routes before DNS cutover.", max(result.DomainErrorCount, len(result.DomainErrors)))
	} else if info.DomainInventoryStatus == "complete" {
		checks[2].Status, checks[2].Details = "warning", "Domain metadata was applied where supported, but no live route/HTTP check is implied. Request each destination hostname over HTTPS before cutover."
	}
	if !result.MailStaged {
		checks[3].Status, checks[3].Details = "warning", "No mailbox data was staged. Validate whether mail is hosted elsewhere and record the chosen mail cutover plan."
	} else if result.MailErrorCount > 0 || len(result.MailErrors) > 0 {
		checks[3].Status, checks[3].Details = "blocked", fmt.Sprintf("%d mailbox staging error(s) were recorded; validate the affected mailboxes before cutover.", max(result.MailErrorCount, len(result.MailErrors)))
	} else {
		checks[3].Status, checks[3].Details = "warning", "Mailbox data was staged, but account authentication and end-to-end SMTP/IMAP delivery have not been verified."
	}
	if result.Rehearsal != nil {
		switch result.Rehearsal.Status {
		case "passed":
			checks = append(checks, MigrationCheck{Name: "Application rehearsal", Status: "passed", Details: result.Rehearsal.Details})
		case "failed", "unsupported":
			checks = append(checks, MigrationCheck{Name: "Application rehearsal", Status: "blocked", Details: result.Rehearsal.Details})
		default:
			checks = append(checks, MigrationCheck{Name: "Application rehearsal", Status: "unknown", Details: result.Rehearsal.Details})
		}
	} else {
		checks = append(checks, MigrationCheck{Name: "Application rehearsal", Status: "unknown", Details: "No disposable application-level restore proof was recorded."})
	}
	return checks
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for value := n / unit; value >= unit; value /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

const maxCPMoveExpandedBytes int64 = 80 << 30
const maxCPMoveEntries = 50_000
const maxCPMovePathMetadataBytes int64 = 64 << 20
const maxCPMovePathComponents = 128
const maxCPMoveFilesystemObjectBytes uint64 = 4 << 10
const maxCPMoveCronFileBytes = 1 << 20
const maxCPMoveCronInventoryBytes = 8 << 20
const maxCPMoveTLSCertificateBytes = 256 << 10
const maxCPMoveTLSCertificates = 500

// randomSecret uses base64.RawURLEncoding, whose first character may be '-'
// or '_' as well as an alphanumeric. Keep the full URL-safe alphabet valid.
var cpmoveUploadIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
var dumpServerVersionPattern = regexp.MustCompile(`(?i)server version[[:space:]]+([0-9]+(?:\.[0-9]+){1,3}(?:[-+._a-z0-9]*)?)`)
var mailboxLocalPartPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.+-]{0,63}$`)

const (
	maxCPMoveUploadMetadataBytes    = 2 << 20
	maxCPMoveSQLHeaderBytes         = 256 << 10
	maxCPMoveUserdataInventory      = 8 << 20
	maxCPMoveUserdataInventoryFiles = 512
)

type cpmoveUpload struct {
	ID                     string                   `json:"id"`
	Path                   string                   `json:"path"`
	Filename               string                   `json:"filename"`
	Size                   int64                    `json:"size"`
	ExpandedBytes          int64                    `json:"expanded_bytes"`
	DatabaseBytes          int64                    `json:"database_bytes"`
	PathObjects            int                      `json:"path_objects,omitempty"`
	SHA256                 string                   `json:"sha256"`
	SourceFingerprint      string                   `json:"source_fingerprint,omitempty"`
	SourceChunkSHA256      []string                 `json:"source_chunk_sha256,omitempty"`
	Inspection             *CPMoveInfo              `json:"inspection,omitempty"`
	FileModTimeUnixNano    int64                    `json:"file_mod_time_unix_nano,omitempty"`
	InspectionState        string                   `json:"inspection_state,omitempty"`
	InspectionJobID        string                   `json:"inspection_job_id,omitempty"`
	InspectionError        string                   `json:"inspection_error,omitempty"`
	Owner                  string                   `json:"owner"`
	CreatedAt              time.Time                `json:"created_at"`
	ExpiresAt              time.Time                `json:"expires_at"`
	DomainMappings         []MigrationDomainMapping `json:"domain_mappings,omitempty"`
	DomainInventoryStatus  string                   `json:"domain_inventory_status,omitempty"`
	DomainInventoryDetails string                   `json:"domain_inventory_details,omitempty"`
	DNSZones               []string                 `json:"dns_zones,omitempty"`
	DNSZoneOmitted         int                      `json:"dns_zone_omitted_count,omitempty"`
}

func cpmoveUploadLimit(cfg Config) int64 {
	if cfg.CPMoveMaxUpload > 0 && cfg.CPMoveMaxUpload <= maxCPMoveUploadBytesSupported {
		return cfg.CPMoveMaxUpload
	}
	if cfg.MaxUpload > 0 {
		return min(cfg.MaxUpload, maxCPMoveUploadBytesSupported)
	}
	return 0
}

func cpmoveExtractorLimits(maxEntries int) archivesafe.ExtractorLimits {
	limit := maxCPMoveEntries
	if maxEntries > 0 && maxEntries < limit {
		limit = maxEntries
	}
	return archivesafe.ExtractorLimits{
		MaxEntries:           limit,
		MaxPathMetadataBytes: maxCPMovePathMetadataBytes,
		MaxPathComponents:    maxCPMovePathComponents,
	}
}

func cpmoveStagingBytes(expandedBytes int64, pathObjects int) (uint64, error) {
	if expandedBytes < 0 || pathObjects < 0 || pathObjects > maxCPMoveEntries*maxCPMovePathComponents {
		return 0, errors.New("invalid cPanel archive staging estimate")
	}
	objects := uint64(pathObjects)
	if objects > (^uint64(0)-uint64(expandedBytes))/maxCPMoveFilesystemObjectBytes {
		return 0, errors.New("cPanel archive staging estimate overflow")
	}
	return uint64(expandedBytes) + objects*maxCPMoveFilesystemObjectBytes, nil
}

func cpmoveCapacityDemands(cfg Config, expandedBytes, databaseBytes int64, restoreDatabases bool, pathObjects int) ([]capacityDemand, error) {
	if databaseBytes < 0 {
		return nil, errors.New("invalid cPanel database size estimate")
	}
	stagingBytes, err := cpmoveStagingBytes(expandedBytes, pathObjects)
	if err != nil {
		return nil, err
	}
	demands := stagedArchiveDemands(cfg, stagingBytes)
	if dir := databaseDataDir(cfg); restoreDatabases && databaseBytes > 0 && dir != "" {
		demands = append(demands, capacityDemand{Path: dir, Bytes: saturatingAdd(uint64(databaseBytes), uint64(databaseBytes))})
	}
	return demands, nil
}

func cpmoveUploadPath(root, id string) string {
	return filepath.Join(root, "upload-"+id+".tar.gz")
}

func cpmoveUploadMetadataPath(root, id string) string {
	return filepath.Join(root, "upload-"+id+".json")
}

func readCPMoveUpload(root, id string) (cpmoveUpload, error) {
	return readCPMoveUploadWithExpiration(root, id, true)
}

// readCPMoveUploadForAcceptedRestore is only for an already-persisted restore
// job. Interactive archive access remains expiry-checked by readCPMoveUpload;
// the worker still verifies the archive checksum before it can mutate a site.
func readCPMoveUploadForAcceptedRestore(root, id string) (cpmoveUpload, error) {
	return readCPMoveUploadWithExpiration(root, id, false)
}

// readCPMoveUploadForAcceptedInspection permits a queued inspection to finish
// after the interactive staging expiry. Retention pins the archive for this
// durable operation, and the worker still verifies its byte identity.
func readCPMoveUploadForAcceptedInspection(root, id string) (cpmoveUpload, error) {
	return readCPMoveUploadWithExpiration(root, id, false)
}

func readCPMoveUploadWithExpiration(root, id string, enforceExpiration bool) (cpmoveUpload, error) {
	if !cpmoveUploadIDPattern.MatchString(id) {
		return cpmoveUpload{}, errors.New("invalid upload ID")
	}
	data, err := readStateFile(cpmoveUploadMetadataPath(root, id), maxCPMoveUploadMetadataBytes)
	if err != nil {
		return cpmoveUpload{}, err
	}
	var upload cpmoveUpload
	if err := json.Unmarshal(data, &upload); err != nil || upload.ID != id || upload.Owner == "" || upload.Size < 0 || upload.ExpandedBytes < 0 || upload.DatabaseBytes < 0 || upload.InspectionState != "" && upload.InspectionState != "pending" && upload.InspectionState != "ready" && upload.InspectionState != "failed" && upload.InspectionState != "retryable" && upload.InspectionState != "unavailable" || upload.InspectionState == "pending" && upload.SHA256 != "" && len(upload.SHA256) != 2*sha256.Size || (upload.InspectionState == "" || upload.InspectionState == "ready") && len(upload.SHA256) != 2*sha256.Size || (upload.InspectionState == "failed" || upload.InspectionState == "retryable" || upload.InspectionState == "unavailable") && upload.SHA256 != "" && len(upload.SHA256) != 2*sha256.Size || upload.SourceFingerprint != "" && len(upload.SourceFingerprint) != 2*sha256.Size || len(upload.SourceChunkSHA256) > 0 && (!validCPMoveChunkManifest(upload.Size, upload.SourceChunkSHA256) || upload.SourceFingerprint == "" || upload.SourceFingerprint != cpmoveSourceFingerprint(upload.Size, upload.SourceChunkSHA256)) {
		return cpmoveUpload{}, errors.New("invalid upload metadata")
	}
	if upload.SHA256 != "" {
		if _, err := hex.DecodeString(upload.SHA256); err != nil {
			return cpmoveUpload{}, errors.New("invalid upload checksum")
		}
	}
	if enforceExpiration && time.Now().After(upload.ExpiresAt) {
		return cpmoveUpload{}, errors.New("upload has expired")
	}
	if upload.Path != cpmoveUploadPath(root, id) || ensureInside(root, upload.Path) != nil {
		return cpmoveUpload{}, errors.New("invalid upload path")
	}
	return upload, nil
}

// verifyCPMoveUpload revalidates the durable upload immediately before a
// restore. Inspection happens in the HTTP request, but the worker may execute
// much later; metadata and byte length alone are not sufficient to prove that
// the staged archive is still the one that was inspected.
func verifyCPMoveUpload(upload cpmoveUpload) error {
	if upload.InspectionState == "failed" {
		return errors.New("staged cpmove archive failed inspection")
	}
	if upload.InspectionState == "pending" || upload.SHA256 == "" {
		return errors.New("staged cpmove archive inspection has not completed")
	}
	info, err := os.Stat(upload.Path)
	if err != nil {
		return fmt.Errorf("inspect staged cpmove archive: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() != upload.Size {
		return errors.New("staged cpmove archive size does not match upload metadata")
	}
	checksum, err := fileSHA256(upload.Path)
	if err != nil {
		return fmt.Errorf("hash staged cpmove archive: %w", err)
	}
	if checksum != upload.SHA256 {
		return errors.New("staged cpmove archive checksum does not match upload metadata")
	}
	return nil
}

type cpmovePathInfo struct {
	Path string
	User string
}

func InspectCPMove(file multipart.File, header *multipart.FileHeader) (CPMoveInfo, error) {
	return inspectCPMove(file, header, maxCPMoveEntries)
}

func inspectCPMove(file multipart.File, header *multipart.FileHeader, maxEntries int) (CPMoveInfo, error) {
	if header == nil {
		return CPMoveInfo{}, errors.New("backup file metadata is missing")
	}
	if header.Size > maxCPMoveUploadBytesSupported {
		return CPMoveInfo{}, errors.New("cPanel backup exceeds the 40 GiB archive ceiling")
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return CPMoveInfo{}, err
	}
	gz, err := gzip.NewReader(file)
	if err != nil {
		return CPMoveInfo{}, errors.New("backup is not a valid gzip archive")
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	// The filename is returned in the API inspection response. Escape it at
	// the trust boundary so a hostile multipart filename cannot become markup
	// if a client renders the response in a browser.
	info := CPMoveInfo{Archive: html.EscapeString(header.Filename), ArchiveBytes: header.Size, User: html.EscapeString(userFromArchiveName(header.Filename))}
	seen := map[string]bool{}
	seenMail := map[string]bool{}
	mailboxes := map[string]*mailboxInventory{}
	seenZones := map[string]bool{}
	databaseVersions := map[string]string{}
	userdataFiles := map[string][]byte{}
	var userdataBytes int64
	userdataIncomplete := false
	var cronInventoryBytes int64
	paths := archivesafe.NewPathSet()
	limits := cpmoveExtractorLimits(maxEntries)
	var pathMetadataBytes int64
	var total int64
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return info, errors.New("backup tar stream is damaged")
		}
		if info.Entries >= limits.MaxEntries {
			return info, fmt.Errorf("archive contains more than %d entries", limits.MaxEntries)
		}
		info.Entries++
		if h.Size < 0 || h.Size > 2<<30 || total > maxCPMoveExpandedBytes-h.Size {
			return info, errors.New("archive contents exceed the 80 GiB inspection limit")
		}
		total += h.Size
		if !safeArchivePath(h.Name) {
			return info, fmt.Errorf("unsafe archive path: %s", h.Name)
		}
		// Apply the extractor's rules here so inspection rejects what
		// restore would: unsupported entry types and colliding paths.
		kind, kindErr := archivesafe.TarKind(h)
		if kindErr != nil {
			return info, fmt.Errorf("unsupported archive entry type: %w", kindErr)
		}
		cleanName, nameErr := archivesafe.NormalizeName(h.Name)
		if nameErr != nil {
			return info, fmt.Errorf("unsafe archive path: %w", nameErr)
		}
		components := 0
		if cleanName != "." {
			components = strings.Count(cleanName, "/") + 1
		}
		if components > limits.MaxPathComponents {
			return info, fmt.Errorf("archive path has too many components (limit %d)", limits.MaxPathComponents)
		}
		_, newObjects, metadataBytes, claimErr := paths.ClaimWithStats(h.Name, kind)
		if claimErr != nil {
			return info, fmt.Errorf("unsafe archive path: %w", claimErr)
		}
		if metadataBytes > limits.MaxPathMetadataBytes-pathMetadataBytes {
			return info, fmt.Errorf("archive path metadata exceeds the %d-byte limit", limits.MaxPathMetadataBytes)
		}
		pathMetadataBytes += metadataBytes
		info.pathObjects += newObjects
		entry := normalizeCPMovePath(h.Name)
		name := entry.Path
		if info.User == "" && entry.User != "" {
			info.User = html.EscapeString(entry.User)
		}
		parts := strings.Split(name, "/")
		if len(parts) > 1 && parts[0] == "homedir" {
			info.HasHome = true
		}
		if strings.HasPrefix(name, "mysql/") {
			info.HasMySQL = true
			if strings.HasSuffix(name, ".sql") {
				// The dumps bound the database server's data growth; the
				// import admission check reserves for it.
				info.DatabaseBytes += h.Size
				db := html.EscapeString(strings.TrimSuffix(filepath.Base(name), ".sql"))
				if !seen[db] {
					info.Databases = append(info.Databases, db)
					seen[db] = true
				}
				prefix, readErr := io.ReadAll(io.LimitReader(tr, maxCPMoveSQLHeaderBytes))
				if readErr != nil {
					return info, errors.New("could not safely inspect SQL dump version header")
				}
				if match := dumpServerVersionPattern.FindSubmatch(prefix); len(match) == 2 {
					databaseVersions[db] = string(match[1])
				}
			}
		}
		if strings.HasPrefix(name, "homedir/mail/") {
			info.HasMail = true
			if len(parts) >= 4 {
				mailbox := html.EscapeString(parts[2] + "/" + parts[3])
				if !seenMail[mailbox] {
					info.Mailboxes = append(info.Mailboxes, mailbox)
					seenMail[mailbox] = true
				}
				validMailbox := domainname.Validate(parts[2]) == nil && mailboxLocalPartPattern.MatchString(parts[3])
				address := "invalid archive path: " + mailbox
				if validMailbox {
					address = strings.ToLower(parts[3] + "@" + parts[2])
				}
				entry := mailboxes[address]
				if entry == nil {
					entry = &mailboxInventory{address: address, valid: validMailbox, folders: map[string]bool{}}
					mailboxes[address] = entry
				}
				if validMailbox && len(parts) >= 5 && (parts[4] == "cur" || parts[4] == "new" || parts[4] == "tmp") {
					entry.folders[parts[4]] = true
					if kind == archivesafe.File && len(parts) >= 6 && !strings.HasPrefix(parts[5], ".") {
						entry.messages++
						if entry.bytes <= int64(^uint64(0)>>1)-h.Size {
							entry.bytes += h.Size
						}
					}
				}
			}
		}
		if strings.HasPrefix(name, "userdata/") && kind == archivesafe.File {
			parts := strings.Split(name, "/")
			if len(parts) == 2 && len(userdataFiles) < maxCPMoveUserdataInventoryFiles && h.Size <= maxCPMoveUserdataBytes && userdataBytes <= maxCPMoveUserdataInventory-h.Size {
				data, readErr := io.ReadAll(io.LimitReader(tr, h.Size+1))
				if readErr != nil || int64(len(data)) != h.Size {
					return info, errors.New("could not safely inspect cPanel domain metadata")
				}
				userdataFiles[parts[1]] = data
				userdataBytes += h.Size
			} else if len(parts) == 2 {
				userdataIncomplete = true
			}
		}
		if strings.HasPrefix(name, "dnszones/") && strings.HasSuffix(strings.ToLower(name), ".db") {
			zone := filepath.Base(name)
			zone = strings.ToLower(strings.TrimSuffix(zone, filepath.Ext(zone)))
			// Zone names come from archive file names; report only valid
			// domain names so the evidence never echoes arbitrary text.
			if domainname.Validate(zone) == nil && !seenZones[zone] {
				if len(info.DNSZones) < maxMigrationEvidenceItems {
					info.DNSZones = append(info.DNSZones, zone)
				} else {
					info.DNSZoneOmitted++
				}
				seenZones[zone] = true
			}
		}
		if strings.HasPrefix(name, "ssl/certs/") && kind == archivesafe.File && (strings.HasSuffix(strings.ToLower(name), ".crt") || strings.HasSuffix(strings.ToLower(name), ".pem")) {
			if h.Size > maxCPMoveTLSCertificateBytes {
				if len(info.TLSCertificates) < maxCPMoveTLSCertificates {
					info.TLSCertificates = append(info.TLSCertificates, MigrationTLSCertificate{Status: "invalid", DestinationStatus: "not_imported", Details: "A public certificate file exceeded the inspection size limit and could not be compared."})
				} else {
					info.TLSCertificatesOmitted++
				}
				continue
			}
			certificatePEM, readErr := io.ReadAll(io.LimitReader(tr, maxCPMoveTLSCertificateBytes+1))
			if readErr != nil || int64(len(certificatePEM)) != h.Size {
				return info, errors.New("could not safely inspect source TLS certificate")
			}
			if len(info.TLSCertificates) < maxCPMoveTLSCertificates {
				info.TLSCertificates = append(info.TLSCertificates, inspectCPMoveTLSCertificate(certificatePEM))
			} else {
				info.TLSCertificatesOmitted++
			}
		}
		if strings.HasPrefix(name, "cron/") && kind == archivesafe.File {
			if h.Size > maxCPMoveCronFileBytes {
				return info, errors.New("cPanel cron inventory exceeds the 1 MiB per-file inspection limit")
			}
			if cronInventoryBytes > maxCPMoveCronInventoryBytes-h.Size {
				return info, errors.New("cPanel cron inventory exceeds the 8 MiB total inspection limit")
			}
			cronInventoryBytes += h.Size
			data, readErr := io.ReadAll(io.LimitReader(tr, maxCPMoveCronFileBytes+1))
			if readErr != nil || int64(len(data)) > maxCPMoveCronFileBytes {
				return info, errors.New("could not safely inspect cPanel cron inventory")
			}
			for _, line := range strings.Split(string(data), "\n") {
				line = strings.TrimSpace(line)
				if line == "" || strings.HasPrefix(line, "#") {
					continue
				}
				// Record only the schedule. Commands can contain secrets and are
				// not imported by this workflow.
				schedule, ok := cronSchedule(line)
				if !ok {
					continue
				}
				if len(info.CronSchedules) < maxMigrationEvidenceItems {
					info.CronSchedules = append(info.CronSchedules, schedule)
				} else {
					info.CronOmitted++
				}
			}
		}
	}
	sort.Strings(info.Databases)
	sort.Strings(info.Mailboxes)
	sort.Strings(info.DNSZones)
	sort.Strings(info.CronSchedules)
	for database, version := range databaseVersions {
		family := "MySQL"
		if strings.Contains(strings.ToLower(version), "mariadb") || strings.HasPrefix(version, "10.") && strings.Contains(strings.ToLower(version), "maria") {
			family = "MariaDB"
		}
		info.DatabaseVersions = append(info.DatabaseVersions, MigrationDatabaseVersion{Database: database, SourceVersion: version, SourceFamily: family, Status: "unknown", Details: "Version was read from the SQL dump header; compare server features and SQL mode separately."})
	}
	sort.Slice(info.DatabaseVersions, func(i, j int) bool { return info.DatabaseVersions[i].Database < info.DatabaseVersions[j].Database })
	info.MailboxValidation = buildCPMoveMailboxValidation(mailboxes)
	info.DomainMappings, info.DomainInventoryStatus, info.DomainInventoryDetails = buildCPMoveDomainMappings(info.User, userdataFiles, userdataIncomplete)
	info.ExpandedBytes = total
	if info.Entries == 0 {
		return info, errors.New("backup archive is empty")
	}
	return info, nil
}

func RestoreCPMove(cfg Config, file multipart.File, header *multipart.FileHeader, site SiteCapability, databases bool, ledgers ...*capacityLedger) (ImportResult, error) {
	return RestoreCPMoveContext(context.Background(), cfg, file, header, site, databases, ledgers...)
}

func RestoreCPMoveContext(ctx context.Context, cfg Config, file multipart.File, header *multipart.FileHeader, site SiteCapability, databases bool, ledgers ...*capacityLedger) (ImportResult, error) {
	if err := ctx.Err(); err != nil {
		return ImportResult{}, err
	}
	if file == nil {
		return ImportResult{}, errors.New("cPanel archive is required")
	}
	maxArchiveBytes := cpmoveUploadLimit(cfg)
	if maxArchiveBytes == 0 {
		maxArchiveBytes = cpmoveUploadLimit(LoadConfig())
	}
	if maxArchiveBytes < 1 {
		return ImportResult{}, errors.New("cPanel archive size limit must be positive")
	}
	if header != nil && (header.Size < 0 || header.Size > maxArchiveBytes) {
		return ImportResult{}, fmt.Errorf("cPanel archive exceeds the %d-byte upload limit", maxArchiveBytes)
	}
	if err := os.MkdirAll(cfg.ImportRoot, 0700); err != nil {
		return ImportResult{}, err
	}
	var ledger *capacityLedger
	if len(ledgers) > 0 && ledgers[0] != nil {
		ledger = ledgers[0]
	} else {
		ledger = &capacityLedger{}
	}
	limit := uint64(maxArchiveBytes)
	demandsFor := func(size uint64) []capacityDemand {
		return []capacityDemand{{Path: cfg.ImportRoot, Bytes: size}}
	}
	reservation, err := ledger.reserveProgressive(cfg, "cPanel archive copy", cfg.ImportRoot, limit, demandsFor)
	if err != nil {
		return ImportResult{}, err
	}
	defer reservation.release()
	temp, err := os.CreateTemp(cfg.ImportRoot, "restore-upload-*.tar.gz")
	if err != nil {
		return ImportResult{}, err
	}
	tempPath := temp.Name()
	defer os.Remove(tempPath)
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		temp.Close()
		return ImportResult{}, err
	}
	copyWriter := &cpmoveAdmissionWriter{dst: temp, maxBytes: maxArchiveBytes, reservation: reservation}
	if _, err := io.Copy(copyWriter, &cpmoveContextLimitReader{ctx: ctx, src: file, remaining: maxArchiveBytes + 1}); err != nil {
		temp.Close()
		return ImportResult{}, err
	}
	if err := ctx.Err(); err != nil {
		temp.Close()
		return ImportResult{}, err
	}
	if err := temp.Close(); err != nil {
		return ImportResult{}, err
	}
	return restoreCPMoveArchiveContext(ctx, cfg, tempPath, header, site, databases, ledger)
}

type cpmoveContextLimitReader struct {
	ctx       context.Context
	src       io.Reader
	remaining int64
}

func (r *cpmoveContextLimitReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if r.remaining <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > r.remaining {
		p = p[:r.remaining]
	}
	n, err := r.src.Read(p)
	r.remaining -= int64(n)
	return n, err
}

type cpmoveAdmissionWriter struct {
	dst         io.Writer
	maxBytes    int64
	written     int64
	reservation *capacityReservation
}

func (w *cpmoveAdmissionWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.maxBytes-w.written {
		return 0, fmt.Errorf("cPanel archive exceeds the %d-byte upload limit", w.maxBytes)
	}
	n, err := w.dst.Write(p)
	w.written += int64(n)
	if n > 0 {
		if reserveErr := w.reservation.consume(w.written); reserveErr != nil {
			return n, reserveErr
		}
	}
	return n, err
}

// restoreCPMoveArchiveContext restores from an immutable archive already held
// under ImportRoot. Keeping the durable upload as the extraction source avoids
// copying a large archive into every restore stage.
func restoreCPMoveArchiveContext(ctx context.Context, cfg Config, archive string, header *multipart.FileHeader, site SiteCapability, databases bool, ledgers ...*capacityLedger) (ImportResult, error) {
	return restoreCPMoveArchiveContextWithApp(ctx, cfg, archive, header, site, databases, nil, ledgers...)
}

func restoreCPMoveArchiveContextWithApp(ctx context.Context, cfg Config, archive string, header *multipart.FileHeader, site SiteCapability, databases bool, app *App, ledgers ...*capacityLedger) (result ImportResult, retErr error) {
	if databases {
		var ledger *capacityLedger
		if len(ledgers) > 0 {
			ledger = ledgers[0]
		}
		if err := requireDatabaseRestoreAdmission(cfg, ledger); err != nil {
			return ImportResult{}, err
		}
	}
	if ensureInside(cfg.ImportRoot, archive) != nil {
		return ImportResult{}, errors.New("archive is outside the import root")
	}
	input, _, err := openRegularNoFollow(archive, nil)
	if err != nil {
		return ImportResult{}, err
	}
	archiveInfo, err := inspectCPMove(input, header, cfg.MaxEntries)
	if err != nil {
		input.Close()
		return ImportResult{}, err
	}
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		input.Close()
		return ImportResult{}, err
	}
	ledger := (*capacityLedger)(nil)
	if len(ledgers) > 0 {
		ledger = ledgers[0]
	}
	if app != nil {
		ledger = app.capacityLedger()
	}
	if ledger == nil {
		ledger = &capacityLedger{}
	}
	demands, err := cpmoveCapacityDemands(cfg, archiveInfo.ExpandedBytes, archiveInfo.DatabaseBytes, databases, archiveInfo.pathObjects)
	if err != nil {
		input.Close()
		return ImportResult{}, err
	}
	stageReservation, err := ledger.reserve(cfg, "cPanel restore staging", cfg.ImportRoot, demands)
	if err != nil {
		input.Close()
		return ImportResult{}, err
	}
	defer stageReservation.release()
	randomID, err := randomSecret()
	if err != nil {
		input.Close()
		return ImportResult{}, fmt.Errorf("create import staging ID: %w", err)
	}
	user := site.Site()
	id := time.Now().UTC().Format("20060102-150405") + "-" + user + "-" + randomID[:12]
	stage, stageLock, err := createNamedImportStage(cfg.ImportRoot, id)
	if err != nil {
		input.Close()
		return ImportResult{}, err
	}
	defer func() {
		if err := releaseBackupStageLock(stageLock); err != nil {
			log.Printf("release cPanel import stage lease for %s: %v", id, err)
		}
	}()
	if err = extractCPMoveArchiveReaderContext(ctx, input, stage, archive, cpmoveExtractorLimits(cfg.MaxEntries), stageReservation); err != nil {
		_ = input.Close()
		return ImportResult{}, err
	}
	if err = input.Close(); err != nil {
		return ImportResult{}, fmt.Errorf("close verified cpmove archive: %w", err)
	}
	root, err := cpmoveRoot(stage)
	if err != nil {
		return ImportResult{}, err
	}
	// Restore into a hosting account named after the cPanel user (ADR-0007):
	// the main domain is served from /home/<user>/public_html and addon and
	// subdomains become their own sites beside it. A site that already
	// exists in the legacy layout keeps it.
	db := sitePlacementDB.Load()
	_, legacyErr := existingManagedSiteRoot(cfg.WebRoot, user)
	intoAccount := db != nil && legacyErr != nil
	var plan cpmoveDomainPlan
	var domainInventoryErr error
	placedByJob := false
	if intoAccount {
		if plan, err = planCPMoveDomains(root, user); err != nil {
			return ImportResult{}, fmt.Errorf("read the backup's domains: %w", err)
		}
		main := sitelayout.Placement{Site: user, Account: user, UnixUser: user, Kind: sitelayout.KindMain, Directory: sitelayout.MainDirectory}
		if placedByJob, err = placeSiteInAccount(ctx, cfg, db, main); err != nil {
			return ImportResult{}, fmt.Errorf("place the cPanel account %s in a hosting account: %w", user, err)
		}
	}
	importCommitted := false
	defer func() {
		if placedByJob && !importCommitted {
			if err := unplaceSite(context.WithoutCancel(ctx), cfg, db, user); err != nil {
				log.Printf("forget placement of failed cpmove restore %s: %v", user, err)
			}
		}
	}()
	if !intoAccount {
		plan, domainInventoryErr = planCPMoveDomains(root, user)
	}
	home, err := siteDocRoot(cfg, user)
	if err != nil {
		return ImportResult{}, err
	}
	manager, err := newSiteManagerForConfig(cfg)
	if err != nil {
		return ImportResult{}, fmt.Errorf("initialize site manager: %w", err)
	}
	managerStage, stagingOwner, err := manager.CreateSiteStagingLease(ctx, user, ".stepanel-cpmove-")
	if err != nil {
		return ImportResult{}, fmt.Errorf("create site manager staging tree: %w", err)
	}
	defer func() {
		if err := manager.ReleaseStagingLease(managerStage, stagingOwner); err != nil {
			log.Printf("release cpmove staging lease for %s: %v", user, err)
		}
	}()
	activated := false
	defer func() {
		if !activated {
			logStagingDiscardFailure(managerStage, manager.DiscardStaging(context.Background(), managerStage))
		}
	}()
	txn, err := beginManagedSiteTransaction(ctx, cfg, home, "cpmove.restore", site)
	if err != nil {
		return ImportResult{}, err
	}
	result = ImportResult{User: user, Home: home, StagedAt: stage, RecoveryTransactionID: txn.ID, StartedAt: time.Now().UTC()}
	setMigrationCheckpoint(&result, "archive_validation", "completed", txn.ID, "Archive signature, paths, types, and contents passed inspection before destination mutation.")
	if txn.HadExisting {
		setMigrationCheckpoint(&result, "pre_import_site_snapshot", "available", txn.ID, "The previous site generation was snapshotted before activation. The snapshot is retained under the recovery journal according to host retention policy; this report is not a one-click rollback command.")
		setMigrationCheckpoint(&result, "rollback_boundary", "available", txn.ID, "Automatic compensation is available until the site transaction commits. If the worker fails before commit, its journal records the rollback outcome.")
	} else {
		setMigrationCheckpoint(&result, "pre_import_site_snapshot", "not_needed", txn.ID, "No existing site generation was present to snapshot; a failed import is removed through the recovery journal.")
		setMigrationCheckpoint(&result, "rollback_boundary", "available", txn.ID, "The import is protected by a durable recovery journal until the site transaction commits.")
	}
	committed := false
	defer func() {
		if committed {
			return
		}
		// The operation context may already be cancelled; keep its lease
		// token so the broker accepts the cleanup.
		rollbackErr := txn.cleanupDatabases(context.WithoutCancel(ctx), cfg)
		if rollbackErr != nil {
			log.Printf("defer cpmove database recovery for transaction %s: %v", txn.ID, rollbackErr)
		}
		if err := txn.Rollback(); err != nil {
			rollbackErr = errors.Join(rollbackErr, err)
			log.Printf("defer cpmove filesystem recovery for transaction %s: %v", txn.ID, err)
		}
		if txn.HadExisting {
			if err := siteHelperContext(context.WithoutCancel(ctx), cfg, "seal", user); err != nil {
				log.Printf("defer cpmove site sealing for transaction %s: %v", txn.ID, err)
			}
		}
		if rollbackErr != nil || txn.RecoveryRequired != "" {
			setMigrationCheckpoint(&result, "rollback_boundary", "recovery_required", txn.ID, "Compensation did not fully converge. Keep the recovery journal and follow the operator recovery procedure before retrying.")
		} else {
			setMigrationCheckpoint(&result, "rollback_boundary", "rolled_back", txn.ID, "The failed import was compensated through the durable site recovery transaction.")
		}
	}()
	if err := siteHelperContext(ctx, cfg, "prepare", user); err != nil {
		return result, fmt.Errorf("prepare isolated site: %w", err)
	}
	source := firstExisting(filepath.Join(root, "homedir", "public_html"), filepath.Join(root, "homedir", user, "public_html"))
	if source != "" {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if findings, scanErr := scanPHP(source); scanErr != nil {
			return result, fmt.Errorf("suspicious PHP heuristic scan failed: %w", scanErr)
		} else if len(findings) > 0 {
			return result, fmt.Errorf("restore blocked: suspicious PHP heuristic scan found %d file(s) requiring review", len(findings))
		}
		if err = copyTreeExcludingContext(ctx, source, managerStage, plan.MainExcludes); err != nil {
			return result, err
		}
	}
	if _, err := manager.ActivateStaged(ctx, user, managerStage); err != nil {
		return result, fmt.Errorf("activate cpmove site through manager: %w", err)
	}
	activated = true
	result.FilesRestored = source != ""
	setMigrationCheckpoint(&result, "filesystem_activation", "completed", txn.ID, "The staged site files were activated under the durable recovery transaction.")
	// The transaction journal is already durable before activation.  Keep a
	// process-death boundary here so disposable-host recovery drills can kill
	// the worker after the canonical swap and verify that startup rolls the
	// interrupted import back safely.
	processKillInjection("cpmove", "activate")

	if databases {
		restored, databaseErrors := restoreSQLContext(ctx, cfg, root, user, txn, ledgers...)
		result.DatabasesRestoredTotal, result.DatabaseErrorCount = len(restored), len(databaseErrors)
		result.DatabasesRestored, _ = boundMigrationStrings(restored)
		result.DatabaseErrors, _ = boundMigrationStrings(databaseErrors)
		if result.DatabaseErrorCount > 0 {
			setMigrationCheckpoint(&result, "database_restore", "failed", txn.ID, fmt.Sprintf("Database import reported %d error(s); automatic transaction compensation is being attempted.", result.DatabaseErrorCount))
			return result, fmt.Errorf("database restore completed with %d error(s)", result.DatabaseErrorCount)
		}
		setMigrationCheckpoint(&result, "database_restore", "completed", txn.ID, fmt.Sprintf("Imported %d database(s) into destination-managed identities.", result.DatabasesRestoredTotal))
	} else {
		setMigrationCheckpoint(&result, "database_restore", "skipped", txn.ID, "Database restoration was not selected; source databases were not imported.")
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if cfg.MailRoot != "" {
		mailSource := filepath.Join(root, "homedir", "mail")
		if info, statErr := os.Stat(mailSource); statErr == nil && info.IsDir() {
			txn.MailRoot, err = safePath(cfg.MailRoot, user)
			if err != nil {
				return result, fmt.Errorf("resolve destination mail root: %w", err)
			}
			txn.MailBackup = filepath.Join(txn.dir, "mail-before")
			if existing, destinationErr := os.Lstat(txn.MailRoot); destinationErr == nil {
				if existing.Mode()&os.ModeSymlink != 0 {
					return result, errors.New("destination mail root is a symlink")
				}
				txn.MailExisting = true
				if err := txn.persist(); err != nil {
					return result, fmt.Errorf("record mail recovery state: %w", err)
				}
				if err := os.Rename(txn.MailRoot, txn.MailBackup); err != nil {
					return result, fmt.Errorf("snapshot existing mail: %w", err)
				}
			} else if !errors.Is(destinationErr, os.ErrNotExist) {
				return result, fmt.Errorf("inspect destination mail root: %w", destinationErr)
			} else if err := txn.persist(); err != nil {
				return result, fmt.Errorf("record mail recovery state: %w", err)
			}
		} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			return result, fmt.Errorf("inspect staged mail: %w", statErr)
		}
	}
	result.MailStaged, result.MailboxesStaged, result.MailErrors = restoreMailContext(ctx, cfg, root, user)
	result.MailboxesStagedTotal, result.MailErrorCount = len(result.MailboxesStaged), len(result.MailErrors)
	result.MailboxesStaged, _ = boundMigrationStrings(result.MailboxesStaged)
	result.MailErrors, _ = boundMigrationStrings(result.MailErrors)
	if result.MailErrorCount > 0 {
		setMigrationCheckpoint(&result, "mailbox_stage", "failed", txn.ID, fmt.Sprintf("Mailbox staging reported %d error(s); transaction compensation is being attempted.", result.MailErrorCount))
	} else if result.MailStaged {
		setMigrationCheckpoint(&result, "mailbox_stage", "completed", txn.ID, fmt.Sprintf("Staged %d mailbox(es); delivery, credentials, and DNS remain separate.", result.MailboxesStagedTotal))
	} else {
		setMigrationCheckpoint(&result, "mailbox_stage", "skipped", txn.ID, "No mailbox data was staged by this import.")
	}
	if result.MailErrorCount > 0 {
		return result, fmt.Errorf("mail restore completed with %d error(s)", result.MailErrorCount)
	}
	if err := siteHelperContext(ctx, cfg, "seal", user); err != nil {
		return result, fmt.Errorf("seal isolated site: %w", err)
	}
	if err := txn.Commit(); err != nil {
		return result, fmt.Errorf("commit site recovery transaction: %w", err)
	}
	committed = true
	importCommitted = true
	setMigrationCheckpoint(&result, "rollback_boundary", "committed", txn.ID, "Site recovery journal committed. The prior snapshot is linked to this journal and retained according to host retention policy; no one-click rollback is implied.")
	setMigrationCheckpoint(&result, "recovery_journal", "committed", txn.ID, "Durable site transaction reached its committed state.")
	if intoAccount {
		result.Account, result.MainDomain, result.ParkedDomains = user, plan.MainDomain, plan.Parked
		result.Domains, result.DomainsUnchanged, result.DomainErrors = restoreCPMoveDomainSites(ctx, cfg, db, manager, user, plan)
		result.DomainsImportedTotal, result.DomainErrorCount = len(result.Domains), len(result.DomainErrors)
		unchangedTotal := len(result.DomainsUnchanged)
		result.Domains, _ = boundImportedDomains(result.Domains)
		result.DomainsUnchanged, _ = boundImportedDomains(result.DomainsUnchanged)
		result.DomainErrors, _ = boundMigrationStrings(result.DomainErrors)
		if len(result.DomainErrors) > 0 {
			setMigrationCheckpoint(&result, "domain_routes", "failed", txn.ID, fmt.Sprintf("%d domain route(s) need operator review.", result.DomainErrorCount))
		} else {
			setMigrationCheckpoint(&result, "domain_routes", "completed", txn.ID, fmt.Sprintf("Created %d domain site(s) and left %d already-served domain(s) unchanged; DNS records remain unchanged.", result.DomainsImportedTotal, unchangedTotal))
		}
	} else {
		setMigrationCheckpoint(&result, "domain_routes", "not_reached", txn.ID, "The import used the legacy single-site layout; account domain placement was not run.")
	}
	result.Evidence = buildCPMoveMigrationEvidence(archiveInfo, result, databases, plan, domainInventoryErr)
	result.Compatibility = cpmoveCompatibilityChecks(cfg, archiveInfo)
	result.DatabaseVersions = assessCPMoveDatabaseVersions(cfg, archiveInfo)
	result.DomainMappings = realizedCPMoveDomainMappings(archiveInfo, result)
	result.MailboxValidation = append([]MigrationMailboxValidation(nil), archiveInfo.MailboxValidation...)
	result.DNSCutoverChecklist = cpmoveDNSCutoverChecklist(archiveInfo)
	result.DNSComparisons = cpmoveDNSComparisons(archiveInfo)
	result.TLSCertificates = append([]MigrationTLSCertificate(nil), archiveInfo.TLSCertificates...)
	result.ReportCreatedAt = time.Now().UTC()
	if app != nil && wordpressProofEnabled(cfg, false) {
		proofStarted := time.Now()
		proof, proofErr := app.proveWordPressRestore(ctx, root, archiveInfo.Databases)
		rehearsal := &MigrationRehearsal{CompletedAt: time.Now().UTC(), DurationMS: time.Since(proofStarted).Milliseconds()}
		switch {
		case errors.Is(proofErr, errRecoveryProofUnsupported):
			rehearsal.Status, rehearsal.Details = "unsupported", proofErr.Error()
		case proofErr != nil:
			rehearsal.Status, rehearsal.Details = "failed", "The imported application did not pass its disposable WordPress restore and HTTP proof; inspect the job diagnostics."
		default:
			rehearsal.Status, rehearsal.Checks = "passed", proof.Checks
			rehearsal.Details = "The archive was restored into a disposable site, its database was imported, and the application HTTP checks passed."
		}
		result.Rehearsal = rehearsal
	} else if app != nil {
		result.Rehearsal = &MigrationRehearsal{Status: "skipped", Details: "The built-in WordPress recovery proof is not enabled or its site, database, and web-server helpers are unavailable."}
	}
	if result.Rehearsal == nil {
		setMigrationCheckpoint(&result, "application_rehearsal", "skipped", txn.ID, "No application rehearsal was configured for this import.")
	} else {
		setMigrationCheckpoint(&result, "application_rehearsal", result.Rehearsal.Status, txn.ID, result.Rehearsal.Details)
	}
	applyRehearsalCompatibility(result.Compatibility, result.Rehearsal)
	result.PostMigrationChecks = cpmovePostMigrationChecks(archiveInfo, result)
	result.Components, result.OmittedComponentCount = buildMigrationComponents(archiveInfo, result, databases, nil)
	return result, nil
}
