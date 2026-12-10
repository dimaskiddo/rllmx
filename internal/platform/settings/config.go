package settings

import "time"

// Config is the whole validated configuration, resolved once at start and read
// as fields from then on.
type Config struct {
	App      App
	Auth     Auth
	Server   *Server
	Cache    *Cache
	DB       *Store
	Trace    *Trace
	Upstream *Upstream
	// Heartbeat is nil while UPTIME_HEARTBEAT_URL is empty.
	Heartbeat *Heartbeat
	Stream    *Stream
	OAuth     *OAuth
	Media     *Media
	Saver     *Saver
	Guard     *Guardrail
	Captcha   *Captcha
	Metrics   *Metrics
	Schedule  *Schedule
	Catalog   Catalog
	Logging   Logging
}

// App holds the process-wide settings.
type App struct {
	Notices

	// Env is APP_ENV, written in front of every log line.
	Env string
	// DataDir is DATA_DIR as an absolute path; empty means storage/app.
	DataDir string
}

// Auth holds what decides who may sign in and how a key is checked.
type Auth struct {
	Notices

	AdminUsername         string
	InitialPassword       string
	APIKeySecret          string
	MachineIDSalt         string
	CookieSecure          bool
	RefuseDefaultPassword bool
	SSOAdmin              string
	MaxUsers              int
	// IPRateRPM and IPConcurrency are the ceilings one client address is held to
	// across every key it presents; 0 turns each off.
	IPRateRPM     int
	IPConcurrency int
	SessionTTL    time.Duration
	JWTSecret     string
}

// Catalog says whether the model catalog is refreshed on a timer.
type Catalog struct {
	Sync bool
}

// Logging is LOG_OUTPUT and LOG_LEVEL as written, so a typo can be reported.
type Logging struct {
	Output string
	Level  string
}

// Warnings is every start-up notice the loaders collected, in a fixed order.
func (c *Config) Warnings() []string {
	var out []string
	for _, n := range []*Notices{
		&c.App.Notices, &c.Auth.Notices, &c.Server.Notices, &c.Cache.Notices, &c.DB.Notices,
		&c.Trace.Notices, &c.Upstream.Notices, &c.Stream.Notices, &c.OAuth.Notices,
		&c.Media.Notices, &c.Saver.Notices, &c.Guard.Notices, &c.Captcha.Notices, &c.Metrics.Notices,
		&c.Schedule.Notices,
	} {
		out = append(out, n.Warnings...)
	}
	if c.Heartbeat != nil {
		out = append(out, c.Heartbeat.Warnings...)
	}
	return out
}

// Load resolves and checks every group once. A value that names storage,
// identity, trust or a dial target stops the load with one line; a tuning value
// that cannot be read keeps its default and is reported in Warnings.
func Load(env Env) (*Config, error) {
	c := &Config{}
	var err error
	if c.App, err = LoadApp(env); err != nil {
		return nil, err
	}
	if c.Auth, err = LoadAuth(env); err != nil {
		return nil, err
	}
	if c.Server, err = LoadServer(env); err != nil {
		return nil, err
	}
	if c.Cache, err = LoadCache(env); err != nil {
		return nil, err
	}
	if c.Trace, err = LoadTrace(env); err != nil {
		return nil, err
	}
	c.Logging = Logging{Output: env.String("LOG_OUTPUT", "both"), Level: env.String("LOG_LEVEL", "info")}
	CheckLogging(env, &c.App.Notices)
	if c.Upstream, err = LoadUpstream(env); err != nil {
		return nil, err
	}
	if c.Heartbeat, err = LoadHeartbeat(env, c.Upstream.Allow); err != nil {
		return nil, err
	}
	if c.DB, err = LoadStore(env, c.App.DataDir); err != nil {
		return nil, err
	}
	c.Schedule = LoadSchedule(env)
	if c.Stream, err = LoadStream(env); err != nil {
		return nil, err
	}
	if c.OAuth, err = LoadOAuth(env); err != nil {
		return nil, err
	}
	if c.Media, err = LoadMedia(env); err != nil {
		return nil, err
	}
	if c.Saver, err = LoadSaver(env); err != nil {
		return nil, err
	}
	if c.Guard, err = LoadGuardrail(env); err != nil {
		return nil, err
	}
	if c.Captcha, err = LoadCaptcha(env); err != nil {
		return nil, err
	}
	if c.Metrics, err = LoadMetrics(env); err != nil {
		return nil, err
	}
	c.Catalog = Catalog{Sync: switchOf(env, "CATALOG_SYNC", false, &c.App.Notices)}
	return c, nil
}

// LoadApp reads DATA_DIR, resolving it to an absolute path.
func LoadApp(env Env) (App, error) {
	a := App{Env: env.String("APP_ENV", "production")}
	dir, err := ResolveDataDir(env.String("DATA_DIR", "storage/app"))
	if err != nil {
		return App{}, err
	}
	a.DataDir = dir
	return a, nil
}
