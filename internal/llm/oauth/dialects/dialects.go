// Package dialects is the one table of login steps the data files may name. It
// is the only place that imports the provider packages, the same way the
// executor's mux builds its table.
package dialects

import (
	"context"

	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/chatgpt"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/cline"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/codebuddy"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/cursor"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/freebuff"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/github"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/gitlab"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/google"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/kilocode"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/kimchi"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/kiro"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/minimax"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/muse"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/nous"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/opencode"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/opendesign"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/qoder"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/xai"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/zcode"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/zed"
)

// Default is every step the data files may name. A test keeps the names equal
// to the ones upstream publishes.
func Default() oauth.Dialects {
	return oauth.Dialects{
		Code: map[string]oauth.CodeDialect{
			"cline": {Exchange: cline.Exchange, Refresh: cline.Refresh},
			"kiro-social": {
				Exchange: kiro.SocialExchange, Refresh: kiro.SocialRefresh,
				CustomURL: kiro.SocialAuthorize, Variant: kiro.Variant, Paste: true,
				Variants:    kiro.Variants(),
				RenewParams: map[string]string{"idp": "authMethod"},
			},
			"zed":            {Exchange: zed.Exchange, Refresh: zed.NoRefresh, Authorize: zed.Authorize},
			"kimchi":         {Exchange: kimchi.Exchange, Refresh: kimchi.NoRefresh},
			"google-ai-plan": {Exchange: google.AIPlanExchange, Refresh: google.AIPlanRefresh, RenewParams: google.AIPlanRenewParams()},
			"chatgpt":        {Exchange: chatgpt.Exchange, Refresh: chatgpt.Refresh, RenewParams: chatgpt.RenewParams()},
			"cursor":         {Exchange: cursor.Exchange, Refresh: cursor.Refresh, RenewParams: map[string]string{"dpopJwk": "dpopJwk"}},
		},
		Device: map[string]oauth.DeviceDialect{
			"freebuff":   {Start: freebuff.Start, Poll: freebuff.Poll},
			"qoder":      {Start: qoder.Start, Poll: qoder.Poll, Refresh: qoder.NoRefresh},
			"kilocode":   {Start: kilocode.Start, Poll: kilocode.Poll},
			"codebuddy":  {Start: codebuddy.Start, Poll: codebuddy.Poll, Refresh: codebuddy.Refresh},
			"minimax":    {Start: minimax.Start, Poll: minimax.Poll},
			"zcode":      {Start: zcode.Start, Poll: zcode.Poll},
			"kiro":       {Start: kiro.Start, Poll: kiro.Poll, Refresh: kiro.Refresh},
			"opencode":   {Start: opencode.Start, Poll: opencode.Poll},
			"opendesign": {Start: opendesign.Start, Poll: opendesign.Poll, Refresh: opendesign.NoRefresh},
		},
		Hooks: map[string]oauth.Hook{
			"codex": func(_ context.Context, _ *oauth.TokenClient, _ oauth.Flow, t oauth.Tokens, _ map[string]string) (oauth.Account, error) {
				return oauth.CodexAccount(t), nil
			},
			"github":      github.Account,
			"muse":        muse.Account,
			"nous":        nous.Account,
			"kilocode":    kilocode.Account,
			"grokCli":     xai.Grok,
			"xai":         xai.Xai,
			"gitlab":      gitlab.Account,
			"google":      google.Account,
			"antigravity": google.AntigravityAccount,
			"kiro":        kiro.Account,
			"kiroSocial":  kiro.SocialAccount,
			"zed":         zed.Account,
			"freebuff":    freebuff.Account,
			"qoder":       qoder.Account,
			"kimchi":      kimchi.Account,
		},
		Refresh: map[string]oauth.RefreshHook{"nous": nous.Renewal},
	}
}
