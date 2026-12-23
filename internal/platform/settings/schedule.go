package settings

import (
	"strings"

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
	// DefaultProviderModels is how often each provider's live model list is read.
	DefaultProviderModels = "0 */6 * * *"
)

// cronParser carries the scheduler's options, so a value accepted here is one
// the scheduler runs instead of dropping with a log line at start.
var cronParser = cron.NewParser(cron.SecondOptional | cron.Minute | cron.Hour |
	cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

// ParseCron reads an expression the way the scheduler does, including a
// CRON_TZ= prefix.
func ParseCron(expr string) (cron.Schedule, error) { return cronParser.Parse(expr) }

// Parser is the one parser the program accepts expressions with, so a value
// accepted at start is a value the scheduler runs.
func Parser() cron.Parser { return cronParser }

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
	// ProviderModels is when each provider's model list is read through one of
	// its accounts; ProviderModelsOn false registers no read, since it sends
	// stored credentials to every provider.
	ProviderModels   string
	ProviderModelsOn bool
}

// LoadSchedule reads the scheduler settings. A cron the parser would refuse is
// replaced by its default and reported: a typo must not leave zero jobs.
func LoadSchedule(env Env) *Schedule {
	s := &Schedule{}
	s.Enabled = switchOf(env, "SCHEDULED_ENABLED", true, &s.Notices)
	s.Housekeeping = cronOr(env, "SCHEDULED_CRON_HOUSEKEEPING", DefaultHousekeeping, &s.Notices)
	s.Retention = cronOr(env, "SCHEDULED_CRON_ANALYTICS_RETENTION", DefaultRetention, &s.Notices)
	// The variable is still read, so an operator who kept it gets told it does
	// nothing now.
	if v, ok := env.Lookup("SCHEDULED_CRON_VACUUM"); ok && strings.TrimSpace(v) != "" {
		s.retired("SCHEDULED_CRON_VACUUM", "SCHEDULED_CRON_HOUSEKEEPING now times the vacuum")
	}
	s.AgentVersion = cronOr(env, "SCHEDULED_CRON_AGENT_VERSION", DefaultAgentVersion, &s.Notices)
	s.AgentVersions = switchOf(env, "SCHEDULED_AGENT_VERSIONS", true, &s.Notices)
	s.ProviderModels = cronOr(env, "SCHEDULED_CRON_PROVIDER_MODELS", DefaultProviderModels, &s.Notices)
	s.ProviderModelsOn = switchOf(env, "SCHEDULED_PROVIDER_MODELS", true, &s.Notices)
	return s
}

// cronOr reads one cron expression. An empty value means the default; one the
// scheduler would refuse falls back to it and is reported.
func cronOr(env Env, name, def string, n *Notices) string {
	raw := text(env, name)
	if raw == "" {
		return def
	}
	if _, err := cronParser.Parse(raw); err != nil {
		n.warn(name, "not a cron expression", def)
		return def
	}
	return raw
}
