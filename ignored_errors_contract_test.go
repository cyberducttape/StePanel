package stepanel

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// durableOSFunctions create or change persistent filesystem state; CLAUDE.md
// requires their errors to be checked. os.Remove and os.RemoveAll are left
// out: in this codebase they overwhelmingly delete temporary files on an
// already-failing path, while canonical deletions go through SiteManager and
// the root broker with checked errors.
var durableOSFunctions = map[string]bool{
	"Mkdir": true, "MkdirAll": true, "WriteFile": true, "Rename": true,
	"Chmod": true, "Chown": true, "Lchown": true, "Link": true, "Symlink": true,
	"Truncate": true,
}

// durableMethods persist or commit state when called on files, roots,
// transactions, or databases.
var durableMethods = map[string]bool{
	"Sync": true, "Commit": true, "Truncate": true, "Chmod": true, "Chown": true,
	"Exec": true, "ExecContext": true, "WriteFile": true, "Rename": true,
	"MkdirAll": true, "Mkdir": true,
}

const bestEffortMarker = "best-effort:"

// TestDurableMutationErrorsAreChecked fails when production code discards the
// error from a durable filesystem or database mutation, either as a bare call
// statement or by assigning every result to "_". Intentional cleanup on an
// already-failing path must say why with a "// best-effort: <reason>" comment
// on the same or the preceding line, so every exception is reviewable.
func TestDurableMutationErrorsAreChecked(t *testing.T) {
	paths, err := durableGoSourcePaths(".")
	if err != nil {
		t.Fatal(err)
	}
	var violations []string
	for _, path := range paths {
		fileSet := token.NewFileSet()
		file, err := parser.ParseFile(fileSet, path, nil, parser.ParseComments)
		if err != nil {
			t.Fatalf("parse tracked Go source %s: %v", path, err)
		}
		justified := map[int]bool{}
		for _, group := range file.Comments {
			for _, comment := range group.List {
				if text := strings.TrimSpace(strings.TrimPrefix(comment.Text, "//")); strings.HasPrefix(text, bestEffortMarker) && len(strings.TrimSpace(strings.TrimPrefix(text, bestEffortMarker))) > 0 {
					justified[fileSet.Position(comment.Slash).Line] = true
				}
			}
		}
		report := func(call *ast.CallExpr) {
			name, durable := durableCallName(call)
			if !durable {
				return
			}
			line := fileSet.Position(call.Pos()).Line
			if justified[line] || justified[line-1] {
				return
			}
			violations = append(violations, fileSet.Position(call.Pos()).String()+": "+name)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch statement := node.(type) {
			case *ast.ExprStmt:
				if call, ok := statement.X.(*ast.CallExpr); ok {
					report(call)
				}
			case *ast.AssignStmt:
				if len(statement.Rhs) != 1 || !allBlank(statement.Lhs) {
					return true
				}
				if call, ok := statement.Rhs[0].(*ast.CallExpr); ok {
					report(call)
				}
			}
			return true
		})
	}
	if len(violations) > 0 {
		t.Fatalf("durable mutation errors are discarded; check them, or justify cleanup with %q:\n  %s", "// "+bestEffortMarker+" <reason>", strings.Join(violations, "\n  "))
	}
}

// durableGoSourcePaths limits the contract to repository source. In a Git
// checkout, untracked scratch files must not change the result of a source
// audit. Source archives without repository metadata use a filesystem walk.
func durableGoSourcePaths(root string) ([]string, error) {
	metadata := filepath.Join(root, ".git")
	if _, err := os.Lstat(metadata); err == nil {
		repoRoot, err := runDurableAuditGit(root, "rev-parse", "--show-toplevel")
		if err != nil {
			return nil, err
		}
		absRoot, err := filepath.Abs(root)
		if err != nil {
			return nil, err
		}
		if resolved, resolveErr := filepath.EvalSymlinks(absRoot); resolveErr == nil {
			absRoot = resolved
		}
		repoRootPath := strings.TrimSuffix(string(repoRoot), "\n")
		if filepath.Clean(repoRootPath) != filepath.Clean(absRoot) {
			return nil, fmt.Errorf("refusing Git source audit for %s: Git selected ancestor repository %s", absRoot, repoRootPath)
		}
		output, err := runDurableAuditGit(root, "ls-files", "-z", "--", "*.go")
		if err != nil {
			return nil, err
		}
		var paths []string
		for _, path := range strings.Split(string(output), "\x00") {
			if path == "" || strings.HasSuffix(path, "_test.go") || excludedDurableSourcePath(path) {
				continue
			}
			fullPath := filepath.Join(root, filepath.FromSlash(path))
			if _, statErr := os.Stat(fullPath); os.IsNotExist(statErr) {
				continue
			} else if statErr != nil {
				return nil, fmt.Errorf("inspect tracked Go source %s: %w", fullPath, statErr)
			}
			paths = append(paths, fullPath)
		}
		return paths, nil
	} else if !os.IsNotExist(err) {
		return nil, err
	}

	var paths []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if path != root && excludedDurableSourcePath(entry.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
			paths = append(paths, path)
		}
		return nil
	})
	return paths, err
}

func runDurableAuditGit(root string, args ...string) ([]byte, error) {
	cleanArgs := append([]string{"-C", root}, args...)
	command := exec.Command("git", cleanArgs...)
	command.Env = durableAuditGitEnvironment()
	var stderr strings.Builder
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s in %s: %w: %s", strings.Join(args, " "), root, err, strings.TrimSpace(stderr.String()))
	}
	return output, nil
}

func durableAuditGitEnvironment() []string {
	env := os.Environ()
	clean := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "GIT_") || key == "LC_ALL" {
			continue
		}
		clean = append(clean, entry)
	}
	clean = append(clean, "LC_ALL=C")
	return clean
}

func excludedDurableSourcePath(path string) bool {
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		switch part {
		case "node_modules", "testdata", ".git", "sdk", "vendor":
			return true
		}
	}
	return false
}

func TestDurableGoSourcePathsIgnoreUntrackedGoFiles(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is required for the tracked-source fixture")
	}
	root := filepath.Join(t.TempDir(), " checkout ")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := runDurableAuditGit(root, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	tracked := filepath.Join(root, "tracked.go")
	if err := os.WriteFile(tracked, []byte("package fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runDurableAuditGit(root, "add", "tracked.go"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "untracked.go"), []byte("not valid Go"), 0o600); err != nil {
		t.Fatal(err)
	}
	paths, err := durableGoSourcePaths(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 1 || paths[0] != tracked {
		t.Fatalf("durable source audit paths = %v, want only tracked source %s", paths, tracked)
	}
	if err := os.Remove(tracked); err != nil {
		t.Fatal(err)
	}
	paths, err = durableGoSourcePaths(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 0 {
		t.Fatalf("deleted tracked source was passed to audit: %v", paths)
	}
}

func TestDurableAuditGitIgnoresInheritedRepositoryOverridesAndReportsStderr(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is required for the repository-isolation fixture")
	}
	root := t.TempDir()
	if _, err := runDurableAuditGit(root, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	tracked := filepath.Join(root, "tracked.go")
	if err := os.WriteFile(tracked, []byte("package fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runDurableAuditGit(root, "add", "tracked.go"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_DIR", filepath.Join(t.TempDir(), "other.git"))
	t.Setenv("GIT_WORK_TREE", t.TempDir())
	t.Setenv("GIT_INDEX_FILE", filepath.Join(t.TempDir(), "other.index"))
	t.Setenv("GIT_NOGLOB_PATHSPECS", "1")
	t.Setenv("LC_ALL", "fr_FR.UTF-8")
	paths, err := durableGoSourcePaths(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 1 || paths[0] != tracked {
		t.Fatalf("inherited Git environment changed audit paths: %v", paths)
	}

	broken := t.TempDir()
	if err := os.Mkdir(filepath.Join(broken, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := durableGoSourcePaths(broken); err == nil ||
		(!strings.Contains(err.Error(), "fatal:") && !strings.Contains(err.Error(), "ancestor repository")) ||
		!strings.Contains(err.Error(), broken) {
		t.Fatalf("Git failure did not include checkout path and stderr: %v", err)
	}
}

func TestDurableGoSourcePathsWalkSourceArchivesWithoutGit(t *testing.T) {
	root := t.TempDir()
	for path, contents := range map[string]string{
		"nested/source.go": "package fixture\n",
		"sdk/generated.go": "package generated\n",
	} {
		fullPath := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(fullPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fullPath, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	paths, err := durableGoSourcePaths(root)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(root, "nested", "source.go")
	if len(paths) != 1 || paths[0] != want {
		t.Fatalf("source archive paths = %v, want %s", paths, want)
	}
}

func TestDurableGoSourcePathsRejectAncestorRepository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is required for the ancestor-repository fixture")
	}
	parent := t.TempDir()
	if _, err := runDurableAuditGit(parent, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(parent, "checkout")
	if err := os.Mkdir(child, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(parent, "missing-gitdir"), filepath.Join(child, ".git")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(child, "parent-only.go"), []byte("package fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runDurableAuditGit(parent, "add", "checkout/parent-only.go"); err != nil {
		t.Fatal(err)
	}
	paths, err := durableGoSourcePaths(child)
	if err == nil || !strings.Contains(err.Error(), "ancestor repository") {
		t.Fatalf("ancestor repository was not rejected: paths=%v err=%v", paths, err)
	}
}

func durableCallName(call *ast.CallExpr) (string, bool) {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	if pkg, ok := selector.X.(*ast.Ident); ok && pkg.Name == "os" {
		return "os." + selector.Sel.Name, durableOSFunctions[selector.Sel.Name]
	}
	return "." + selector.Sel.Name, durableMethods[selector.Sel.Name]
}

func allBlank(expressions []ast.Expr) bool {
	for _, expression := range expressions {
		if ident, ok := expression.(*ast.Ident); !ok || ident.Name != "_" {
			return false
		}
	}
	return true
}
