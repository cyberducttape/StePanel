// Package htaccess translates the common subset of Apache .htaccess
// directives into Caddy directives. It recognizes WordPress-style front
// controller rewrites, simple redirects, and directives Caddy needs no
// equivalent for; anything else is reported as a warning and never
// translated, so an unsupported rule cannot become an unintended route.
package htaccess

import (
	"bufio"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// MaxBytes bounds the .htaccess content Translate accepts.
const MaxBytes = 256 << 10

var redirectSourcePattern = regexp.MustCompile(`^/[A-Za-z0-9._~!$&'()*+,;=:@%/-]*$`)

// Conversion is the result of translating one .htaccess file.
type Conversion struct {
	// CaddyDirectives holds one translated directive per line.
	CaddyDirectives string
	// Warnings names each line that was not translated.
	Warnings []string
	// Supported counts the directives that were translated or need no
	// Caddy equivalent.
	Supported int
}

// Translate converts .htaccess content to Caddy directives.
func Translate(content string) (Conversion, error) {
	result := Conversion{Warnings: []string{}}
	if len(content) > MaxBytes {
		return result, fmt.Errorf(".htaccess content exceeds %d bytes", MaxBytes)
	}
	var directives []string
	conditionFile, conditionDirectory := false, false
	frontControllerAdded := false
	scanner := bufio.NewScanner(strings.NewReader(content))
	scanner.Buffer(make([]byte, 4096), 64<<10)
	lineNumber := 0
	for scanner.Scan() {
		lineNumber++
		raw := strings.TrimSpace(scanner.Text())
		if raw == "" || strings.HasPrefix(raw, "#") {
			continue
		}
		fields := strings.Fields(raw)
		lower := strings.ToLower(raw)
		switch {
		case strings.HasPrefix(lower, "<ifmodule ") && strings.HasSuffix(lower, ">"), lower == "</ifmodule>":
			result.Supported++
		case len(fields) == 2 && strings.EqualFold(fields[0], "RewriteEngine") && strings.EqualFold(fields[1], "On"):
			result.Supported++
		case len(fields) == 2 && strings.EqualFold(fields[0], "RewriteBase") && fields[1] == "/":
			result.Supported++
		case len(fields) == 2 && strings.EqualFold(fields[0], "Options") && fields[1] == "-Indexes":
			// Caddy's file_server does not enable directory browsing by default.
			result.Supported++
		case strings.EqualFold(raw, `RewriteRule .* - [E=HTTP_AUTHORIZATION:%{HTTP:Authorization}]`):
			// Caddy forwards Authorization to PHP-FPM without this Apache workaround.
			result.Supported++
		case len(fields) >= 3 && strings.EqualFold(fields[0], "RewriteCond") && strings.EqualFold(fields[1], "%{REQUEST_FILENAME}") && fields[2] == "!-f":
			conditionFile = true
			result.Supported++
		case len(fields) >= 3 && strings.EqualFold(fields[0], "RewriteCond") && strings.EqualFold(fields[1], "%{REQUEST_FILENAME}") && fields[2] == "!-d":
			conditionDirectory = true
			result.Supported++
		case len(fields) >= 3 && strings.EqualFold(fields[0], "RewriteRule") && (fields[1] == `^index\.php$` || fields[1] == `^index.php$`) && fields[2] == "-" && strings.Contains(strings.ToUpper(strings.Join(fields[3:], " ")), "[L"):
			result.Supported++
			conditionFile, conditionDirectory = false, false
		case len(fields) >= 3 && strings.EqualFold(fields[0], "RewriteRule") && isFrontControllerTarget(fields[2]) && conditionFile && conditionDirectory:
			if !frontControllerAdded {
				directives = append(directives, "try_files {path} {path}/ /index.php?{query}")
				frontControllerAdded = true
			}
			result.Supported++
			conditionFile, conditionDirectory = false, false
		case len(fields) == 3 || len(fields) == 4:
			directive, ok := translateRedirect(fields)
			if ok {
				directives = append(directives, directive)
				result.Supported++
				conditionFile, conditionDirectory = false, false
				continue
			}
			fallthrough
		default:
			result.Warnings = append(result.Warnings, fmt.Sprintf("line %d: unsupported directive %q", lineNumber, truncateHTAccessLine(raw)))
			conditionFile, conditionDirectory = false, false
		}
	}
	if err := scanner.Err(); err != nil {
		return result, fmt.Errorf("scan .htaccess: %w", err)
	}
	result.CaddyDirectives = strings.Join(directives, "\n")
	if result.CaddyDirectives != "" {
		result.CaddyDirectives += "\n"
	}
	return result, nil
}

func isFrontControllerTarget(target string) bool {
	target = strings.SplitN(target, "?", 2)[0]
	return target == "/index.php" || target == "index.php"
}

func translateRedirect(fields []string) (string, bool) {
	if !strings.EqualFold(fields[0], "Redirect") {
		return "", false
	}
	code, source, destination := 302, "", ""
	if len(fields) == 3 {
		source, destination = fields[1], fields[2]
	} else {
		source, destination = fields[2], fields[3]
		switch strings.ToLower(fields[1]) {
		case "permanent":
			code = 301
		case "temp":
			code = 302
		default:
			parsed, err := strconv.Atoi(fields[1])
			if err != nil || parsed < 300 || parsed > 399 {
				return "", false
			}
			code = parsed
		}
	}
	if !redirectSourcePattern.MatchString(source) || !safeRedirectTarget(destination) {
		return "", false
	}
	return fmt.Sprintf("redir %s %s %d", source, destination, code), true
}

func safeRedirectTarget(target string) bool {
	if target == "" || strings.ContainsAny(target, " \t\r\n{}\"") {
		return false
	}
	if strings.HasPrefix(target, "/") {
		if strings.HasPrefix(target, "//") || strings.Contains(target, "#") {
			return false
		}
		return redirectSourcePattern.MatchString(strings.SplitN(target, "?", 2)[0])
	}
	parsed, err := url.Parse(target)
	return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != "" && parsed.User == nil && parsed.Fragment == ""
}

func truncateHTAccessLine(line string) string {
	if len(line) <= 160 {
		return line
	}
	return line[:157] + "..."
}
