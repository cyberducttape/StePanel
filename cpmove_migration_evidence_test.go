package stepanel

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCPMoveMigrationEvidenceNamesSkippedAndUninspectedComponents(t *testing.T) {
	info := CPMoveInfo{
		User: "source-account", HasHome: true, HasMail: true,
		Databases: []string{"wordpress", "analytics"},
		Mailboxes: []string{"example.test/alice"},
		Entries:   42, ExpandedBytes: 1024,
	}
	plan := cpmoveDomainPlan{
		MainDomain:         "example.test",
		Parked:             []string{"www.example.test"},
		InventoryAvailable: true,
		Sites: []cpmoveDomainSite{{
			Domain: "shop.example.test", Source: "/stage/homedir/public_html/shop",
		}},
	}
	result := ImportResult{User: "destination-account", FilesRestored: true}
	evidence := buildCPMoveMigrationEvidence(info, result, false, plan, nil)
	byCategory := make(map[string]MigrationEvidence, len(evidence))
	for _, item := range evidence {
		byCategory[item.Category] = item
	}

	databases := byCategory["databases"]
	if databases.Status != "not_selected" || !slices.Contains(databases.SkippedItems, "wordpress: database restore was not selected") || !slices.Contains(databases.SourceItems, "analytics") {
		t.Fatalf("database evidence = %#v", databases)
	}
	mail := byCategory["mailboxes"]
	if mail.Status != "not_selected" || !slices.Contains(mail.SourceItems, "example.test/alice") {
		t.Fatalf("mail evidence = %#v", mail)
	}
	domains := byCategory["domains"]
	if domains.Status != "not_selected" || len(domains.SkippedItems) != 3 {
		t.Fatalf("domain evidence = %#v", domains)
	}
	for _, category := range []string{"dns", "cron_jobs"} {
		if byCategory[category].Status != "not_inspected" {
			t.Errorf("%s status = %q, want not_inspected", category, byCategory[category].Status)
		}
	}
	if byCategory["account"].ImportedItems[0] != "destination-account" {
		t.Fatalf("account mapping evidence = %#v", byCategory["account"])
	}
}

func TestCPMoveMigrationEvidenceBoundsItemListsAndReportsOmissions(t *testing.T) {
	items := make([]string, maxMigrationEvidenceItems+7)
	for i := range items {
		items[i] = "item"
	}
	evidence := boundMigrationEvidence(MigrationEvidence{SourceItems: items})
	if len(evidence.SourceItems) != maxMigrationEvidenceItems || evidence.OmittedItemCount != 7 {
		t.Fatalf("bounded evidence has %d items and %d omissions", len(evidence.SourceItems), evidence.OmittedItemCount)
	}
}

func TestCPMoveMigrationEvidenceReportsDomainPlacementFailure(t *testing.T) {
	plan := cpmoveDomainPlan{
		InventoryAvailable: true,
		MainDomain:         "example.test",
		Sites:              []cpmoveDomainSite{{Domain: "shop.example.test", Source: "present"}},
	}
	result := ImportResult{
		User: "alice", Account: "alice", MainDomain: "example.test",
		DomainErrors: []string{"shop.example.test: already served by site shop; not overwritten"},
	}
	evidence := buildCPMoveMigrationEvidence(CPMoveInfo{User: "alice"}, result, true, plan, nil)
	for _, item := range evidence {
		if item.Category != "domains" {
			continue
		}
		if item.Status != "partial" || !slices.Contains(item.SkippedItems, result.DomainErrors[0]) {
			t.Fatalf("domain placement evidence = %#v, want partial with the unresolved conflict", item)
		}
		return
	}
	t.Fatal("domain placement evidence is missing")
}

func TestCPMoveMigrationEvidenceTreatsUnchangedPlacementAsComplete(t *testing.T) {
	plan := cpmoveDomainPlan{
		InventoryAvailable: true,
		MainDomain:         "example.test",
		Sites:              []cpmoveDomainSite{{Domain: "shop.example.test", Source: "present"}},
	}
	result := ImportResult{
		User: "alice", Account: "alice", MainDomain: "example.test",
		DomainsUnchanged: []ImportedDomain{{Domain: "shop.example.test", Site: "shop"}},
	}
	evidence := buildCPMoveMigrationEvidence(CPMoveInfo{User: "alice"}, result, true, plan, nil)
	for _, item := range evidence {
		if item.Category != "domains" {
			continue
		}
		if item.Status != "completed" || len(item.SkippedItems) != 0 ||
			!slices.Contains(item.ImportedItems, "shop.example.test (already served by site shop; left unchanged)") {
			t.Fatalf("unchanged domain placement evidence = %#v", item)
		}
		return
	}
	t.Fatal("domain placement evidence is missing")
}

func TestCPMoveMigrationEvidenceReportsUnresolvedSkippedPlacement(t *testing.T) {
	plan := cpmoveDomainPlan{
		InventoryAvailable: true,
		MainDomain:         "example.test",
		Sites:              []cpmoveDomainSite{{Domain: "shop.example.test", Source: "present"}},
	}
	result := ImportResult{User: "alice", Account: "alice", MainDomain: "example.test"}
	evidence := buildCPMoveMigrationEvidence(CPMoveInfo{User: "alice"}, result, true, plan, nil)
	for _, item := range evidence {
		if item.Category != "domains" {
			continue
		}
		if item.Status != "partial" || !slices.Contains(item.SkippedItems, "shop.example.test: domain site was not restored") {
			t.Fatalf("unresolved domain placement evidence = %#v", item)
		}
		return
	}
	t.Fatal("domain placement evidence is missing")
}

func TestCPMoveComponentReportUsesExplicitDispositionForEachItem(t *testing.T) {
	info := CPMoveInfo{User: "source", HasHome: true, Databases: []string{"wpdb"}, Mailboxes: []string{"example.test/alice"}, DNSZones: []string{"example.test"}, CronSchedules: []string{"0 2 * * *"}}
	result := ImportResult{User: "destination", FilesRestored: true, DatabasesRestored: []string{"destination_wpdb"}, MailStaged: true, Domains: []ImportedDomain{{Domain: "shop.example.test", Site: "shop"}}}
	result.Evidence = []MigrationEvidence{{Category: "domains", SourceItems: []string{"shop.example.test"}}}
	components, omitted := buildMigrationComponents(info, result, true, nil)
	if omitted != 0 {
		t.Fatalf("unexpected omitted components: %d", omitted)
	}
	want := map[string]MigrationDisposition{
		"account:source":                      MigrationTransformed,
		"website_files:cPanel home directory": MigrationImported,
		"databases:wpdb":                      MigrationTransformed,
		"mailboxes:example.test/alice":        MigrationStaged,
		"domains:shop.example.test":           MigrationTransformed,
		"dns:example.test":                    MigrationUnsupported,
		"cron_jobs:0 2 * * *":                 MigrationUnsupported,
	}
	for _, component := range components {
		key := component.Category + ":" + component.Source
		if got, ok := want[key]; ok {
			if component.Disposition != got {
				t.Errorf("%s disposition = %q, want %q", key, component.Disposition, got)
			}
			delete(want, key)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing component dispositions: %#v; report %#v", want, components)
	}
	preview := previewCPMoveComponents(info)
	for _, item := range preview {
		if item.Category == "mailboxes" && item.PlannedDisposition != MigrationStaged {
			t.Fatalf("mailbox preview disposition = %q, want staged", item.PlannedDisposition)
		}
	}
	evidence := buildCPMoveMigrationEvidence(info, result, true, cpmoveDomainPlan{}, nil)
	for _, item := range evidence {
		if item.Category == "mailboxes" && item.Disposition != MigrationStaged {
			t.Fatalf("staged mailbox evidence disposition = %q, want staged", item.Disposition)
		}
	}
}

func TestCPMoveCompatibilityFlagsUnsupportedDatabaseEngineAndCutover(t *testing.T) {
	checks := cpmoveCompatibilityChecks(Config{DBEngine: "postgresql"}, CPMoveInfo{Entries: 4, ExpandedBytes: 1024, Databases: []string{"wpdb"}, DNSZones: []string{"example.test"}})
	byName := make(map[string]MigrationCheck, len(checks))
	for _, check := range checks {
		byName[check.Name] = check
	}
	if byName["Database engine"].Status != "blocked" || byName["DNS and scheduled tasks"].Status != "warning" || byName["Application compatibility"].Status != "unknown" {
		t.Fatalf("compatibility checks = %#v", checks)
	}
}

func TestCPMoveTLSInspectionReportsPublicMetadataOnly(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	notAfter := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(42),
		Subject:      pkix.Name{CommonName: "example.test"},
		DNSNames:     []string{"example.test", "www.example.test", "*.shop.example.test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	got := inspectCPMoveTLSCertificate(data)
	if got.Status != "valid" || got.DestinationStatus != "not_imported" || !got.NotAfter.Equal(notAfter) {
		t.Fatalf("certificate evidence = %+v", got)
	}
	if strings.Join(got.Domains, ",") != "*.shop.example.test,example.test,www.example.test" {
		t.Fatalf("certificate names = %v", got.Domains)
	}
	if len(got.FingerprintSHA256) != 64 || strings.Contains(got.Details, string(data)) {
		t.Fatalf("public metadata missing or PEM leaked: %+v", got)
	}

	invalid := inspectCPMoveTLSCertificate([]byte("private key material must not parse"))
	if invalid.Status != "invalid" || invalid.DestinationStatus != "not_imported" {
		t.Fatalf("invalid certificate evidence = %+v", invalid)
	}
}

func TestCPMovePlanExposesUncomparedDNSAndRollbackBoundaries(t *testing.T) {
	dns := cpmoveDNSComparisons(CPMoveInfo{DNSZones: []string{"example.test"}})
	if len(dns) != 1 || dns[0].SourceStatus != "archive_zone_found" || dns[0].DestinationStatus != "not_compared" {
		t.Fatalf("DNS comparison overclaims evidence: %+v", dns)
	}
	var result ImportResult
	setMigrationCheckpoint(&result, "rollback_boundary", "available", "journal-123", "snapshot recorded")
	setMigrationCheckpoint(&result, "rollback_boundary", "committed", "journal-123", "journal committed")
	if len(result.RollbackCheckpoints) != 1 || result.RollbackCheckpoints[0].Status != "committed" || result.RollbackCheckpoints[0].JournalID != "journal-123" {
		t.Fatalf("checkpoint update is not stable: %+v", result.RollbackCheckpoints)
	}
}

func TestFailedCPMoveDoesNotClaimRolledBackDataWasImported(t *testing.T) {
	info := CPMoveInfo{User: "alice", HasHome: true, Databases: []string{"wp"}, Mailboxes: []string{"example.test/alice"}}
	result := ImportResult{User: "alice", FilesRestored: true, DatabasesRestored: []string{"alice_wp"}, MailStaged: true}
	components, omitted := buildMigrationComponents(info, result, true, errors.New("injected post-activation failure"))
	if omitted != 0 {
		t.Fatalf("unexpected omitted components: %d", omitted)
	}
	for _, component := range components {
		if component.Category == "website_files" || component.Category == "databases" || component.Category == "mailboxes" {
			if component.Disposition != MigrationFailed {
				t.Errorf("%s disposition = %q after failed import, want failed", component.Category, component.Disposition)
			}
		}
	}
}

func TestCPMoveMailboxStagingFailureIsNotReportedAsSkipped(t *testing.T) {
	info := CPMoveInfo{User: "alice", Mailboxes: []string{"example.test/alice"}, HasMail: true}
	result := ImportResult{User: "alice", MailErrors: []string{"copy mailbox data: /private/source/path: permission denied"}}
	components, _ := buildMigrationComponents(info, result, false, nil)
	foundComponent := false
	for _, item := range components {
		if item.Category != "mailboxes" {
			continue
		}
		foundComponent = true
		if item.Disposition != MigrationFailed {
			t.Errorf("mailbox failure disposition = %q, want failed", item.Disposition)
		}
		if strings.Contains(item.Details, "/private/source/path") {
			t.Errorf("raw mailbox helper error leaked into report: %q", item.Details)
		}
	}
	if !foundComponent {
		t.Fatal("mailbox failure component missing")
	}
	evidence := buildCPMoveMigrationEvidence(info, result, false, cpmoveDomainPlan{}, nil)
	for _, item := range evidence {
		if item.Category == "mailboxes" {
			if item.Status != "partial" || item.Disposition != MigrationFailed {
				t.Fatalf("mailbox failure evidence = status %q disposition %q, want partial/failed", item.Status, item.Disposition)
			}
			if strings.Contains(item.Details, "/private/source/path") {
				t.Errorf("raw mailbox helper error leaked into evidence: %q", item.Details)
			}
			return
		}
	}
	t.Fatal("mailbox failure evidence missing")
}

func TestCPMoveMailboxEvidenceDoesNotInventStagedMail(t *testing.T) {
	for _, tc := range []struct {
		name string
		info CPMoveInfo
	}{
		{name: "website only archive", info: CPMoveInfo{HasHome: true}},
		{name: "website and database archive", info: CPMoveInfo{HasHome: true, Databases: []string{"wp"}}},
		{name: "empty mail directory", info: CPMoveInfo{HasMail: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			evidence := buildCPMoveMigrationEvidence(tc.info, ImportResult{FilesRestored: true}, false, cpmoveDomainPlan{}, nil)
			for _, item := range evidence {
				if item.Category == "mailboxes" {
					if item.Disposition == MigrationStaged {
						t.Fatalf("mail evidence falsely reports staged data: %+v", item)
					}
					if !tc.info.HasMail && item.Status != "not_present" {
						t.Fatalf("mail evidence status = %q, want not_present", item.Status)
					}
					if tc.info.HasMail && item.Status != "not_inspected" {
						t.Fatalf("mail evidence status = %q, want not_inspected", item.Status)
					}
					return
				}
			}
			t.Fatal("mail evidence missing")
		})
	}
}

func TestCPMoveOmittedComponentsPreserveMixedDispositions(t *testing.T) {
	info := CPMoveInfo{Mailboxes: make([]string, maxMigrationEvidenceItems+4)}
	for i := range info.Mailboxes {
		info.Mailboxes[i] = fmt.Sprintf("example.test/user-%04d", i)
	}
	staged := append([]string(nil), info.Mailboxes[:maxMigrationEvidenceItems+1]...)
	result := ImportResult{MailStaged: true, MailboxesStaged: staged, MailErrors: []string{"one mailbox failed"}}
	components, omitted := buildMigrationComponents(info, result, true, nil)
	if omitted != 4 {
		t.Fatalf("omitted count = %d, want 4", omitted)
	}
	var stagedSummary, failedSummary int
	for _, item := range components {
		if item.Category != "mailboxes" || !strings.Contains(item.Source, "additional items") {
			continue
		}
		switch item.Disposition {
		case MigrationStaged:
			stagedSummary++
		case MigrationFailed:
			failedSummary++
		}
	}
	if stagedSummary != 1 || failedSummary != 1 {
		t.Fatalf("omitted mailbox dispositions: staged=%d failed=%d, components=%+v", stagedSummary, failedSummary, components)
	}
}

func TestCPMovePostMigrationChecksPrioritizeMailboxFailure(t *testing.T) {
	checks := cpmovePostMigrationChecks(CPMoveInfo{}, ImportResult{MailErrorCount: 1})
	for _, check := range checks {
		if check.Name == "Mailbox delivery" && check.Status != "blocked" {
			t.Fatalf("mailbox check = %+v, want blocked after staging failure", check)
		}
	}
}

func TestCPMovePreviewAndReportBoundLargeComponentInventories(t *testing.T) {
	info := CPMoveInfo{Databases: make([]string, maxMigrationEvidenceItems+12)}
	for i := range info.Databases {
		info.Databases[i] = fmt.Sprintf("db_%03d", i)
	}
	preview := previewCPMoveComponents(info)
	if len(preview) != maxMigrationEvidenceItems+2 {
		t.Fatalf("preview has %d entries, want bounded database rows plus file summary", len(preview))
	}
	result := ImportResult{User: "alice", DatabasesRestored: append([]string(nil), info.Databases...)}
	components, omitted := buildMigrationComponents(info, result, true, nil)
	if omitted != 12 {
		t.Fatalf("omitted components = %d, want 12", omitted)
	}
	databaseRows, summaries := 0, 0
	for _, component := range components {
		if component.Category != "databases" {
			continue
		}
		if strings.Contains(component.Source, "additional items") {
			summaries++
			if component.Disposition != MigrationTransformed {
				t.Errorf("omitted database summary disposition = %q", component.Disposition)
			}
		} else {
			databaseRows++
		}
	}
	if databaseRows != maxMigrationEvidenceItems || summaries != 1 {
		t.Fatalf("database report rows=%d summaries=%d", databaseRows, summaries)
	}
}

func TestCronScheduleReportsOnlyScheduleSyntax(t *testing.T) {
	cases := map[string]string{
		"*/5 * * * * /usr/bin/php cron.php":            "*/5 * * * *",
		"0 3 * jan,feb mon-fri wget -q https://x":      "0 3 * jan,feb mon-fri",
		"@daily /home/alice/backup.sh":                 "@daily",
		"MAILTO=alice@example.test":                    "",
		"export DB_PASSWORD=secret now run the script": "",
		"echo foo bar baz qux secret-token":            "",
		"curl -s https://user:pass@example.test/x y z": "",
		"@reboot":                     "",
		"@sometimes /bin/true":        "",
		"5 4 * * sun":                 "",
		"0 0 1 1 1 2 3 4 /bin/true x": "0 0 1 1 1",
	}
	for line, want := range cases {
		got, ok := cronSchedule(line)
		if want == "" {
			if ok {
				t.Errorf("cronSchedule(%q) = %q, want rejection", line, got)
			}
			continue
		}
		if !ok || got != want {
			t.Errorf("cronSchedule(%q) = %q, %v; want %q", line, got, ok, want)
		}
	}
}
