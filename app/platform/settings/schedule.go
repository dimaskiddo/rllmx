package settings

import (
	"fmt"
	"strings"

	"github.com/goravel/framework/contracts/config"
	"github.com/robfig/cron/v3"
)

const (
	// DefaultHousekeeping is when the upkeep runs, the vacuum included: nightly,
	// in the quiet hour.
	DefaultHousekeeping = "0 2 * * *"
	// DefaultRetention is when old usage rows are pruned: daily, an hour after
	// the upkeep.
	DefaultRetention = "0 3 * * *"
	// DefaultAgentVersion is how often every agent CLI fingerprint is refreshed
	// from the registry. The reference uses the same six hours for Claude Code.
	DefaultAgentVersion = "0 */6 * * *"
)

// cronParser carries the Schedule facade's own options, so a value accepted
// here is one the facade runs instead of dropping with a log line at start.
var cronParser = cron.NewParser(cron.SecondOptional | cron.Minute | cron.Hour |
	cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

// ParseCron reads an expression the way the Schedule facade does, including a
// CRON_TZ= prefix.
func ParseCron(expr string) (cron.Schedule, error) { return cronParser.Parse(expr) }

// Schedule is the validated view of the maintenance scheduler.
type Schedule struct {
	Notices

	// Enabled registers the periodic events. false leaves the start-up pass,
	// which is what an extra instance of a shared database wants.
	Enabled bool
	// Housekeeping times every upkeep job of both stores, the conditional
	// vacuum included. Retention times the usage store's prune.
	Housekeeping string
	Retention    string
	// AgentVersion is when the agent CLI fingerprints are refreshed.
	AgentVersion string
	// AgentVersions false registers no refresh and leaves every build floor in
	// place, for a host with no way out to the registry.
	AgentVersions bool
}

// LoadSchedule reads the scheduler settings. A cron the facade would refuse is
// replaced by its default and reported: a typo must not leave zero jobs.
func LoadSchedule(cfg config.Config) *Schedule {
	s := &Schedule{}
	s.Enabled = switchOf(cfg, "scheduled.enabled", "SCHEDULED_ENABLED", true, &s.Notices)
	s.Housekeeping = cronOr(cfg, "scheduled.cron_housekeeping", "SCHEDULED_CRON_HOUSEKEEPING", DefaultHousekeeping, &s.Notices)
	s.Retention = cronOr(cfg, "scheduled.cron_analytics_retention", "SCHEDULED_CRON_ANALYTICS_RETENTION", DefaultRetention, &s.Notices)
	// No config key holds it any more, so it is read by its variable name, which
	// is how the framework resolves the environment.
	if v := cfg.Get("SCHEDULED_CRON_VACUUM"); v != nil && strings.TrimSpace(fmt.Sprint(v)) != "" {
		s.retired("SCHEDULED_CRON_VACUUM", "SCHEDULED_CRON_HOUSEKEEPING now times the vacuum")
	}
	s.AgentVersion = cronOr(cfg, "scheduled.cron_agent_version", "SCHEDULED_CRON_AGENT_VERSION", DefaultAgentVersion, &s.Notices)
	s.AgentVersions = switchOf(cfg, "scheduled.agent_versions", "SCHEDULED_AGENT_VERSIONS", true, &s.Notices)
	return s
}

// cronOr reads one cron expression. An empty value means the default; one the
// facade would refuse falls back to it and is reported.
func cronOr(cfg config.Config, key, env, def string, n *Notices) string {
	raw := ""
	if v := cfg.Get(key); v != nil {
		raw = strings.TrimSpace(fmt.Sprint(v))
	}
	if raw == "" {
		return def
	}
	if _, err := cronParser.Parse(raw); err != nil {
		n.warn(env, "not a cron expression", def)
		return def
	}
	return raw
}
