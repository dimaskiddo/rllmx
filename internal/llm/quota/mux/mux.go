// Package mux is the one table that names every provider a quota reading
// answers, and the wiring that needs all of them.
package mux

import (
	"sync"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/antigravity"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/claude"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/clinepass"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/codebuddy"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/codex"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/commandcode"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/cursor"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/deeprelay"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/deepseek"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/freebuff"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/geminicli"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/github"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/glm"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/googleaiplan"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/grokcli"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/groq"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/kimi"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/kiro"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/minimax"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/minimaxcode"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/ollama"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/opencode"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/opendesign"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/openrouter"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/qoder"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/synthetic"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/vercel"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/xiaomi"
	"github.com/dimaskiddo/rllmx/internal/llm/quota/zed"
)

// Table is the dispatch table: every provider id a connection's quota can be
// read for. A provider whose reading needs a handshake of its own is absent
// until that handshake is built.
var Table = sync.OnceValue(func() map[string]quota.Source {
	return map[string]quota.Source{
		"github":              {Auth: quota.AuthOAuth, Run: github.Read},
		"gemini-cli":          {Auth: quota.AuthOAuth, Run: geminicli.Read},
		"google-ai-plan":      {Auth: quota.AuthOAuth, Run: googleaiplan.Read},
		"antigravity":         {Auth: quota.AuthOAuth, Run: antigravity.Read},
		"claude":              {Auth: quota.AuthOAuth, Run: claude.Read},
		"codex":               {Auth: quota.AuthOAuth | quota.AuthKey, Run: codex.Read},
		"kiro":                {Auth: quota.AuthOAuth | quota.AuthKey, Run: kiro.Read},
		"kiro-social":         {Auth: quota.AuthOAuth, Run: kiro.Read},
		"glm":                 {Auth: quota.AuthOAuth | quota.AuthKey, Run: glm.Read},
		"glm-cn":              {Auth: quota.AuthOAuth | quota.AuthKey, Run: glm.Read},
		"minimax":             {Auth: quota.AuthOAuth | quota.AuthKey, Run: minimax.Read},
		"minimax-code":        {Auth: quota.AuthOAuth, Run: minimaxcode.Read},
		"qoder":               {Auth: quota.AuthOAuth | quota.AuthKey, Run: qoder.Read},
		"qoder-cn":            {Auth: quota.AuthOAuth | quota.AuthKey, Run: qoder.Read},
		"xiaomi-mimo":         {Auth: quota.AuthOAuth | quota.AuthKey, Session: true, Run: xiaomi.Read},
		"minimax-code-global": {Auth: quota.AuthOAuth, Run: minimaxcode.Read},
		"minimax-cn":          {Auth: quota.AuthOAuth | quota.AuthKey, Run: minimax.Read},
		"kimi":                {Auth: quota.AuthOAuth | quota.AuthKey, Run: kimi.Read},
		"deepseek":            {Auth: quota.AuthKey, Run: deepseek.Read},
		"opencode-go":         {Auth: quota.AuthKey, Run: opencode.Read},
		"opencode-zen":        {Auth: quota.AuthKey, Run: opencode.Read},
		"zed":                 {Auth: quota.AuthOAuth, Run: zed.Read},
		"cursor":              {Auth: quota.AuthOAuth, Run: cursor.Read},
		"grok-cli":            {Auth: quota.AuthOAuth, Run: grokcli.Read},
		"codebuddy-cn":        {Auth: quota.AuthOAuth | quota.AuthKey, Run: codebuddy.Read},
		"codebuddy-intl":      {Auth: quota.AuthOAuth | quota.AuthKey, Run: codebuddy.Read},
		"clinepass":           {Auth: quota.AuthOAuth | quota.AuthKey, Run: clinepass.Read},
		"cline":               {Auth: quota.AuthOAuth | quota.AuthKey, Run: clinepass.Read},
		"freebuff":            {Auth: quota.AuthOAuth, Run: freebuff.Read},
		"groq":                {Auth: quota.AuthKey, Run: groq.Read},
		"ollama":              {Auth: quota.AuthKey, Run: ollama.Read},
		"vercel-ai-gateway":   {Auth: quota.AuthKey, Run: vercel.Read},
		"commandcode":         {Auth: quota.AuthKey, Run: commandcode.Read},
		"synthetic":           {Auth: quota.AuthKey, Run: synthetic.Read},
		"deeprelay":           {Auth: quota.AuthKey, Run: deeprelay.Read},
		"opendesign-go":       {Auth: quota.AuthKey, Run: opendesign.Read},
		"openrouter":          {Auth: quota.AuthKey, Run: openrouter.Read},
	}
})

// Serves reports whether a reading can be asked for this provider and auth
// type. A dashboard lists exactly the connections a reading answers.
func Serves(provider, authType string) bool {
	f, ok := Table()[provider]
	return ok && f.Auth.Eligible(authType)
}
