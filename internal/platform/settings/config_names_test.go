package settings

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	envRead    = regexp.MustCompile(`(?:\.String|\.Int|\.Lookup|text|number|port|duration|switchOf|strictBool|cronOr)\(\s*(?:env,\s*)?"([A-Z][A-Z0-9_]+)"`)
	envAssign  = regexp.MustCompile(`^#?\s*([A-Z][A-Z0-9_]*)=`)
	repoConfig = "."
	repoEnvEg  = filepath.Join("..", "..", "..", ".env.example")
)

func readByConfig(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(repoConfig, "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no settings files found: %v", err)
	}
	seen := map[string]bool{}
	// A client id is read through its table entry, so the name never appears in
	// a call.
	for _, name := range oauthClients {
		seen[name] = true
	}
	for _, name := range oauthSecrets {
		seen[name] = true
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range envRead.FindAllStringSubmatch(string(b), -1) {
			seen[m[1]] = true
		}
	}
	names := make([]string, 0, len(seen))
	for n := range seen {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

func TestConfigReadsExactlyTheKnownNames(t *testing.T) {
	read := readByConfig(t)
	for _, name := range read {
		if !slices.Contains(known, name) && !slices.Contains(retired, name) {
			t.Errorf("%s is read by a loader but missing from the known list", name)
		}
	}
	for _, name := range known {
		if !slices.Contains(read, name) {
			t.Errorf("%s is in the known list but no loader reads it", name)
		}
	}
}

func TestEnvExampleListsExactlyTheKnownNames(t *testing.T) {
	b, err := os.ReadFile(repoEnvEg)
	if err != nil {
		t.Fatal(err)
	}
	inFile := map[string]bool{}
	for line := range strings.SplitSeq(string(b), "\n") {
		if m := envAssign.FindStringSubmatch(line); m != nil {
			inFile[m[1]] = true
		}
	}
	for _, name := range known {
		if !inFile[name] {
			t.Errorf("%s is read by the code but missing from .env.example", name)
		}
	}
	for name := range inFile {
		if !slices.Contains(known, name) && !slices.Contains(retired, name) {
			t.Errorf("%s is in .env.example but the code does not read it", name)
		}
	}
	for _, name := range retired {
		if inFile[name] {
			t.Errorf("%s is retired but still listed in .env.example", name)
		}
	}
}

// The operator reference splits from .env.example, so a variable added there
// must reach the doc too; the doc is what a reader with no source tree has.
func TestTheEnvironmentDocNamesEveryVariable(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "ENVIRONMENT.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range known {
		if !strings.Contains(string(b), name) {
			t.Errorf("%s is read by the code but missing from docs/ENVIRONMENT.md", name)
		}
	}
}

func TestEnvExampleHasNoUnknownNames(t *testing.T) {
	if err := CheckEnvFile(repoEnvEg); err != nil {
		t.Fatal(err)
	}
}

func TestEnvExampleDocumentsTheDollarRule(t *testing.T) {
	b, err := os.ReadFile(repoEnvEg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "single quotes") {
		t.Fatal(".env.example must tell users to single-quote values containing $")
	}
}
