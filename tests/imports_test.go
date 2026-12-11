package tests

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The program is built on gin and database/sql directly; a framework module that
// creeps back in would be a dependency nobody chose.
var forbiddenImports = []string{"gorm.io/", "github.com/charmbracelet/", "github.com/goravel/"}

// ownedRoots are the folders whose hand-written Go files the rules cover.
var ownedRoots = []string{"cmd", "internal", "pkg", "tests"}

func goFiles(t *testing.T) map[string]string {
	t.Helper()
	root := ".."
	files := map[string]string{}
	for _, dir := range ownedRoots {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if d == nil && strings.HasSuffix(path, dir) {
					return nil
				}
				return err
			}
			if !d.IsDir() && strings.HasSuffix(path, ".go") {
				files[filepath.ToSlash(strings.TrimPrefix(path, root+string(filepath.Separator)))] = path
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	files["cmd/rllmx/main.go"] = filepath.Join(root, "cmd", "rllmx", "main.go")
	return files
}

func importsOf(t *testing.T, path string) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, spec := range f.Imports {
		p, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

func TestOurCodeImportsNoOrmAndNoTerminalUI(t *testing.T) {
	for name, path := range goFiles(t) {
		for _, imp := range importsOf(t, path) {
			for _, bad := range forbiddenImports {
				if strings.HasPrefix(imp, bad) {
					t.Errorf("%s imports %s", name, imp)
				}
			}
		}
	}
}

func TestOnlyTheGitGateMayImportOsExec(t *testing.T) {
	for name, path := range goFiles(t) {
		if strings.HasPrefix(name, "internal/git/") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		for _, imp := range importsOf(t, path) {
			if imp == "os/exec" {
				t.Errorf("%s imports os/exec; only internal/git may start a process", name)
			}
		}
	}
}

// A browser ClientHello is shaped by one reviewed package. Anything above it asks
// for a profile by name and never holds the library, so no stored value or
// executor can reach a raw handshake. Its tests may, to read what was sent.
func TestOnlyTheNetworkPackageMayImportTheTLSFingerprintLibrary(t *testing.T) {
	for name, path := range goFiles(t) {
		if strings.HasPrefix(name, "internal/platform/network/") {
			continue
		}
		for _, imp := range importsOf(t, path) {
			if strings.HasPrefix(imp, "github.com/refraction-networking/utls") {
				t.Errorf("%s imports %s; only internal/platform/network may shape a ClientHello", name, imp)
			}
		}
	}
}

// The zstd decoder is read on an upstream's answer, so the one package that
// decodes a lane's body is the one that bounds its window.
func TestOnlyTheNetworkPackageMayImportTheZstdDecoder(t *testing.T) {
	for name, path := range goFiles(t) {
		if strings.HasPrefix(name, "internal/platform/network/") {
			continue
		}
		for _, imp := range importsOf(t, path) {
			if strings.HasPrefix(imp, "github.com/klauspost/compress") {
				t.Errorf("%s imports %s; only internal/platform/network decodes a lane's body, with a bounded window", name, imp)
			}
		}
	}
}

func TestTheImportScanSeesTheFilesItShouldCover(t *testing.T) {
	files := goFiles(t)
	for _, want := range []string{"cmd/rllmx/main.go", "internal/server/guard.go", "internal/config/load.go", "internal/bootstrap/app.go", "internal/server/handler/routes.go"} {
		if _, ok := files[want]; !ok {
			t.Errorf("%s is not covered by the scan", want)
		}
	}
}

// The root tests package is imported by the in-package tests of other packages,
// so it may import only packages whose tests do not import it back. A helper
// that needs one of those lives in a sub-package (tests/store, tests/usage).
func TestRootTestsPackageImportsOnlyCycleFreePackages(t *testing.T) {
	allowed := map[string]bool{"github.com/dimaskiddo/rllmx/internal/store/dialect": true, "github.com/dimaskiddo/rllmx/internal/store/document": true, "github.com/dimaskiddo/rllmx/internal/store/sqldb": true, "github.com/dimaskiddo/rllmx/internal/platform/redactor": true, "github.com/dimaskiddo/rllmx/internal/platform/file": true, "github.com/dimaskiddo/rllmx/internal/platform/settings": true, "github.com/dimaskiddo/rllmx/internal/store/sealer": true}
	for name, path := range goFiles(t) {
		if filepath.ToSlash(filepath.Dir(name)) != "tests" || strings.HasSuffix(name, "_test.go") {
			continue
		}
		for _, imp := range importsOf(t, path) {
			if strings.HasPrefix(imp, "github.com/dimaskiddo/rllmx/") && !allowed[imp] {
				t.Errorf("%s imports %s; move the helper to a tests sub-package", name, imp)
			}
		}
	}
}

// domainRank orders the domain folders of internal/: a package may import its own
// domain and the ones before it, never one after. Folders that are not a domain
// (http, providers, console) sit above every domain and may import any of them.
var domainRank = map[string]int{"platform": 0, "store": 1, "access": 2, "llm": 3, "gateway": 4}

// domainOf names the domain folder of an internal/ import path, or "" for a path
// that is not a domain package.
func domainOf(importPath string) string {
	rest, ok := strings.CutPrefix(importPath, "github.com/dimaskiddo/rllmx/internal/")
	if !ok {
		return ""
	}
	top, _, _ := strings.Cut(rest, "/")
	if _, isDomain := domainRank[top]; isDomain {
		return top
	}
	return ""
}

func TestNoPackageImportsADomainAfterItsOwn(t *testing.T) {
	for name, path := range goFiles(t) {
		if !strings.HasPrefix(name, "internal/") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		from := domainOf("github.com/dimaskiddo/rllmx/" + filepath.ToSlash(filepath.Dir(name)))
		if from == "" {
			continue
		}
		for _, imp := range importsOf(t, path) {
			if to := domainOf(imp); to != "" && domainRank[to] > domainRank[from] {
				t.Errorf("%s (%s) imports %s (%s): imports run down the domains, not up", name, from, imp, to)
			}
		}
	}
}

// pkg packages are importable format code with no knowledge of the program, so
// they may import only the standard library and their own dependencies.
func TestPkgPackagesImportNothingOfTheProgram(t *testing.T) {
	for name, path := range goFiles(t) {
		if !strings.HasPrefix(name, "pkg/") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		for _, imp := range importsOf(t, path) {
			if strings.HasPrefix(imp, "github.com/dimaskiddo/rllmx/") {
				t.Errorf("%s imports %s; a pkg package imports nothing of the program", name, imp)
			}
		}
	}
}

// The code has one JSON entry point, internal/platform/codec. A file may still
// import encoding/json only where the decoder's own types are load-bearing:
// token order, its own error types, and the stored format's byte-exact writer.
var jsonHoldouts = map[string]bool{
	"internal/gateway/pipeline/canonical.go": true,
	"internal/llm/upstream/overlay_sync.go":  true,
	"internal/llm/upstream/registry.go":      true,
	"internal/platform/codec/codec.go":       true,
}

// jsonImportIssues returns one line per rule the file breaks.
func jsonImportIssues(name string, imports []string) []string {
	if strings.HasSuffix(name, "_test.go") || strings.HasPrefix(name, "pkg/") || strings.HasPrefix(name, "tests/") {
		return nil
	}
	var out []string
	for _, imp := range imports {
		switch {
		case imp == "encoding/json" && !jsonHoldouts[name]:
			out = append(out, name+" imports encoding/json; use internal/platform/codec")
		case imp == "github.com/bytedance/sonic":
			out = append(out, name+" imports sonic; it does not build on 32-bit targets, so nothing may")
		}
	}
	return out
}

func TestJSONGoesThroughTheCodec(t *testing.T) {
	for name, path := range goFiles(t) {
		for _, issue := range jsonImportIssues(name, importsOf(t, path)) {
			t.Error(issue)
		}
	}
}

// Gin's sonic file sits behind the sonic build tag, and sonic does not build on
// 32-bit targets, so a build file that sets the tag breaks the 386 archives.
func TestNoBuildPassesTheSonicTag(t *testing.T) {
	flags := regexp.MustCompile(`(?m)(?:-tags[= ]\S*|BUILD_TAGS\s*:?=\s*\S*)`)
	for _, name := range []string{"../Makefile", "../Dockerfile", "../.goreleaser.yml"} {
		body, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, flag := range flags.FindAllString(string(body), -1) {
			if slices.Contains(strings.FieldsFunc(flag, func(r rune) bool { return r == ',' || r == '=' || r == ' ' }), "sonic") {
				t.Errorf("%s sets the sonic build tag: %s", strings.TrimPrefix(name, "../"), flag)
			}
		}
	}
}

func TestTheJSONRuleFiresAndKnowsItsExceptions(t *testing.T) {
	for _, c := range []struct {
		name    string
		imports []string
		fires   bool
	}{
		{"internal/x/a.go", []string{"encoding/json"}, true},
		{"internal/gateway/pipeline/canonical.go", []string{"encoding/json"}, false},
		{"internal/platform/codec/codec.go", []string{"encoding/json"}, false},
		{"internal/platform/codec/codec.go", []string{"github.com/bytedance/sonic"}, true},
		{"internal/x/a.go", []string{"github.com/bytedance/sonic"}, true},
		{"pkg/cosy/parts.go", []string{"encoding/json"}, false},
		{"tests/login/login.go", []string{"encoding/json"}, false},
		{"internal/x/a_test.go", []string{"encoding/json"}, false},
	} {
		fired := len(jsonImportIssues(c.name, c.imports)) > 0
		if fired != c.fires {
			t.Errorf("%s %v: fired %v", c.name, c.imports, fired)
		}
	}
}

// A sub-package may use its parent's framework, never a sibling: what two
// siblings share belongs in the parent as an exported type, and the wiring that
// needs every sibling is one package of its own.
func TestNoSubPackageImportsASibling(t *testing.T) {
	wiring := map[string]bool{"internal/llm/executor/mux": true, "internal/llm/oauth/dialects": true, "internal/llm/media/mux": true, "internal/llm/quota/mux": true}
	for name, path := range goFiles(t) {
		dir := filepath.ToSlash(filepath.Dir(name))
		if !strings.HasPrefix(name, "internal/") || strings.HasSuffix(name, "_test.go") || wiring[dir] || isTopFolder(dir) {
			continue
		}
		parent := filepath.ToSlash(filepath.Dir(dir))
		if !hasGoFiles(t, filepath.Join("..", parent)) {
			continue
		}
		for _, imp := range importsOf(t, path) {
			if strings.HasPrefix(imp, "github.com/dimaskiddo/rllmx/"+parent+"/") {
				t.Errorf("%s imports %s: a sub-package imports its parent, never a sibling package", name, imp)
			}
		}
	}
}

// isTopFolder reports a folder whose shape is its own: the server, its handlers
// and its middleware, the commands beside the table that lists them, and the
// providers beside their wiring.
func isTopFolder(dir string) bool {
	top, _, _ := strings.Cut(strings.TrimPrefix(dir, "internal/"), "/")
	return top == "server" || top == "providers"
}

// The command parent holds the shared runtime; a command family is its child.
// The parent therefore never imports one, or the two would be one package.
func TestTheCommandParentImportsNoCommandFamily(t *testing.T) {
	for name, path := range goFiles(t) {
		if filepath.ToSlash(filepath.Dir(name)) != "internal/command" || strings.HasSuffix(name, "_test.go") {
			continue
		}
		for _, imp := range importsOf(t, path) {
			if strings.HasPrefix(imp, "github.com/dimaskiddo/rllmx/internal/command/") {
				t.Errorf("%s imports %s: a command family belongs to the table, not to the runtime", name, imp)
			}
		}
	}
}

// hasGoFiles reports a directory holding a go file of its own package.
func hasGoFiles(t *testing.T, dir string) bool {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") {
			return true
		}
	}
	return false
}

// A translate format package may be imported only by the pipeline that
// registers it, by the tests that exercise it, and by a test-only registration
// file. No format reaches another: what two share belongs in the hub.
func TestNoTranslateFormatImportsAnother(t *testing.T) {
	formats := []string{"ollama", "claude", "openai", "responses", "gemini", "kiro", "commandcode", "cursor"}
	for _, f := range formats {
		dir := "internal/llm/translate/" + f
		for name, path := range goFiles(t) {
			if filepath.ToSlash(filepath.Dir(name)) != dir || strings.HasSuffix(name, "_test.go") {
				continue
			}
			for _, imp := range importsOf(t, path) {
				rest, ok := strings.CutPrefix(imp, "github.com/dimaskiddo/rllmx/internal/llm/translate/")
				if ok && slices.Contains(formats, rest) {
					t.Errorf("%s imports the %s format: a format package imports the hub, never a sibling", name, rest)
				}
			}
		}
	}
}

// An oauth provider package reaches the engine and nothing else of the login
// area: what two providers share belongs in the engine or the wiring table.
func TestNoOAuthProviderImportsAnother(t *testing.T) {
	const area = "internal/llm/oauth/"
	for name, path := range goFiles(t) {
		dir := filepath.ToSlash(filepath.Dir(name))
		if !strings.HasPrefix(dir, area) || strings.HasSuffix(name, "_test.go") || dir == "internal/llm/oauth/dialects" {
			continue
		}
		for _, imp := range importsOf(t, path) {
			rest, ok := strings.CutPrefix(imp, "github.com/dimaskiddo/rllmx/"+area)
			if !ok || rest == "" {
				continue
			}
			t.Errorf("%s imports %s: a provider package imports the engine, never a sibling", name, imp)
		}
	}
}

// The engine does not depend on an executor: the two areas meet only at their
// wiring, so a login step can never reach a request path by accident.
func TestTheLoginEngineImportsNoExecutor(t *testing.T) {
	for name, path := range goFiles(t) {
		dir := filepath.ToSlash(filepath.Dir(name))
		if dir != "internal/llm/oauth" || strings.HasSuffix(name, "_test.go") {
			continue
		}
		for _, imp := range importsOf(t, path) {
			if imp == "github.com/dimaskiddo/rllmx/internal/llm/executor" || strings.HasPrefix(imp, "github.com/dimaskiddo/rllmx/internal/llm/executor/") {
				t.Errorf("%s imports %s: the engine knows no executor", name, imp)
			}
		}
	}
}

// The outbound guarantee the README makes holds only if every request leaves
// through the guard in internal/platform/network: a package that builds its own
// client or dialer leaves the address check, the proxy refusal and the TLS
// floor behind it.
func TestOnlyTheNetworkPackageBuildsAClientOrADialer(t *testing.T) {
	selectors := map[string]map[string]bool{
		"net/http": {"DefaultClient": true, "DefaultTransport": true, "Get": true, "Head": true, "Post": true, "PostForm": true},
		"net": {"Dial": true, "DialTimeout": true, "DialTCP": true, "DialUDP": true, "DialIP": true,
			"ListenPacket": true, "ListenTCP": true, "ListenUDP": true},
		"crypto/tls": {"Dial": true, "DialWithDialer": true},
	}
	literals := map[string]bool{"net/http.Client": true, "net/http.Transport": true, "net.Dialer": true}

	for name, path := range goFiles(t) {
		// The tests tree is scaffolding: its doubles build the transports a
		// product path must never build.
		if strings.HasSuffix(name, "_test.go") || strings.HasPrefix(name, "tests/") ||
			strings.HasPrefix(name, "internal/platform/network/") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		aliases := map[string]string{}
		for _, spec := range f.Imports {
			p, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			local := p[strings.LastIndex(p, "/")+1:]
			if spec.Name != nil {
				local = spec.Name.Name
			}
			aliases[local] = p
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.SelectorExpr:
				id, ok := x.X.(*ast.Ident)
				if !ok {
					return true
				}
				if selectors[aliases[id.Name]][x.Sel.Name] {
					t.Errorf("%s calls %s.%s; build the client in internal/platform/network", name, id.Name, x.Sel.Name)
				}
			case *ast.CompositeLit:
				sel, ok := x.Type.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				id, ok := sel.X.(*ast.Ident)
				if !ok {
					return true
				}
				if literals[aliases[id.Name]+"."+sel.Sel.Name] {
					t.Errorf("%s builds a %s; build the client in internal/platform/network", name, sel.Sel.Name)
				}
			case *ast.KeyValueExpr:
				if key, ok := x.Key.(*ast.Ident); ok && key.Name == "InsecureSkipVerify" {
					t.Errorf("%s sets InsecureSkipVerify; verification is never turned off", name)
				}
			case *ast.CallExpr:
				if id, ok := x.Fun.(*ast.Ident); !ok || id.Name != "new" || len(x.Args) != 1 {
					return true
				}
				sel, ok := x.Args[0].(*ast.SelectorExpr)
				if !ok {
					return true
				}
				pkg, ok := sel.X.(*ast.Ident)
				if ok && (literals[aliases[pkg.Name]+"."+sel.Sel.Name] || selectors[aliases[pkg.Name]][sel.Sel.Name]) {
					t.Errorf("%s builds a %s; build the client in internal/platform/network", name, sel.Sel.Name)
				}
			}
			return true
		})
	}
}

// importClass orders the three groups: the standard library, a module, our own
// packages.
func importClass(path string) int {
	switch {
	case strings.HasPrefix(path, "github.com/dimaskiddo/rllmx/"):
		return 2
	case strings.Contains(strings.SplitN(path, "/", 2)[0], "."):
		return 1
	default:
		return 0
	}
}

func TestImportsAreGroupedStandardLibraryModuleOwn(t *testing.T) {
	grouped := regexp.MustCompile(`(?ms)^import \(\n(.*?)^\)`)
	spec := regexp.MustCompile(`^\s+(?:([A-Za-z_][A-Za-z0-9_]*)\s+)?"([^"]+)"\s*$`)
	for name, path := range goFiles(t) {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		aliases := map[string]string{}
		paths := map[string]bool{}
		for _, block := range grouped.FindAllStringSubmatch(string(body), -1) {
			class, blank := -1, true
			for _, line := range strings.Split(block[1], "\n") {
				if strings.TrimSpace(line) == "" {
					blank = true
					continue
				}
				m := spec.FindStringSubmatch(line)
				if m == nil {
					continue
				}
				paths[m[2]] = true
				if m[1] != "" && m[1] != "_" && m[1] != "." {
					aliases[m[1]] = m[2]
				}
				got := importClass(m[2])
				if class != -1 && got < class {
					t.Errorf("%s: %s is in the wrong group", name, m[2])
				}
				if class != -1 && got != class && !blank {
					t.Errorf("%s: %s needs a blank line before it", name, m[2])
				}
				class, blank = got, false
			}
		}
		for alias, own := range aliases {
			base := filepath.Base(own)
			if alias == base {
				continue
			}
			justified := false
			for other := range paths {
				if other != own && filepath.Base(other) == base {
					justified = true
					break
				}
			}
			if !justified {
				t.Errorf("%s: alias %q on %s repeats its package name or resolves no conflict", name, alias, own)
			}
		}
	}
}

// allowed modes say what an integer mode literal may be for each os call. A
// value passed as a variable is left alone; the rules cover what a change
// writes plainly.
var allowedModes = map[string][]int64{
	"os.WriteFile": {0o600},
	"os.OpenFile":  {0o600},
	"os.Mkdir":     {0o700},
	"os.MkdirAll":  {0o700},
}

func securityIssues(name string, src []byte) []string {
	f, err := parser.ParseFile(token.NewFileSet(), name, src, 0)
	if err != nil {
		return []string{name + ": " + err.Error()}
	}
	var out []string
	for _, imp := range f.Imports {
		if p, _ := strconv.Unquote(imp.Path.Value); p == "math/rand" || p == "math/rand/v2" {
			out = append(out, name+" imports "+p)
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		pkg, _ := sel.X.(*ast.Ident)
		if pkg == nil || pkg.Name != "os" {
			return true
		}
		switch sel.Sel.Name {
		case "TempDir":
			out = append(out, name+" uses os.TempDir")
		case "CreateTemp", "MkdirTemp":
			if len(call.Args) > 0 {
				if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING && lit.Value == `""` {
					out = append(out, name+" uses "+sel.Sel.Name+` in the system temp dir`)
				}
			}
		case "WriteFile", "OpenFile", "Mkdir", "MkdirAll", "Chmod":
			mode := -1
			switch sel.Sel.Name {
			case "WriteFile":
				mode = 2
			case "Chmod":
				mode = 1
			default:
				mode = len(call.Args) - 1
			}
			if mode >= len(call.Args) {
				return true
			}
			lit, ok := call.Args[mode].(*ast.BasicLit)
			if !ok || lit.Kind != token.INT {
				return true
			}
			got, err := strconv.ParseInt(lit.Value, 0, 64)
			if err != nil {
				return true
			}
			if sel.Sel.Name == "Chmod" {
				// A file is 0600 and a directory 0700; only the replacement
				// binary, which has to run, is 0755.
				if got != 0o600 && got != 0o700 && !(got == 0o755 && name == "internal/platform/upgrade/upgrade.go") {
					out = append(out, name+" chmods to "+lit.Value)
				}
				return true
			}
			okMode := slices.Contains(allowedModes["os."+sel.Sel.Name], got)
			if !okMode {
				out = append(out, name+" "+sel.Sel.Name+" with mode "+lit.Value)
			}
		}
		return true
	})
	_ = f
	return out
}

func TestNoFileIsWrittenWithALooseModeOrATempPath(t *testing.T) {
	for name, path := range goFiles(t) {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, issue := range securityIssues(name, b) {
			t.Error(issue)
		}
	}
}

func TestTheSecurityScanFiresOnEachShape(t *testing.T) {
	src := []byte(`package p
import ("math/rand"; "os")
func f() {
	_ = rand.Int()
	_ = os.TempDir()
	os.CreateTemp("", "x")
	os.MkdirTemp("", "x")
	os.WriteFile("x", nil, 0o644)
	os.MkdirAll("d", 0o755)
	os.Chmod("x", 0o644)
}
`)
	got := strings.Join(securityIssues("p.go", src), "\n")
	for _, want := range []string{"math/rand", "os.TempDir", "CreateTemp", "MkdirTemp", "WriteFile", "MkdirAll", "chmods"} {
		if !strings.Contains(got, want) {
			t.Errorf("the scan missed %s: %q", want, got)
		}
	}
	if clean := securityIssues("p.go", []byte("package p\nimport \"os\"\nfunc f() { os.WriteFile(\"x\", nil, 0o600) }\n")); len(clean) != 0 {
		t.Errorf("a clean write flagged: %v", clean)
	}
}
