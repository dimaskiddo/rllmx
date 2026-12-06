package settings

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/joho/godotenv"

	"github.com/dimaskiddo/rllmx/internal/platform/file"
)

const maxDotenvBytes = 1 << 20

// maxDotenvLine is the token limit a line-by-line reader gives the file, so a
// line past it is refused rather than read.
const maxDotenvLine = 64 << 10

// ParseEnv reads the file text. A leading byte order mark is dropped and a line
// over the token limit is refused, both before the values are interpreted.
func ParseEnv(raw []byte) (map[string]string, error) {
	raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 4096), maxDotenvLine)
	for scanner.Scan() {
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return godotenv.Parse(bytes.NewReader(raw))
}

// ReadKeys returns the sorted, unique variable names in the file at path. The
// configuration table keeps values by key but holds no list of them, so the file
// is parsed again with the same parser. A missing file has no keys. Only names
// leave this function, and the parser's errors, which can quote a value, are
// replaced by one that names the file.
func ReadKeys(path string) ([]string, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", filepath.Base(path), errors.Unwrap(err))
	}
	defer f.Close()

	raw, err := file.ReadCapped(f, maxDotenvBytes)
	if errors.Is(err, file.ErrTooLarge) {
		return nil, fmt.Errorf("%s: file larger than %d bytes", filepath.Base(path), maxDotenvBytes)
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", filepath.Base(path), errors.Unwrap(err))
	}

	vars, err := ParseEnv(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: invalid syntax", filepath.Base(path))
	}
	delete(vars, "")
	return slices.Sorted(maps.Keys(vars)), nil
}

// ReadEnvFile reads the values of the env file at path. A missing file is an
// empty environment, which is what a container passing its variables directly
// has.
func ReadEnvFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", filepath.Base(path), errors.Unwrap(err))
	}
	defer f.Close()

	raw, err := file.ReadCapped(f, maxDotenvBytes)
	if errors.Is(err, file.ErrTooLarge) {
		return nil, fmt.Errorf("%s: file larger than %d bytes", filepath.Base(path), maxDotenvBytes)
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", filepath.Base(path), errors.Unwrap(err))
	}
	vars, err := ParseEnv(raw)
	if err != nil {
		// The parser's own error can quote the line it failed on.
		return nil, fmt.Errorf("%s: invalid syntax", filepath.Base(path))
	}
	return vars, nil
}

// CheckEnvFile reads the names in the file at path and checks them.
func CheckEnvFile(path string) error {
	keys, err := ReadKeys(path)
	if err != nil {
		return fmt.Errorf("settings: %w", err)
	}
	return CheckNames(keys)
}
