package testhome_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/configsource"
	"github.com/Git-on-my-level/hostctl/internal/lock"
	"github.com/Git-on-my-level/hostctl/internal/maintenance"
	"github.com/Git-on-my-level/hostctl/internal/testhome"
)

func TestMain(m *testing.M) { testhome.Main(m) }

const importPath = "github.com/Git-on-my-level/hostctl/internal/testhome"

// TestStateResolvesUnderThrowawayHome is the direct proof that a test binary
// using testhome.Main cannot reach the real runtime directory, config-source
// checkout or maintenance receipt.
func TestStateResolvesUnderThrowawayHome(t *testing.T) {
	home := os.Getenv("HOME")
	if !strings.HasPrefix(filepath.Base(home), testhome.Prefix) {
		t.Fatalf("HOME = %q, want a %s* throwaway directory", home, testhome.Prefix)
	}
	if resolved, err := filepath.EvalSymlinks(home); err != nil || resolved != home {
		t.Fatalf("HOME %q is not a resolved path (%q, %v)", home, resolved, err)
	}
	runtimeDir, err := lock.RuntimeDir()
	if err != nil {
		t.Fatalf("RuntimeDir: %v", err)
	}
	sources, err := configsource.DefaultPaths()
	if err != nil {
		t.Fatalf("DefaultPaths: %v", err)
	}
	store, err := maintenance.DefaultStore()
	if err != nil {
		t.Fatalf("DefaultStore: %v", err)
	}
	var account string
	if current, err := user.Current(); err == nil {
		account = current.HomeDir
	}
	for name, path := range map[string]string{
		"runtime dir":         runtimeDir,
		"config-source base":  sources.Base,
		"maintenance receipt": store.Path,
		"storage lock":        store.LockPath,
	} {
		if !within(home, path) {
			t.Errorf("%s %q is outside the throwaway home %q", name, path, home)
		}
		if account != "" && account != "/" && !within(account, home) && within(account, path) {
			t.Errorf("%s %q resolves under the account's real home %q", name, path, account)
		}
	}
	for _, name := range []string{"GOCACHE", "GOMODCACHE", "GOPATH"} {
		if value := os.Getenv(name); value == "" || within(home, value) {
			t.Errorf("%s = %q, want the toolchain's own location outside the throwaway home", name, value)
		}
	}
}

func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// TestEveryTestPackageUsesTestHome makes forgetting the isolation impossible:
// every directory in the module that holds _test.go files must declare a
// TestMain that calls testhome.Main. The rule covers every test package rather
// than only those that import a home-resolving package today, because state is
// also reached indirectly (git reading ~/.gitconfig, a built binary inheriting
// HOME) and a dependency can start resolving home without the test changing.
func TestEveryTestPackageUsesTestHome(t *testing.T) {
	root := moduleRoot(t)
	dirs := map[string][]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := entry.Name()
		if entry.IsDir() {
			if path != root && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "testdata" || name == "vendor") {
				return filepath.SkipDir
			}
			if path != root {
				if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if strings.HasSuffix(name, "_test.go") {
			dirs[filepath.Dir(path)] = append(dirs[filepath.Dir(path)], path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk module: %v", err)
	}
	if len(dirs) < 2 {
		t.Fatalf("found %d test directories under %s; the walk is not seeing the module", len(dirs), root)
	}
	var missing []string
	for dir, files := range dirs {
		if !callsTestHomeMain(t, files) {
			rel, _ := filepath.Rel(root, dir)
			missing = append(missing, rel)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("test packages without isolation from the real home; add\n\n\tfunc TestMain(m *testing.M) { testhome.Main(m) }\n\nimporting %q, to:\n\t%s", importPath, strings.Join(missing, "\n\t"))
	}
}

// callsTestHomeMain reports whether any of the files declares TestMain whose
// body calls Main from this package. A TestMain that does other work too is
// accepted only when it still calls testhome.Main.
func callsTestHomeMain(t *testing.T, files []string) bool {
	t.Helper()
	for _, file := range files {
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		alias := ""
		for _, spec := range parsed.Imports {
			if path, _ := strconv.Unquote(spec.Path.Value); path == importPath {
				alias = "testhome"
				if spec.Name != nil {
					alias = spec.Name.Name
				}
			}
		}
		if alias == "" || alias == "_" || alias == "." {
			continue
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || fn.Name.Name != "TestMain" || fn.Body == nil {
				continue
			}
			found := false
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Main" {
					if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == alias {
						found = true
					}
				}
				return !found
			})
			if found {
				return true
			}
		}
	}
	return false
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above the test directory")
		}
		dir = parent
	}
}

// TestShortSkipsNameRealTests keeps the -short list honest: every entry must
// name a top-level test that exists in that package directory, so a rename
// cannot leave a stale entry that looks like coverage policy.
func TestShortSkipsNameRealTests(t *testing.T) {
	root := moduleRoot(t)
	skips := testhome.ShortSkips()
	if len(skips) == 0 {
		t.Fatal("no -short skips; make test-fast would equal make test")
	}
	for dir, names := range skips {
		files, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(dir), "*_test.go"))
		if err != nil || len(files) == 0 {
			t.Errorf("%s: no test files (%v)", dir, err)
			continue
		}
		declared := map[string]bool{}
		for _, file := range files {
			parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("parse %s: %v", file, err)
			}
			for _, decl := range parsed.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Test") {
					declared[fn.Name.Name] = true
				}
			}
		}
		seen := map[string]bool{}
		for _, name := range names {
			if !declared[name] {
				t.Errorf("%s: -short skip %q names no test", dir, name)
			}
			if seen[name] {
				t.Errorf("%s: -short skip %q listed twice", dir, name)
			}
			seen[name] = true
		}
	}
}

// TestShortSkipsTakeEffect is listed in the -short skip list, so a -short run
// must never reach it. If one does, setting -test.skip from TestMain has
// stopped working and make test-fast is the full suite under a shorter name.
func TestShortSkipsTakeEffect(t *testing.T) {
	if testing.Short() && testhome.ShortSkipsApplied() {
		t.Fatal("-short set -test.skip for this package and the listed test still ran")
	}
}
