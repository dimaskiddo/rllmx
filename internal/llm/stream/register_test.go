package stream_test

// The formats live in sub-packages; a test binary that plays an upstream's
// events through the registry imports the ones that have moved.
import (
	_ "github.com/dimaskiddo/rllmx/internal/llm/translate/claude"
	_ "github.com/dimaskiddo/rllmx/internal/llm/translate/gemini"
	_ "github.com/dimaskiddo/rllmx/internal/llm/translate/ollama"
	_ "github.com/dimaskiddo/rllmx/internal/llm/translate/openai"
	_ "github.com/dimaskiddo/rllmx/internal/llm/translate/responses"
)
