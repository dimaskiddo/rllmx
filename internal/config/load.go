package config

import (
	"fmt"
	"os"
	"sync"
	"sync/atomic"

	"github.com/dimaskiddo/rllmx/internal/platform/settings"
)

// Load reads the env file, resolves every setting once, checks what the start
// refuses and prepares the data folders. A tuning value that cannot be read
// keeps its default and is printed as a warning; anything that names storage,
// identity, trust or a dial target stops the start with one line.
func Load(envFile string) (*settings.Config, error) {
	if err := settings.CheckEnvFile(envFile); err != nil {
		return nil, err
	}
	file, err := settings.ReadEnvFile(envFile)
	if err != nil {
		return nil, err
	}
	cfg, err := settings.Load(settings.NewEnv(file))
	if err != nil {
		return nil, err
	}
	// The value is not repeated: it may have been mistyped into a log.
	if cfg.DB.Engine == settings.EnginePostgres && !cfg.DB.PGSchemaIdent() {
		return nil, fmt.Errorf("config: DB_SCHEMA must be a plain identifier: letters, digits or underscore, not starting with a digit")
	}
	if err := prepare(cfg.App.DataDir, cfg.DB.File); err != nil {
		return nil, err
	}
	for _, w := range cfg.Warnings() {
		fmt.Fprintln(os.Stderr, "warning: "+w)
	}
	if err := initLogging(cfg); err != nil {
		return nil, err
	}
	current.Store(cfg)
	return cfg, nil
}

// EnvFile is the env file Load reads: ENV_FILE, or .env beside the working
// directory. A container that passes every variable directly has none.
func EnvFile() string {
	if v := os.Getenv("ENV_FILE"); v != "" {
		return v
	}
	return ".env"
}

var current atomic.Pointer[settings.Config]

// defaults builds the configuration all defaults produce, for a caller that
// reads Current before Load has run.
var defaults = sync.OnceValue(func() *settings.Config {
	cfg, _ := settings.Load(settings.FixedEnv(nil))
	return cfg
})

// Current is the settings Load resolved. Before Load it is every default, so a
// read is a value rather than a panic.
func Current() *settings.Config {
	if cfg := current.Load(); cfg != nil {
		return cfg
	}
	return defaults()
}
