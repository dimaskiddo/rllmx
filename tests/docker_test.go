package tests

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

var (
	userLine   = regexp.MustCompile(`(?m)^USER\s+(\S+)\s*$`)
	chownFlag  = regexp.MustCompile(`--chown=(\S+)`)
	docsUIDRef = regexp.MustCompile(`uid (\d+)`)
)

// The image's user, the owner of what it writes to and the number the docs
// hand to an operator preparing a bind mount are one value, so a mount set up
// as documented is writable by the process.
func TestTheContainerUserMatchesTheDocs(t *testing.T) {
	raw, err := os.ReadFile("../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	docker := string(raw)
	m := userLine.FindStringSubmatch(docker)
	if m == nil {
		t.Fatal("the Dockerfile sets no USER")
	}
	user := m[1]
	if user != "1000:1000" {
		t.Errorf("USER is %s, want 1000:1000", user)
	}
	for _, line := range strings.Split(docker, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "COPY --from") {
			continue
		}
		owner := chownFlag.FindStringSubmatch(line)
		switch {
		case owner == nil:
			t.Errorf("a COPY sets no owner: %s", line)
		case strings.Contains(line, " ./storage"):
			if owner[1] != user {
				t.Errorf("storage is owned by %s, the process runs as %s", owner[1], user)
			}
		default:
			if owner[1] != "0:0" {
				t.Errorf("%q is owned by %s: the process must not be able to replace its own files", line, owner[1])
			}
		}
	}
	if regexp.MustCompile(`\b65532\b`).MatchString(docker) {
		t.Error("the Dockerfile still names uid 65532")
	}
	for _, name := range []string{"../README.md", "../docs/MIGRATING.md"} {
		doc, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(doc), "65532") {
			t.Errorf("%s still names uid 65532", name)
		}
		found := false
		for _, ref := range docsUIDRef.FindAllStringSubmatch(string(doc), -1) {
			found = true
			if ref[1] != "1000" {
				t.Errorf("%s says uid %s, the image runs as 1000", name, ref[1])
			}
		}
		if !found {
			t.Errorf("%s never says which uid the image runs as", name)
		}
	}
}
