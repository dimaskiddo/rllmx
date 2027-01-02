// Package mux is the one table of media adapters: which adapter serves a
// provider for a service. It is the only place that imports the adapter
// packages, the same way executor/mux builds the executor table.
package mux

import (
	"github.com/dimaskiddo/rllmx/internal/llm/media"
	"github.com/dimaskiddo/rllmx/internal/llm/media/antigravity"
	"github.com/dimaskiddo/rllmx/internal/llm/media/chatgptweb"
	"github.com/dimaskiddo/rllmx/internal/llm/media/codex"
	"github.com/dimaskiddo/rllmx/internal/llm/media/fetch"
	"github.com/dimaskiddo/rllmx/internal/llm/media/github"
	"github.com/dimaskiddo/rllmx/internal/llm/media/google"
	"github.com/dimaskiddo/rllmx/internal/llm/media/imaging"
	"github.com/dimaskiddo/rllmx/internal/llm/media/ollama"
	"github.com/dimaskiddo/rllmx/internal/llm/media/openai"
	"github.com/dimaskiddo/rllmx/internal/llm/media/search"
	"github.com/dimaskiddo/rllmx/internal/llm/media/selfhosted"
	"github.com/dimaskiddo/rllmx/internal/llm/media/stt"
	"github.com/dimaskiddo/rllmx/internal/llm/media/tts"
	"github.com/dimaskiddo/rllmx/internal/llm/media/ucweb"
	"github.com/dimaskiddo/rllmx/internal/llm/media/veoaifree"
	"github.com/dimaskiddo/rllmx/internal/llm/media/video"
	"github.com/dimaskiddo/rllmx/internal/llm/media/voyage"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

// Table is the adapter table. It is read-only after New.
type Table struct {
	adapters map[string]map[string]media.Handler
}

// Options carries what an adapter needs from the program: the source that
// trades a Vertex key for a token.
type Options struct {
	VertexTokens video.TokenSource
}

// New builds the table by explicit construction.
func New(o Options) *Table {
	t := &Table{adapters: map[string]map[string]media.Handler{}}
	t.embeddings()
	t.images()
	t.audio()
	t.video(o)
	t.web()
	t.search()
	t.fetch()
	return t
}

// embeddings registers the vector services.
func (t *Table) embeddings() {
	shared := openai.Embeddings{}
	for _, id := range []string{
		"openai", "openrouter", "mistral", "fireworks", "together",
		"nebius", "nvidia", "jina-ai", "vercel-ai-gateway", "tokenrouter", "venice",
	} {
		t.add(shared, id)
	}
	t.add(voyage.Embeddings{}, "voyage-ai")
	t.add(google.Embeddings{}, "gemini")
	t.add(github.Embeddings{}, "github")
	t.add(ollama.Embeddings{}, "ollama-local")
	t.add(selfhosted.Embeddings{}, "selfhosted-embedding")
}

// images registers the image services of the vendors and the bridges.
func (t *Table) images() {
	images := openai.Images{}
	for _, id := range []string{
		"openai", "minimax", "openrouter", "recraft", "vercel-ai-gateway", "xai", "sensenova", "sensenova-intl",
		"tokenrouter", "venice",
	} {
		t.add(images, id)
	}
	t.add(google.Images{}, "gemini")
	for _, a := range []struct {
		adapter  media.Adapter
		provider string
	}{
		{imaging.Stability{}, "stability-ai"},
		{imaging.BlackForestLabs{}, "black-forest-labs"},
		{imaging.Fal{}, "fal-ai"},
		{imaging.HuggingFace{}, "huggingface"},
		{imaging.ComfyUI{}, "comfyui"},
		{imaging.SDWebUI{}, "sdwebui"},
		{imaging.Runway{}, "runwayml"},
		{imaging.Cloudflare{}, "cloudflare-ai"},
		{imaging.NanoBanana{}, "nanobanana"},
		{codex.Images{}, "codex"},
		{antigravity.Images{}, "antigravity"},
	} {
		t.add(a.adapter, a.provider)
	}
}

// audio registers speech and transcription.
func (t *Table) audio() {
	for _, a := range []struct {
		adapter  media.Adapter
		provider string
	}{
		{tts.OpenAI{}, "openai"},
		{tts.LocalOpenAI{}, "selfhosted-tts"},
		{tts.LocalOpenAI{}, "ollama-local"},
		{tts.ElevenLabs{}, "elevenlabs"},
		{tts.Gemini{}, "gemini"},
		{tts.MiniMax{}, "minimax"},
		{tts.MiniMax{}, "minimax-cn"},
		{tts.Xiaomi{}, "xiaomi-mimo"},
		{tts.OpenRouter{}, "openrouter"},
		{tts.XAI{}, "xai"},
		{tts.Cartesia{}, "cartesia"},
		{tts.Inworld{}, "inworld"},
		{tts.PlayHT{}, "playht"},
		{tts.FishAudio{}, "fish-audio"},
		{tts.NVIDIA{}, "nvidia"},
		{tts.Deepgram{}, "deepgram"},
		{tts.Coqui{}, "coqui"},
		{tts.Tortoise{}, "tortoise"},
		{stt.OpenAI{}, "openai"},
		{stt.OpenAI{}, "groq"},
		{stt.OpenAI{}, "selfhosted-stt"},
		{stt.Deepgram{}, "deepgram"},
		{stt.AssemblyAI{}, "assemblyai"},
		{stt.ElevenLabs{}, "elevenlabs"},
		{stt.HuggingFace{}, "huggingface"},
		{stt.Gemini{}, "gemini"},
		{stt.NewCodex(), "codex"},
		{stt.XAI{}, "xai"},
	} {
		t.add(a.adapter, a.provider)
	}
	// A model marker picks a second adapter for the same provider.
	t.adapters["gemini"]["stt|gemini-live"] = stt.GeminiLive{}
}

// video registers the video services.
func (t *Table) video(o Options) {
	t.add(video.XAI{}, "xai")
	t.add(video.OpenRouter{}, "openrouter")
	t.add(video.Vertex{Tokens: o.VertexTokens}, "vertex")
}

// web registers the providers that run on a pasted web session. A session that
// needs a browser or a TLS fingerprint is not registered.
func (t *Table) web() {
	t.add(chatgptweb.Images{}, "chatgpt-web")
	t.add(ucweb.Images{}, "uc-web")
	t.add(ucweb.Videos{}, "uc-web")
	t.add(veoaifree.Images{}, "veoaifree-web")
	t.add(veoaifree.Videos{}, "veoaifree-web")
}

// search registers the dedicated search vendors and the chat searches.
func (t *Table) search() {
	for _, a := range []struct {
		adapter  media.Adapter
		provider string
	}{
		{search.Serper{}, "serper"},
		{search.Brave{}, "brave-search"},
		{search.Desearch{}, "desearch"},
		{search.Jina{}, "jina-reader"},
		{search.Exa{}, "exa"},
		{search.Tavily{}, "tavily"},
		{search.GooglePSE{}, "google-pse"},
		{search.Linkup{}, "linkup"},
		{search.SearchAPI{}, "searchapi"},
		{search.YouCom{}, "youcom"},
		{search.SearXNG{}, "searxng"},
		{search.Xquik{}, "xquik"},
		{search.TinyFish{}, "tinyfish"},
		{search.OllamaSearch{}, "ollama-search"},
		{search.GLM{}, "glm"},
	} {
		t.add(a.adapter, a.provider)
	}
	// A provider without a search endpoint of its own searches through chat.
	t.add(search.Chat{}, "gemini", "antigravity", "openai", "xai", "kimi", "minimax",
		"perplexity", "perplexity-agent", "vercel-ai-gateway")
}

// fetch registers the page readers.
func (t *Table) fetch() {
	for _, a := range []struct {
		adapter  media.Adapter
		provider string
	}{
		{fetch.Firecrawl{}, "firecrawl"},
		{fetch.Jina{}, "jina-reader"},
		{fetch.Tavily{}, "tavily"},
		{fetch.Exa{}, "exa"},
		{fetch.Ollama{}, "ollama"},
		{fetch.TinyFish{}, "tinyfish"},
		{fetch.Local{}, "local-fetch"},
	} {
		t.add(a.adapter, a.provider)
	}
}

// add registers one adapter for providers of the kind it serves.
func (t *Table) add(a media.Handler, providers ...string) {
	for _, id := range providers {
		if t.adapters[id] == nil {
			t.adapters[id] = map[string]media.Handler{}
		}
		t.adapters[id][a.Kind()] = a
	}
}

// For returns the adapter of one provider and service. A transport marker may
// pick a second adapter (gemini-live); a user node speaks the OpenAI body for
// both node kinds that serve embeddings.
func (t *Table) For(provider, kind, transport string) (media.Handler, bool) {
	if transport != "" {
		if a, ok := t.adapters[provider][kind+"|"+transport]; ok {
			return a, true
		}
	}
	if a, ok := t.adapters[provider][kind]; ok {
		return a, true
	}
	if kind == upstream.KindEmbedding {
		if k := upstream.NodeKind(provider); k == upstream.NodeTypeEmbedding || k == upstream.NodeTypeOpenAI {
			return openai.Embeddings{}, true
		}
	}
	return nil, false
}
