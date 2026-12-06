package translate_test

// The formats live in sub-packages, so a test binary that exercises the
// registry imports the ones that have moved. An external test package shares
// the binary with the package's own tests, and its init() runs before them.
// Each move adds one line here.
import (
	_ "github.com/dimaskiddo/rllmx/internal/llm/translate/claude"
	_ "github.com/dimaskiddo/rllmx/internal/llm/translate/commandcode"
	_ "github.com/dimaskiddo/rllmx/internal/llm/translate/cursor"
	_ "github.com/dimaskiddo/rllmx/internal/llm/translate/gemini"
	_ "github.com/dimaskiddo/rllmx/internal/llm/translate/kiro"
	_ "github.com/dimaskiddo/rllmx/internal/llm/translate/ollama"
	_ "github.com/dimaskiddo/rllmx/internal/llm/translate/openai"
	_ "github.com/dimaskiddo/rllmx/internal/llm/translate/responses"
)
