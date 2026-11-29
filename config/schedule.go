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
		// Upkeep of both store files: optimize, checkpoint, statistics and the
		// free-page return.
		"cron_housekeeping": config.Env("SCHEDULED_CRON_HOUSEKEEPING", settings.DefaultHousekeeping),
		// The daily usage pass: prune old rows, return pages, refresh statistics.
		"cron_analytics_retention": config.Env("SCHEDULED_CRON_ANALYTICS_RETENTION", settings.DefaultRetention),
		// A full vacuum of the main SQLite file. It always runs once at start.
		"cron_vacuum": config.Env("SCHEDULED_CRON_VACUUM", settings.DefaultVacuum),
		// When every agent CLI fingerprint is refreshed from the npm registry.
		"cron_agent_version": config.Env("SCHEDULED_CRON_AGENT_VERSION", settings.DefaultAgentVersion),
		// false leaves every fingerprint at its build value.
		"agent_versions": config.Env("SCHEDULED_AGENT_VERSIONS", true),
	})
}
