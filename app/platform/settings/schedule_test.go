package settings

import (
	"maps"
	"strings"
	"testing"

	"rllmx/tests"
)

func scheduleValues(over map[string]any) tests.Config {
	m := map[string]any{}
	maps.Copy(m, over)
	return tests.Config{Values: m}
}

func TestTheSchedulerDefaultsAreTwoHourlyAndDaily(t *testing.T) {
	s := LoadSchedule(scheduleValues(nil))
	if !s.Enabled || s.Housekeeping != "0 */2 * * *" || s.Retention != "0 3 * * *" || s.Vacuum != "0 2 * * *" {
		t.Fatalf("defaults = %+v", s)
	}
	if !s.AgentVersions || s.AgentVersion != "0 */6 * * *" {
		t.Fatalf("agent version defaults = %+v", s)
	}
	if len(s.Warnings) != 0 {
		t.Fatalf("defaults warned: %v", s.Warnings)
	}
}

func TestEveryCronTheFacadeRunsIsAccepted(t *testing.T) {
	for _, expr := range []string{
		"0 2 * * *",
		"0 30 2 * * *",
		"@every 90m",
		"@daily",
		"CRON_TZ=Asia/Jakarta 0 2 * * *",
	} {
		s := LoadSchedule(scheduleValues(map[string]any{
			"scheduled.cron_housekeeping": expr,
			"scheduled.cron_vacuum":       expr,
		}))
		if s.Housekeeping != expr || s.Vacuum != expr {
			t.Errorf("%q was replaced: %+v", expr, s)
		}
		if len(s.Warnings) != 0 {
			t.Errorf("%q warned: %v", expr, s.Warnings)
		}
	}
}

func TestABadCronFallsBackToItsDefaultAndIsReported(t *testing.T) {
	const marker = "zz-not-a-cron"
	for _, key := range []struct{ config, env, def string }{
		{"scheduled.cron_housekeeping", "SCHEDULED_CRON_HOUSEKEEPING", DefaultHousekeeping},
		{"scheduled.cron_analytics_retention", "SCHEDULED_CRON_ANALYTICS_RETENTION", DefaultRetention},
		{"scheduled.cron_agent_version", "SCHEDULED_CRON_AGENT_VERSION", DefaultAgentVersion},
	} {
		for _, bad := range []string{marker, "61 * * * *", "@sometimes"} {
			s := LoadSchedule(scheduleValues(map[string]any{key.config: bad}))
			got := s.Housekeeping
			switch key.config {
			case "scheduled.cron_analytics_retention":
				got = s.Retention
			case "scheduled.cron_agent_version":
				got = s.AgentVersion
			}
			if got != key.def {
				t.Errorf("%s=%q gave %q", key.env, bad, got)
			}
			if len(s.Warnings) != 1 || !strings.Contains(s.Warnings[0], key.env) || !strings.Contains(s.Warnings[0], key.def) {
				t.Errorf("%s=%q warnings = %v", key.env, bad, s.Warnings)
			}
			if strings.Contains(s.Warnings[0], marker) {
				t.Errorf("the notice repeats the value: %v", s.Warnings)
			}
		}
	}
}

func TestAnEmptyVacuumCronUsesTheDefaultAndABadOneIsReported(t *testing.T) {
	if s := LoadSchedule(scheduleValues(map[string]any{"scheduled.cron_vacuum": ""})); s.Vacuum != DefaultVacuum || len(s.Warnings) != 0 {
		t.Fatalf("empty vacuum = %+v", s)
	}
	s := LoadSchedule(scheduleValues(map[string]any{"scheduled.cron_vacuum": "nope"}))
	if s.Vacuum != DefaultVacuum || len(s.Warnings) != 1 || !strings.Contains(s.Warnings[0], "SCHEDULED_CRON_VACUUM") || !strings.Contains(s.Warnings[0], DefaultVacuum) {
		t.Fatalf("bad vacuum = %+v", s)
	}
}

func TestAnUnreadableEnabledValueKeepsTheSchedulerOn(t *testing.T) {
	s := LoadSchedule(scheduleValues(map[string]any{"scheduled.enabled": "maybe"}))
	if !s.Enabled {
		t.Fatal("a typo switched the scheduler off")
	}
	if len(s.Warnings) != 1 || !strings.Contains(s.Warnings[0], "SCHEDULED_ENABLED") {
		t.Fatalf("warnings = %v", s.Warnings)
	}
	off := LoadSchedule(scheduleValues(map[string]any{"scheduled.enabled": false}))
	if off.Enabled {
		t.Fatal("an explicit false did not switch the scheduler off")
	}
}

func TestTheAgentVersionLookupCanBeSwitchedOff(t *testing.T) {
	if s := LoadSchedule(scheduleValues(map[string]any{"scheduled.agent_versions": false})); s.AgentVersions {
		t.Fatal("an explicit false left the lookup on")
	}
	s := LoadSchedule(scheduleValues(map[string]any{"scheduled.agent_versions": "maybe"}))
	if !s.AgentVersions || len(s.Warnings) != 1 || !strings.Contains(s.Warnings[0], "SCHEDULED_AGENT_VERSIONS") {
		t.Fatalf("a typo turned the lookup off: %+v", s)
	}
}
