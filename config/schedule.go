package config

import (
	"rllmx/app/facades"
	"rllmx/app/platform/settings"
)

func init() {
	config := facades.Config()
	config.Add("scheduled", map[string]any{
		// false registers no periodic job. The start-up pass still runs once,
		// so a second instance of a shared database does no repeat upkeep.
		"enabled": config.Env("SCHEDULED_ENABLED", true),
		// The statistics pass on both store files in one nightly window, with
		// the conditional vacuum of the main file.
		"cron_housekeeping": config.Env("SCHEDULED_CRON_HOUSEKEEPING", settings.DefaultHousekeeping),
		// The daily usage pass: prune old rows, return pages when they are worth
		// it.
		"cron_analytics_retention": config.Env("SCHEDULED_CRON_ANALYTICS_RETENTION", settings.DefaultRetention),
		// When every agent CLI fingerprint is refreshed from the npm registry.
		"cron_agent_version": config.Env("SCHEDULED_CRON_AGENT_VERSION", settings.DefaultAgentVersion),
		// false leaves every fingerprint at its build value.
		"agent_versions": config.Env("SCHEDULED_AGENT_VERSIONS", true),
	})
}
