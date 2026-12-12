package quota

import (
	"testing"
	"time"
)

func claudeReading(plan string, windows map[string]float64) Reading {
	r := Reading{Plan: plan, Quotas: map[string]Quota{}}
	for name, used := range windows {
		r.Quotas[name] = Share(used, time.Time{})
	}
	return r
}

func TestRoomIsEveryWindowUnderItsShare(t *testing.T) {
	for name, tc := range map[string]struct {
		reading Reading
		want    bool
	}{
		"room":                           {Reading{Quotas: map[string]Quota{"session": {Used: 10, Total: 100}}}, true},
		"a full window":                  {Reading{Quotas: map[string]Quota{"weekly": {Used: 100, Total: 100}}}, false},
		"one full of two":                {Reading{Quotas: map[string]Quota{"a": {Used: 1, Total: 9}, "b": {Used: 9, Total: 9}}}, false},
		"unlimited only":                 {Reading{Quotas: map[string]Quota{"a": {Unlimited: true}}}, false},
		"no total only":                  {Reading{Quotas: map[string]Quota{"a": {Used: 3}}}, false},
		"unlimited beside a bounded one": {Reading{Quotas: map[string]Quota{"a": {Unlimited: true}, "b": {Used: 1, Total: 9}}}, true},
		"no windows":                     {Reading{Quotas: map[string]Quota{}}, false},
		"a message":                      {Reading{Message: "Codex reported no quota", Quotas: map[string]Quota{"a": {Used: 0, Total: 9}}}, false},
	} {
		if got := Room("codex", tc.reading, ""); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestClaudeHasRoomWhenNoWindowThatCoversTheModelIsSpent(t *testing.T) {
	for name, tc := range map[string]struct {
		reading Reading
		model   string
		want    bool
	}{
		"room in both windows":                     {claudeReading("Claude Code", map[string]float64{"Session (5h)": 10, "Weekly (7d)": 40}), "claude-opus-5-5", true},
		"the session is spent":                     {claudeReading("Claude Code", map[string]float64{"Session (5h)": 100, "Weekly (7d)": 40}), "claude-opus-5-5", false},
		"the week is spent":                        {claudeReading("Claude Code", map[string]float64{"Session (5h)": 10, "Weekly (7d)": 100}), "claude-opus-5-5", false},
		"another plan's answer":                    {claudeReading("Free", map[string]float64{"Session (5h)": 10}), "claude-opus-5-5", false},
		"no window at all":                         {claudeReading("Claude Code", nil), "claude-opus-5-5", false},
		"a spent family is its own":                {claudeReading("Claude Code", map[string]float64{"Session (5h)": 10, "Weekly sonnet (7d)": 100}), "claude-sonnet-5-5", false},
		"another family is free":                   {claudeReading("Claude Code", map[string]float64{"Session (5h)": 10, "Weekly sonnet (7d)": 100}), "claude-opus-5-5", true},
		"no model checks them all":                 {claudeReading("Claude Code", map[string]float64{"Session (5h)": 10, "Weekly sonnet (7d)": 100}), "", false},
		"case does not matter":                     {claudeReading("Claude Code", map[string]float64{"SESSION (5H)": 100}), "claude-opus-5-5", false},
		"a spent family named as the display name": {claudeReading("Claude Code", map[string]float64{"Session (5h)": 10, "Weekly claude opus 4.5 (7d)": 100}), "claude-opus-4-5", false},
		"a display name of another family":         {claudeReading("Claude Code", map[string]float64{"Session (5h)": 10, "Weekly claude opus 4.5 (7d)": 100}), "claude-sonnet-4-5", true},
		"a window it does not know":                {claudeReading("Claude Code", map[string]float64{"Session (5h)": 10, "Credits": 100}), "claude-opus-5-5", true},
	} {
		if got := Room("claude", tc.reading, tc.model); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	msg := claudeReading("Claude Code", map[string]float64{"Session (5h)": 10})
	msg.Message = "Claude reported no quota"
	if Room("claude", msg, "claude-opus-5-5") {
		t.Error("an answer with a message was read as room")
	}
}
