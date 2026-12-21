package htaccess

import (
	"strings"
	"testing"
)

const wordpressHTAccess = `<IfModule mod_rewrite.c>
RewriteEngine On
RewriteBase /
RewriteRule ^index\.php$ - [L]
RewriteCond %{REQUEST_FILENAME} !-f
RewriteCond %{REQUEST_FILENAME} !-d
RewriteRule . /index.php [L]
</IfModule>`

func TestTranslateWordPressAndRedirect(t *testing.T) {
	conversion, err := Translate(wordpressHTAccess + "\nRedirect permanent /old https://example.test/new\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(conversion.Warnings) != 0 || !strings.Contains(conversion.CaddyDirectives, "try_files {path}") || !strings.Contains(conversion.CaddyDirectives, "redir /old https://example.test/new 301") {
		t.Fatalf("conversion = %#v", conversion)
	}
	if conversion.Supported != 9 {
		t.Fatalf("supported = %d, want 9", conversion.Supported)
	}
}

func TestTranslateReportsUnsupportedDirectives(t *testing.T) {
	conversion, err := Translate("AllowOverride All\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(conversion.Warnings) != 1 || conversion.Supported != 0 || conversion.CaddyDirectives != "" {
		t.Fatalf("conversion = %#v", conversion)
	}
	if !strings.HasPrefix(conversion.Warnings[0], "line 1: unsupported directive") {
		t.Fatalf("warning = %q", conversion.Warnings[0])
	}
}

func TestTranslateRejectsAmbiguousRedirectTargets(t *testing.T) {
	for _, target := range []string{
		"//evil.example/path",
		"/safe#caddy-comment",
		"https://example.test/path#fragment",
		"https://user:pass@example.test/",
		"ftp://example.test/file",
		"https:///no-host",
		"/path{placeholder}",
		`/quote"d`,
		"relative/path",
	} {
		conversion, err := Translate("Redirect /old " + target + "\n")
		if err != nil {
			t.Fatal(err)
		}
		if len(conversion.Warnings) != 1 || conversion.CaddyDirectives != "" {
			t.Fatalf("target %q conversion = %#v", target, conversion)
		}
	}
}

func TestTranslateRedirectStatusCodes(t *testing.T) {
	for line, want := range map[string]string{
		"Redirect /a /b":                       "redir /a /b 302\n",
		"Redirect temp /a /b":                  "redir /a /b 302\n",
		"Redirect permanent /a /b?x=1":         "redir /a /b?x=1 301\n",
		"Redirect 307 /a https://example.test": "redir /a https://example.test 307\n",
		"redirect PERMANENT /a /b":             "redir /a /b 301\n",
	} {
		conversion, err := Translate(line + "\n")
		if err != nil {
			t.Fatal(err)
		}
		if conversion.CaddyDirectives != want || len(conversion.Warnings) != 0 {
			t.Errorf("%q = %#v, want %q", line, conversion, want)
		}
	}
	for _, line := range []string{"Redirect 200 /a /b", "Redirect 404 /a /b", "Redirect gone /a /b", "Redirect /a b /c", "Redirect relative /b", "RewriteRule ^a$ /b [R=301]"} {
		conversion, err := Translate(line + "\n")
		if err != nil {
			t.Fatal(err)
		}
		if conversion.CaddyDirectives != "" || len(conversion.Warnings) != 1 {
			t.Errorf("%q should be refused: %#v", line, conversion)
		}
	}
}

func TestTranslateFrontControllerNeedsBothConditions(t *testing.T) {
	// The file condition alone does not make a front controller: the rule
	// is refused rather than routing directories to PHP.
	conversion, err := Translate("RewriteCond %{REQUEST_FILENAME} !-f\nRewriteRule . /index.php [L]\n")
	if err != nil {
		t.Fatal(err)
	}
	if conversion.CaddyDirectives != "" || len(conversion.Warnings) != 1 {
		t.Fatalf("conversion = %#v", conversion)
	}
	// An unrelated directive between the conditions and the rule resets them.
	conversion, err = Translate("RewriteCond %{REQUEST_FILENAME} !-f\nRewriteCond %{REQUEST_FILENAME} !-d\nHeader set X-Test 1\nRewriteRule . /index.php [L]\n")
	if err != nil {
		t.Fatal(err)
	}
	if conversion.CaddyDirectives != "" || len(conversion.Warnings) != 2 {
		t.Fatalf("conversion = %#v", conversion)
	}
}

func TestTranslateEmitsOneFrontControllerAndSkipsComments(t *testing.T) {
	content := "# comment\n\n" + wordpressHTAccess + "\n" + wordpressHTAccess + "\nOptions -Indexes\nRewriteRule .* - [E=HTTP_AUTHORIZATION:%{HTTP:Authorization}]\nRewriteCond %{REQUEST_FILENAME} !-f\nRewriteCond %{REQUEST_FILENAME} !-d\nRewriteRule ^ index.php [QSA,L]\n"
	conversion, err := Translate(content)
	if err != nil {
		t.Fatal(err)
	}
	if conversion.CaddyDirectives != "try_files {path} {path}/ /index.php?{query}\n" || len(conversion.Warnings) != 0 {
		t.Fatalf("conversion = %#v", conversion)
	}
}

func TestTranslateBoundsInput(t *testing.T) {
	if _, err := Translate(strings.Repeat("#", MaxBytes+1)); err == nil {
		t.Fatal("oversized content was accepted")
	}
	if _, err := Translate("Header " + strings.Repeat("x", 70<<10) + "\n"); err == nil {
		t.Fatal("a line beyond the scanner limit was accepted")
	}
	conversion, err := Translate("Header " + strings.Repeat("x", 300) + "\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(conversion.Warnings) != 1 || !strings.HasSuffix(conversion.Warnings[0], `..."`) || len(conversion.Warnings[0]) > 200 {
		t.Fatalf("long line warning = %q", conversion.Warnings)
	}
}

// Only rules that try_files reproduces exactly are translated; the rest are
// reported for manual review rather than silently routed to index.php.
func TestTranslateFrontControllerAllowlist(t *testing.T) {
	const conditions = "RewriteEngine On\nRewriteCond %{REQUEST_FILENAME} !-f\nRewriteCond %{REQUEST_FILENAME} !-d\n"
	const tryFiles = "try_files {path} {path}/ /index.php?{query}\n"
	for _, test := range []struct {
		name       string
		rule       string
		translated bool
	}{
		{name: "WordPress", rule: "RewriteRule . /index.php [L]", translated: true},
		{name: "Laravel and Drupal", rule: "RewriteRule ^ index.php [L]", translated: true},
		{name: "Joomla", rule: "RewriteRule .* index.php [L]", translated: true},
		{name: "Symfony style", rule: "RewriteRule ^(.*)$ index.php [QSA,L]", translated: true},
		{name: "END flag", rule: "RewriteRule ^ /index.php [END]", translated: true},
		{name: "path prefix", rule: "RewriteRule ^blog/(.*)$ index.php?article=$1 [L,QSA]"},
		{name: "replacement query", rule: "RewriteRule ^ index.php?route=home [L]"},
		{name: "backreference in path info", rule: "RewriteRule ^(.*)$ index.php/$1 [L]"},
		{name: "query backreference", rule: "RewriteRule ^(.*)$ index.php?q=$1 [L,QSA]"},
		{name: "redirect flag", rule: "RewriteRule ^ index.php [R=301,L]"},
		{name: "no last flag", rule: "RewriteRule ^ index.php"},
		{name: "other script", rule: "RewriteRule ^ app.php [L]"},
		{name: "case-insensitive flag", rule: "RewriteRule ^ index.php [NC,L]"},
	} {
		t.Run(test.name, func(t *testing.T) {
			conversion, err := Translate(conditions + test.rule + "\n")
			if err != nil {
				t.Fatal(err)
			}
			if test.translated {
				if conversion.CaddyDirectives != tryFiles || len(conversion.Warnings) != 0 {
					t.Fatalf("conversion = %#v, want a translated front controller", conversion)
				}
				return
			}
			if conversion.CaddyDirectives != "" || len(conversion.Warnings) != 1 || !strings.Contains(conversion.Warnings[0], "line 4") {
				t.Fatalf("conversion = %#v, want the rule reported for review", conversion)
			}
		})
	}
}
