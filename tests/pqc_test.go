package tests

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Go offers the hybrid post-quantum key exchange by default. A GODEBUG that
// turns it off would be invisible in code review, so it fails here instead.
func TestNothingSwitchesOffTheHybridKeyExchange(t *testing.T) {
	for _, name := range []string{"../go.mod", "../Dockerfile", "../Makefile", "../.goreleaser.yml"} {
		b, err := os.ReadFile(name)
		if err != nil {
			continue
		}
		for _, off := range []string{"tlsmlkem", "tlssecpmlkem"} {
			if strings.Contains(string(b), off) {
				t.Errorf("%s sets %s", name, off)
			}
		}
	}
	for _, root := range []string{filepath.Join("..", "cmd"), filepath.Join("..", "internal")} {
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			b, err := os.ReadFile(path)
			if err == nil && strings.Contains(string(b), "//go:debug") {
				for _, off := range []string{"tlsmlkem", "tlssecpmlkem"} {
					if strings.Contains(string(b), off) {
						t.Errorf("%s sets %s", path, off)
					}
				}
			}
			return nil
		})
	}
}
