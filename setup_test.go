package stepanel

import (
	"bytes"
	"encoding/base32"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	setupguide "github.com/cyberducttape/StePanel/internal/setup"
)

func TestSetupHelpIsSuccessful(t *testing.T) {
	var out bytes.Buffer
	err := runSetup([]string{"--help"}, nil, &out, nil, "/path/that/does/not/exist")
	if err != nil {
		t.Fatalf("setup --help returned error: %v", err)
	}
	for _, want := range []string{"Usage of setup:", "where to write the installer settings"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("help output missing %q: %s", want, out.String())
		}
	}
}

type scriptedSetupHost struct{ setupHost }

func (scriptedSetupHost) HashPassword(password string) (string, error) { return "hashed", nil }
func (scriptedSetupHost) VerifyTOTP(_, code string, _ time.Time) bool  { return code == "123456" }
func (scriptedSetupHost) ClockStatus() (setupguide.ClockStatus, error) {
	return setupguide.ClockStatus{Synchronized: true}, nil
}
func (scriptedSetupHost) Hostname() string                 { return "panel.example.org" }
func (scriptedSetupHost) Rclone() bool                     { return true }
func (scriptedSetupHost) RcloneRemotes() ([]string, error) { return []string{"b2:"}, nil }
func (scriptedSetupHost) RcloneConfigFile() (string, error) {
	return "/root/.config/rclone/rclone.conf", nil
}
func (scriptedSetupHost) ConfigureRclone() error { return nil }

// PanelDNS never queries the network in tests: the panel name points here.
func (scriptedSetupHost) PanelDNS(string) (setupguide.DNSReport, error) {
	return setupguide.DNSReport{IPv4: []string{"198.51.100.7"}, ServerIPv4: []string{"198.51.100.7"}}, nil
}
func (scriptedSetupHost) ProbeOffsite(string) error { return nil }
func (scriptedSetupHost) SupportTier(webServer, dbEngine string) (string, error) {
	return "RECOMMENDED BETA PROFILE: Ubuntu 24.04 + " + webServer + " + " + dbEngine, nil
}

// scriptedInput returns a file with one answer per line; non-terminal input
// is read line by line, secrets included.
func scriptedInput(t *testing.T, lines ...string) *os.File {
	t.Helper()
	path := filepath.Join(t.TempDir(), "input")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	return file
}

var defaultSetupAnswers = []string{
	"", "", "", "", "", // DNS mode, hostname, install profile, backup location, username
	"correct horse battery staple", "correct horse battery staple", // password twice
	"123456", "", "", "", "", // TOTP code, skip extras, set up alerts later, decline Git deployments, save
}

func TestSetupWritesPrivateInstallerSettings(t *testing.T) {
	dir := t.TempDir()
	output := filepath.Join(dir, "answers user's.env")
	quotedOutput := shellQuoteCommandArg(output)
	var out bytes.Buffer
	err := runSetup([]string{"--output", output}, scriptedInput(t, defaultSetupAnswers...), &out, scriptedSetupHost{}, filepath.Join(dir, "missing.env"))
	if err != nil {
		t.Fatalf("setup: %v\n%s", err, out.String())
	}
	info, err := os.Stat(output)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("settings mode = %v, want 0600", info.Mode().Perm())
	}
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`STEPANEL_PANEL_HOSTNAME="panel.example.org"`, `STEPANEL_WEBSERVER="caddy"`, `STEPANEL_ADMIN_PASSWORD_HASH="hashed"`, `STEPANEL_OFFSITE_TARGET="b2:stepanel-backups"`, `STEPANEL_BACKUP_ENCRYPTION_KEY="`, `RCLONE_CONFIG="/root/.config/rclone/rclone.conf"`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("settings missing %s", want)
		}
	}
	workingDirectory, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	prefix := "(cd " + shellQuoteCommandArg(workingDirectory) + " && "
	for _, command := range []string{
		prefix + "./scripts/install-guided.sh --config " + quotedOutput + " --dry-run)",
		prefix + "./scripts/install-guided.sh --config " + quotedOutput + ")",
	} {
		if !strings.Contains(out.String(), command) {
			t.Errorf("setup instructions do not include %q:\n%s", command, out.String())
		}
	}
	if strings.Contains(out.String(), "sudo ./install.sh") {
		t.Fatalf("source checkout guidance should give one matching install path:\n%s", out.String())
	}
	if strings.Contains(out.String(), "correct horse") {
		t.Fatalf("transcript:\n%s", out.String())
	}
}

func TestShellQuoteProtectsSetupPaths(t *testing.T) {
	if got, want := shellQuoteCommandArg("/tmp/setup user's.env"), `'/tmp/setup user'\''s.env'`; got != want {
		t.Fatalf("shellQuoteCommandArg = %q, want %q", got, want)
	}
}

func TestSetupRefusesInstalledHost(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "ste-panel.env")
	if err := os.WriteFile(existing, []byte("STEPANEL_X=\"1\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	err := runSetup([]string{"--output", filepath.Join(dir, "answers.env")}, scriptedInput(t, defaultSetupAnswers...), &bytes.Buffer{}, scriptedSetupHost{}, existing)
	if err == nil || !strings.Contains(err.Error(), "already installed") {
		t.Fatalf("err = %v", err)
	}
}

func TestSetupDoesNotReplaceSettingsWithoutForce(t *testing.T) {
	dir := t.TempDir()
	output := filepath.Join(dir, "answers.env")
	if err := os.WriteFile(output, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	err := runSetup([]string{"--output", output}, scriptedInput(t, defaultSetupAnswers...), &bytes.Buffer{}, scriptedSetupHost{}, filepath.Join(dir, "missing.env"))
	if err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("err = %v", err)
	}
	if data, _ := os.ReadFile(output); string(data) != "keep" {
		t.Fatal("existing settings were replaced")
	}
	if err := runSetup([]string{"--output", output, "--force"}, scriptedInput(t, defaultSetupAnswers...), &bytes.Buffer{}, scriptedSetupHost{}, filepath.Join(dir, "missing.env")); err != nil {
		t.Fatal(err)
	}
}

func TestSetupCancellationWithForcePreservesExistingSettings(t *testing.T) {
	dir := t.TempDir()
	output := filepath.Join(dir, "answers.env")
	original := []byte("previous-valid-settings\n")
	if err := os.WriteFile(output, original, 0600); err != nil {
		t.Fatal(err)
	}
	// Stop just before administrator enrollment. An interrupted correction
	// must never replace the last usable configuration with partial data.
	answers := defaultSetupAnswers[:5]
	err := runSetup([]string{"--output", output, "--force"}, scriptedInput(t, answers...), &bytes.Buffer{}, scriptedSetupHost{}, filepath.Join(dir, "missing.env"))
	if err == nil {
		t.Fatal("setup unexpectedly completed with truncated input")
	}
	if !errors.Is(err, setupguide.ErrCancelled) {
		t.Fatalf("truncated input error = %v, want cancellation", err)
	}
	got, readErr := os.ReadFile(output)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(got) != string(original) {
		t.Fatalf("cancelled setup changed saved settings: got %q", got)
	}
}

func TestSetupExistingFileShowsDirectInstallCommand(t *testing.T) {
	dir := t.TempDir()
	output := filepath.Join(dir, "setup answers.env")
	if err := os.WriteFile(output, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	err := runSetup([]string{"--output", output}, nil, &bytes.Buffer{}, scriptedSetupHost{}, filepath.Join(dir, "missing.env"))
	if err == nil {
		t.Fatal("setup accepted an existing output without --force")
	}
	message := err.Error()
	workingDirectory, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"already exists",
		"(cd " + shellQuoteCommandArg(workingDirectory) + " && ./scripts/install-guided.sh --config " + shellQuoteCommandArg(output) + " --dry-run)",
		"(cd " + shellQuoteCommandArg(workingDirectory) + " && ./scripts/install-guided.sh --config " + shellQuoteCommandArg(output) + ")",
		"--force to replace it",
	} {
		if !strings.Contains(message, want) {
			t.Errorf("error message missing %q: %s", want, message)
		}
	}
	if data, err := os.ReadFile(output); err != nil || string(data) != "keep" {
		t.Fatalf("existing file changed: data=%q err=%v", data, err)
	}
}

func TestSetupInstructionsUseMatchingReleaseDirectory(t *testing.T) {
	releaseDir := filepath.Join(t.TempDir(), "StePanel release's")
	if err := os.MkdirAll(releaseDir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"install.sh", "stepanel-root", "stepanelctl"} {
		if err := os.WriteFile(filepath.Join(releaseDir, name), []byte("artifact"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	config := shellQuoteCommandArg(filepath.Join(t.TempDir(), "answers user's.env"))
	description, preview, install := setupInstallCommandsFromContext(config, t.TempDir(), filepath.Join(releaseDir, "stepanel"))
	prefix := "(cd " + shellQuoteCommandArg(releaseDir) + " && sudo ./install.sh --config " + config
	if !strings.Contains(description, "extracted StePanel release directory") {
		t.Fatalf("description = %q", description)
	}
	if preview != prefix+" --dry-run)" || install != prefix+")" {
		t.Fatalf("release commands = %q / %q", preview, install)
	}
}

func TestSetupHostVerifiesTOTPWithOneStepOfDrift(t *testing.T) {
	raw := bytes.Repeat([]byte{7}, 20)
	secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw)
	now := time.Unix(1_800_000_000, 0)
	counter := uint64(now.Unix() / 30)
	host := setupHost{}
	for _, drift := range []int64{-1, 0, 1} {
		if !host.VerifyTOTP(secret, totpCode(raw, uint64(int64(counter)+drift)), now) {
			t.Errorf("code at drift %d rejected", drift)
		}
	}
	if host.VerifyTOTP(secret, totpCode(raw, counter+2), now) || host.VerifyTOTP(secret, totpCode(raw, counter-2), now) {
		t.Error("code two steps away accepted")
	}
	if host.VerifyTOTP("not base32!", "000000", now) {
		t.Error("invalid secret accepted")
	}
}

func TestSetupHostUsesEmbeddedInstallerSupportTierClassifier(t *testing.T) {
	tier, err := (setupHost{}).SupportTier("caddy", "mariadb")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(tier), "caddy") || !strings.Contains(strings.ToLower(tier), "mariadb") ||
		!strings.Contains(strings.ToLower(tier), "beta") {
		t.Fatalf("unexpected support-tier result: %q", tier)
	}
}

func TestSetupHostPreservesSpacesInRcloneConfigPath(t *testing.T) {
	binDir := t.TempDir()
	configPath := filepath.Join(t.TempDir(), "rclone config", "rclone.conf")
	rclone := filepath.Join(binDir, "rclone")
	script := "#!/bin/sh\nprintf 'Configuration file is stored at:\\n%s\\n' \"$RCLONE_TEST_CONFIG\"\n"
	if err := os.WriteFile(rclone, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("RCLONE_TEST_CONFIG", configPath)

	got, err := (setupHost{}).RcloneConfigFile()
	if err != nil {
		t.Fatalf("RcloneConfigFile() error = %v", err)
	}
	if got != configPath {
		t.Fatalf("RcloneConfigFile() = %q, want %q", got, configPath)
	}
}

func TestSetupRefusesLocalFolderBackupRemotes(t *testing.T) {
	dump := func(config string) func() ([]byte, error) {
		return func() ([]byte, error) { return []byte(config), nil }
	}
	const config = `{
		"offsite": {"type": "local"},
		"nas": {"type": "alias", "remote": "/mnt/nas"},
		"b2-alias": {"type": "alias", "remote": "b2:bucket"},
		"b2": {"type": "b2", "account": "x"},
		"sftp": {"type": "sftp", "host": "backup.internal"}
	}`
	for target, refused := range map[string]bool{
		"offsite:/srv/backups": true,
		"nas:stepanel":         true,
		"b2-alias:stepanel":    false,
		"b2:bucket/stepanel":   false,
		"sftp:stepanel":        false,
		"unknown:stepanel":     false,
	} {
		err := refuseLocalFolderRemote(target, dump(config))
		if got := err != nil; got != refused {
			t.Errorf("refuseLocalFolderRemote(%q) = %v, want refused=%v", target, err, refused)
		}
		if target == "offsite:/srv/backups" && err != nil {
			if !strings.Contains(err.Error(), "rclone config` as your administrator account") || strings.Contains(err.Error(), "sudo rclone config") {
				t.Errorf("local-folder guidance does not use the wizard's rclone account: %v", err)
			}
		}
	}
	if err := refuseLocalFolderRemote("offsite:/x", func() ([]byte, error) { return nil, errors.New("no rclone") }); err != nil {
		t.Errorf("unreadable configuration should defer to the access probe, got %v", err)
	}
}
