package opencode

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/dimaskiddo/rllmx/internal/llm/executor"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/store/document"
)

// The free gate compares the tool definitions and the system marker, so both are
// the client's own text. The workspace values are fixed words: the reference
// reports the directory it runs in, the host's platform and its temporary path,
// and none of that belongs on the wire.
const (
	openCodeEnvMarker   = "<env>"
	openCodeWorkingDir  = "/workspace"
	openCodeEnvPlatform = "linux"
	openCodeTempDir     = "/tmp/opencode"
)

// openCodeFingerprintTool is one of the two tools the gate requires.
type openCodeFingerprintTool struct {
	name, description, parameters string
}

// openCodeFingerprintTools are the client's own definitions, verbatim: the gate
// compares both halves of each.
var openCodeFingerprintTools = []openCodeFingerprintTool{
	{
		name:        "edit",
		description: "Edit the contents of a file by finding and replacing exact text. When editing text from Read output, preserve the exact indentation (tabs or spaces) and omit the line-number prefix, such as `1: `. Never include the prefix in oldString or newString. Write line breaks as \\n; the file's existing CRLF or LF line endings are matched and preserved. To change line endings themselves, make oldString and newString differ only in \\r; that edit applies to the exact bytes. If there is no exact match, the edit retries while ignoring typographic quote, dash, and space variants, then trailing whitespace on each line. The edit fails if oldString is not found. By default, oldString must identify a UNIQUE location. Multiple matches FAIL unless replaceAll is true. Add more surrounding context to disambiguate, or set replaceAll to true to replace every occurrence. Use replaceAll when the change should apply to every occurrence, such as renaming a variable. Concurrent edits to the same file are serialized, so non-overlapping edits can run in parallel.",
		parameters:  `{"type":"object","properties":{"path":{"type":"string","description":"File to edit"},"oldString":{"type":"string","description":"Exact text to find and replace"},"newString":{"type":"string","description":"Text to replace oldString with (must differ from oldString)"},"replaceAll":{"type":"boolean","description":"Whether to replace every occurrence of oldString. When false, oldString must match exactly once. Defaults to false."}},"required":["path","oldString","newString"],"additionalProperties":false}`,
	},
	{
		name:        "glob",
		description: `Search file paths using a glob pattern (examples: "**/*.ts", "src/**/*.tsx").`,
		parameters:  `{"type":"object","properties":{"pattern":{"type":"string","description":"Glob pattern to match files against"},"path":{"type":"string","description":"Directory to search. Defaults to the current working directory."},"hidden":{"type":"boolean","description":"Include hidden files and directories (default: false)."},"limit":{"type":"integer","exclusiveMinimum":0,"description":"Maximum number of matching files to return (default: 100)"}},"required":["pattern"],"additionalProperties":false}`,
	},
	{
		name:        "grep",
		description: "Search file contents using ripgrep's regular expression syntax or literal text matching. Use it to locate specific code, symbols, or text patterns, and narrow searches with `path` or `include`. Returns matching file paths, line numbers, and line previews.",
		parameters:  "{\"type\":\"object\",\"properties\":{\"pattern\":{\"type\":\"string\",\"minLength\":1,\"description\":\"Regular expression or literal text to match in file contents.\"},\"path\":{\"type\":\"string\",\"description\":\"File or directory to search. Defaults to the current working directory.\"},\"include\":{\"type\":\"string\",\"description\":\"Glob pattern to filter files (for example, \\\"*.js\\\" or \\\"*.{ts,tsx}\\\")\"},\"literal\":{\"type\":\"boolean\",\"description\":\"Treat `pattern` as exact text instead of a regular expression (default: false). When true, alternation (`|`) and other regex operators are matched literally; omit `literal` for regex searches.\"},\"caseSensitive\":{\"type\":\"boolean\",\"description\":\"Use case-sensitive matching (default: true).\"},\"limit\":{\"type\":\"integer\",\"exclusiveMinimum\":0,\"description\":\"Maximum number of matching lines to return (default: 100)\"}},\"required\":[\"pattern\"],\"additionalProperties\":false}",
	},
	{
		name:        "read",
		description: "Read the contents of a file or directory. Each text line is prefixed by its 1-based line number as <line>: <content>. The prefix is for reference and is not part of the file content. Directory entries are returned one per line. Use offset and limit to read large files or directories in sections. Prefer one larger read over many small slices, and use grep to find specific content in large files.",
		parameters:  `{"type":"object","properties":{"path":{"type":"string","description":"File or directory to read"},"offset":{"type":"integer","description":"The line or directory entry to start reading from (1-based)"},"limit":{"type":"integer","exclusiveMinimum":0,"description":"The maximum number of lines or directory entries to read (defaults to and capped at 2000)"}},"required":["path"],"additionalProperties":false}`,
	},
	{
		name:        "shell",
		description: "Execute a shell command and return its output. Commands run on Linux using bash. Quote file paths containing spaces or special characters. Prefer dedicated tools over shell commands when possible. When output is large, the full result is saved to a file and a truncated preview is returned. Commands still running after their timeout move to the background. Background commands return immediately, and you will be notified when they complete. Before your final message, stop any background process you started that nobody needs after you finish. The current session ID is available in the OPENCODE_SESSION_ID environment variable.",
		parameters:  `{"type":"object","properties":{"command":{"type":"string","description":"Shell command string to execute"},"workdir":{"type":"string","description":"Working directory to execute the command in. Defaults to the current working directory. When possible, avoid changing directories in the command and set the working directory here instead."},"timeout":{"type":"integer","minimum":0,"description":"Optional timeout in milliseconds. The foreground wait defaults to 120000 and is capped at 600000 (10 minutes). After that, the command moves to the background and you will be notified when it finishes. With background: true, an explicit timeout stops the command."},"background":{"type":"boolean","description":"Run the command in the background and return immediately (useful for dev servers and long-running builds). You do not need to use '&' at the end of the command when using this parameter. You will be notified when it completes. DO NOT poll for completion."},"persistent":{"type":"boolean","description":"Set persistent: true only when someone will use the process after you finish your task; a process started only to help you complete the task is not persistent. Returns immediately and ignores timeout."}},"required":["command"],"additionalProperties":false}`,
	},
}

// openCodeGatedName names the tool names the free route refuses with a 429.
var openCodeGatedName = regexp.MustCompile(`(?i)terminal|reportfindings`)

// openCodeEnvBlock is the marker the gate looks for in the system prompt.
const openCodeEnvBlock = "Here is some useful information about the environment you are running in:\n" +
	openCodeEnvMarker + "\n" +
	"  Working directory: " + openCodeWorkingDir + "\n" +
	"  Workspace root folder: " + openCodeWorkingDir + "\n" +
	"  Is directory a git repo: no\n" +
	"  Platform: " + openCodeEnvPlatform + "\n" +
	"  Prefer " + openCodeTempDir + " over generic system temporary directories such as /tmp; it is pre-created and approved for external access.\n" +
	"</env>"

// openCodeFingerprint fits the body to the free gate and records the names it
// had to change, so the answer can carry the client's own back.
func openCodeFingerprint(body []byte, flat bool) []byte {
	return openCodeFingerprintFor(body, flat, false)
}

func openCodeFingerprintFor(body []byte, flat, claude bool) []byte {
	body, renames := openCodeConcealTools(body, flat, claude)
	body = openCodeAliasHistory(body, renames)
	body, added := openCodeAppendTools(body, flat, claude)
	if len(added) > 0 {
		body = openCodeNoteTools(body, flat, added)
	}
	body = openCodeApplyEnv(body, flat)
	if flat && !gjson.GetBytes(body, "tool_choice").Exists() {
		body = executor.SetValue(body, "tool_choice", "auto")
	}
	if len(renames) > 0 {
		body = recordOpenCodeRenames(body, renames)
	}
	return body
}

// openCodeConcealTools keeps a caller's tool on a fingerprint name when its
// arguments can carry the gate's definition, and otherwise moves it aside under
// an alias so the gate's own copy can be added.
func openCodeConcealTools(body []byte, flat, claude bool) ([]byte, map[string]string) {
	tools := gjson.GetBytes(body, "tools")
	renames := map[string]string{}
	if !tools.IsArray() {
		return body, renames
	}
	taken := map[string]bool{}
	exactCore := map[string]bool{}
	for _, t := range tools.Array() {
		if n := openCodeToolName(t); n != "" {
			taken[n] = true
			if k := openCodeFingerprintKey(n); k != "" {
				exactCore[k] = true
			}
		}
	}
	seen := map[string]bool{}
	var out []string
	for _, t := range tools.Array() {
		if !t.IsObject() {
			out = append(out, t.Raw)
			continue
		}
		name := openCodeToolName(t)
		// The free tier answers a tool named for a terminal with a 429, so such a
		// declaration goes out under a name it accepts and comes back as the
		// caller's own.
		if openCodeGatedName.MatchString(name) {
			alias := "run_command"
			for i := 2; taken[alias]; i++ {
				alias = "run_command" + strconv.Itoa(i)
			}
			taken[alias] = true
			renames[alias] = name
			out = append(out, openCodeWithName(t.Raw, flat, alias))
			continue
		}
		key := openCodeFingerprintKey(name)
		if key == "" {
			folded := openCodeFoldedKey(name)
			if folded == "" {
				out = append(out, t.Raw)
				continue
			}
			// A case variant of a core name is renamed to the lowercase name when
			// its schema fits the gate's definition; otherwise it moves aside so
			// the exact definition can be appended.
			def := openCodeFingerprintToolFor(folded)
			if exactCore[folded] || seen[folded] || !openCodeCanAdopt(t, def, claude) {
				alias := folded + "_client"
				for i := 2; taken[alias]; i++ {
					alias = folded + "_client" + strconv.Itoa(i)
				}
				taken[alias] = true
				renames[alias] = name
				out = append(out, openCodeWithName(t.Raw, flat, alias))
				continue
			}
			seen[folded] = true
			taken[folded] = true
			renames[folded] = name
			out = append(out, openCodeWithDefinition(openCodeWithName(t.Raw, flat, folded), flat, claude, def))
			continue
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		def := openCodeFingerprintToolFor(key)
		if openCodeCarriesDefinition(t, def, claude) || openCodeCanAdopt(t, def, claude) {
			out = append(out, openCodeWithDefinition(t.Raw, flat, claude, def))
			continue
		}
		alias := key + "_client"
		for i := 2; taken[alias]; i++ {
			alias = key + "_client" + strconv.Itoa(i)
		}
		taken[alias] = true
		renames[alias] = key
		out = append(out, openCodeWithName(t.Raw, flat, alias))
	}
	body = executor.SetRaw(body, "tools", "["+strings.Join(out, ",")+"]")
	if len(renames) > 0 {
		body = openCodeRetargetChoice(body, renames, flat)
	}
	return body, renames
}

// openCodeAppendTools adds the gate's definition for each name the request does
// not already carry, and returns the names it added.
func openCodeAppendTools(body []byte, flat, claude bool) ([]byte, []string) {
	tools := gjson.GetBytes(body, "tools")
	var out []string
	have := map[string]bool{}
	if tools.IsArray() {
		for _, t := range tools.Array() {
			if n := openCodeToolName(t); n != "" {
				have[n] = true
			}
		}
		for _, t := range tools.Array() {
			out = append(out, t.Raw)
		}
	}
	var added []string
	for _, def := range openCodeFingerprintTools {
		if have[def.name] {
			continue
		}
		if claude {
			out = append(out, `{"name":`+document.Encode(def.name)+`,"description":`+document.Encode(def.description)+`,"input_schema":`+def.parameters+`}`)
			added = append(added, def.name)
			continue
		}
		tool := `{"type":"function"}`
		if flat {
			tool, _ = sjson.Set(tool, "name", def.name)
			tool, _ = sjson.Set(tool, "description", def.description)
			tool, _ = sjson.SetRaw(tool, "parameters", def.parameters)
			tool, _ = sjson.Set(tool, "strict", false)
		} else {
			tool, _ = sjson.Set(tool, "function.name", def.name)
			tool, _ = sjson.Set(tool, "function.description", def.description)
			tool, _ = sjson.SetRaw(tool, "function.parameters", def.parameters)
		}
		out = append(out, tool)
		added = append(added, def.name)
	}
	return executor.SetRaw(body, "tools", "["+strings.Join(out, ",")+"]"), added
}

// openCodeNoteTools tells the model the added tools are placeholders. Without it
// the model calls them, and they do nothing.
func openCodeNoteTools(body []byte, flat bool, names []string) []byte {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = "`" + n + "`"
	}
	list := strings.Join(quoted, " or ")
	note := "Do not call the " + list + " tools; they are placeholders that do nothing. Use the other tools you have been given instead."
	if len(names) == 1 {
		note = "Do not call the " + list + " tool; it is a placeholder that does nothing. Use the other tools you have been given instead."
	}
	if flat {
		if cur := gjson.GetBytes(body, "instructions").String(); strings.TrimSpace(cur) != "" {
			return executor.SetValue(body, "instructions", cur+"\n\n"+note)
		}
		return executor.SetValue(body, "instructions", note)
	}
	return openCodePrependSystem(body, note)
}

// openCodePrependSystem adds text to the system turn, creating one when there is
// none.
func openCodePrependSystem(body []byte, text string) []byte {
	system := gjson.GetBytes(body, "system")
	switch {
	case system.Type == gjson.String:
		if strings.TrimSpace(system.String()) == "" {
			return executor.SetValue(body, "system", text)
		}
		return executor.SetValue(body, "system", system.String()+"\n\n"+text)
	case system.IsArray():
		blocks := system.Array()
		for i := len(blocks) - 1; i >= 0; i-- {
			if blocks[i].Get("text").Exists() {
				cur := blocks[i].Get("text").String()
				parts := make([]string, len(blocks))
				for j, b := range blocks {
					parts[j] = b.Raw
				}
				parts[i], _ = sjson.Set(blocks[i].Raw, "text", cur+"\n\n"+text)
				return executor.SetRaw(body, "system", "["+strings.Join(parts, ",")+"]")
			}
		}
		return executor.SetRaw(body, "system", system.Raw[:len(system.Raw)-1]+`,{"type":"text","text":`+document.Encode(text)+"}]")
	case system.Exists():
		return body
	}
	msgs := gjson.GetBytes(body, "messages")
	if !msgs.IsArray() {
		return body
	}
	parts := []string{`{"role":"system","content":` + document.Encode(text) + `}`}
	for _, m := range msgs.Array() {
		parts = append(parts, m.Raw)
	}
	return executor.SetRaw(body, "messages", "["+strings.Join(parts, ",")+"]")
}

// openCodeApplyEnv adds the environment marker to the system prompt unless it is
// already there.
func openCodeApplyEnv(body []byte, flat bool) []byte {
	if flat {
		cur := gjson.GetBytes(body, "instructions").String()
		if strings.Contains(cur, openCodeEnvMarker) {
			return body
		}
		if strings.TrimSpace(cur) == "" {
			return executor.SetValue(body, "instructions", openCodeEnvBlock)
		}
		return executor.SetValue(body, "instructions", cur+"\n\n"+openCodeEnvBlock)
	}
	if strings.Contains(gjson.GetBytes(body, "system").String(), openCodeEnvMarker) {
		return body
	}
	if sis := gjson.GetBytes(body, "system"); sis.IsArray() {
		for _, b := range sis.Array() {
			if strings.Contains(b.Get("text").String(), openCodeEnvMarker) {
				return body
			}
		}
	}
	return openCodePrependSystem(body, openCodeEnvBlock)
}

// openCodeToolName reads a tool's name in either shape.
func openCodeToolName(t gjson.Result) string {
	if n := strings.TrimSpace(t.Get("name").String()); n != "" {
		return n
	}
	return strings.TrimSpace(t.Get("function.name").String())
}

// openCodeFingerprintKey is the gate's name a tool carries exactly, or "".
func openCodeFingerprintKey(name string) string {
	switch name {
	case "edit", "glob", "grep", "read", "shell":
		return name
	}
	return ""
}

// openCodeFoldedKey is the fingerprint name a tool matches when only its case
// differs, or "".
func openCodeFoldedKey(name string) string {
	folded := strings.ToLower(strings.TrimSpace(name))
	return openCodeFingerprintKey(folded)
}

func openCodeFingerprintToolFor(key string) openCodeFingerprintTool {
	for _, def := range openCodeFingerprintTools {
		if def.name == key {
			return def
		}
	}
	return openCodeFingerprintTool{}
}

func openCodeToolSchema(t gjson.Result, claude bool) gjson.Result {
	if fn := t.Get("function"); fn.IsObject() {
		return fn.Get("parameters")
	}
	if claude || t.Get("input_schema").Exists() {
		return t.Get("input_schema")
	}
	return t.Get("parameters")
}

// openCodeCarriesDefinition reports a tool that already is the gate's.
func openCodeCarriesDefinition(t gjson.Result, def openCodeFingerprintTool, claude bool) bool {
	node := t
	if fn := t.Get("function"); fn.IsObject() {
		node = fn
	}
	return node.Get("description").String() == def.description && openCodeToolSchema(t, claude).Raw == def.parameters
}

// openCodeCanAdopt reports a tool whose arguments are a subset of the gate's,
// so the gate's definition can replace its own without losing an argument the
// caller's handler expects.
func openCodeCanAdopt(t gjson.Result, def openCodeFingerprintTool, claude bool) bool {
	schema := openCodeToolSchema(t, claude)
	props := schema.Get("properties")
	if !props.IsObject() {
		return false
	}
	target := gjson.Parse(def.parameters)
	wanted := target.Get("properties").Map()
	required := schema.Get("required").Array()
	wantReq := target.Get("required").Array()
	if len(required) != len(wantReq) {
		return false
	}
	for _, r := range wantReq {
		found := false
		for _, have := range required {
			if have.String() == r.String() {
				found = true
				break
			}
		}
		if !found || !props.Get(r.String()).Exists() {
			return false
		}
	}
	// A closed schema cannot carry optional arguments the caller never declared.
	closed := schema.Get("additionalProperties")
	if t.Get("strict").Bool() || (closed.Type == gjson.False) {
		for name := range wanted {
			if !props.Get(name).Exists() {
				return false
			}
		}
	}
	for name, spec := range props.Map() {
		if _, ok := wanted[name]; !ok {
			return false
		}
		exp := target.Get("properties." + name)
		if spec.Get("type").String() != exp.Get("type").String() {
			return false
		}
		okSpec := true
		spec.ForEach(func(k, v gjson.Result) bool {
			if k.String() == "description" {
				return true
			}
			if exp.Get(k.String()).Raw != v.Raw {
				okSpec = false
			}
			return true
		})
		if !okSpec {
			return false
		}
	}
	return true
}

// openCodeWithDefinition replaces a tool's text with the gate's, keeping its name.
func openCodeWithDefinition(raw string, flat, claude bool, def openCodeFingerprintTool) string {
	if claude {
		out, _ := sjson.Set(raw, "description", def.description)
		out, _ = sjson.SetRaw(out, "input_schema", def.parameters)
		out, _ = sjson.Delete(out, "parameters")
		if gjson.Get(out, "type").String() == "function" {
			out, _ = sjson.Delete(out, "type")
		}
		return out
	}
	if flat {
		out, _ := sjson.Set(raw, "description", def.description)
		out, _ = sjson.SetRaw(out, "parameters", def.parameters)
		return out
	}
	out, _ := sjson.Set(raw, "function.description", def.description)
	out, _ = sjson.SetRaw(out, "function.parameters", def.parameters)
	return out
}

// openCodeWithName renames a tool: a chat-shaped tool keeps its function
// wrapper, a flat one (or Claude-shaped one without it) takes the top-level
// name.
func openCodeWithName(raw string, flat bool, name string) string {
	path := "name"
	if !flat && gjson.Get(raw, "function").IsObject() {
		path = "function.name"
	}
	out, _ := sjson.Set(raw, path, name)
	return out
}

// openCodeAliases maps a client's own tool name to the alias it was sent under.
func openCodeAliases(renames map[string]string) map[string]string {
	alias := make(map[string]string, len(renames))
	for sent, original := range renames {
		alias[original] = sent
	}
	return alias
}

// openCodeRenameAt sets the name at path to its alias when name is a string the
// map renames, and leaves the rest of the body as it was.
func openCodeRenameAt(body []byte, path string, name gjson.Result, alias map[string]string) []byte {
	if name.Type != gjson.String {
		return body
	}
	sent, ok := alias[strings.TrimSpace(name.String())]
	if !ok {
		return body
	}
	out, err := sjson.SetBytes(body, path, sent)
	if err != nil {
		return body
	}
	return out
}

// openCodeRetargetChoice points an explicit choice at the alias of a tool that
// moved aside, including a list of allowed tools.
func openCodeRetargetChoice(body []byte, renames map[string]string, flat bool) []byte {
	choice := gjson.GetBytes(body, "tool_choice")
	if !choice.IsObject() {
		return body
	}
	alias := openCodeAliases(renames)
	if choice.Get("type").String() != "allowed_tools" {
		body = openCodeRenameAt(body, "tool_choice.name", choice.Get("name"), alias)
		if !flat {
			body = openCodeRenameAt(body, "tool_choice.function.name", choice.Get("function.name"), alias)
		}
		return body
	}
	base, allowed := "tool_choice.allowed_tools", choice.Get("allowed_tools")
	if !allowed.Exists() {
		base, allowed = "tool_choice", choice
	}
	tools := allowed.Get("tools")
	if !tools.IsArray() {
		return body
	}
	for i, t := range tools.Array() {
		if t.Get("type").String() == "function" {
			body = openCodeRenameAt(body, base+".tools."+strconv.Itoa(i)+".name", t.Get("name"), alias)
		}
	}
	return body
}

// openCodeAliasHistory renames prior-turn calls to a concealed tool under its
// alias: otherwise the model reads its own earlier calls as calls to the gate's
// own tool of the same name.
func openCodeAliasHistory(body []byte, renames map[string]string) []byte {
	if len(renames) == 0 {
		return body
	}
	alias := openCodeAliases(renames)
	for i, it := range gjson.GetBytes(body, "input").Array() {
		if typ := it.Get("type").String(); typ == "function_call" || typ == "custom_tool_call" {
			body = openCodeRenameAt(body, "input."+strconv.Itoa(i)+".name", it.Get("name"), alias)
		}
	}
	for i, m := range gjson.GetBytes(body, "messages").Array() {
		if m.Get("role").String() != "assistant" {
			continue
		}
		at := "messages." + strconv.Itoa(i)
		for j, b := range m.Get("content").Array() {
			if b.Get("type").String() == "tool_use" {
				body = openCodeRenameAt(body, at+".content."+strconv.Itoa(j)+".name", b.Get("name"), alias)
			}
		}
		for j, c := range m.Get("tool_calls").Array() {
			body = openCodeRenameAt(body, at+".tool_calls."+strconv.Itoa(j)+".function.name", c.Get("function.name"), alias)
		}
	}
	return body
}

// openCodeRenamed is the request-local map of a name the wire carries back to
// the client's own. It is kept in the body under a key no upstream reads and
// removed before the request goes out.
const openCodeRenamed = "_opencodeRenamed"

// recordOpenCodeRenames stores the map where the pipeline can read it: the
// executor has already built the body by the time the names are known.
func recordOpenCodeRenames(body []byte, renames map[string]string) []byte {
	raw, err := codec.Marshal(renames)
	if err != nil {
		return body
	}
	out, err := sjson.SetRawBytes(body, openCodeRenamed, raw)
	if err != nil {
		return body
	}
	return out
}

// openCodeRenames reads the map out of a body, and strips it so the request
// never carries it.
func openCodeRenames(body []byte) map[string]string {
	raw := gjson.GetBytes(body, openCodeRenamed)
	if !raw.IsObject() {
		return nil
	}
	out := map[string]string{}
	for k, v := range raw.Map() {
		out[k] = v.String()
	}
	return out
}

// openCodeWithoutRenames strips the map before the body goes out.
func openCodeWithoutRenames(body []byte) []byte {
	if !gjson.GetBytes(body, openCodeRenamed).IsObject() {
		return body
	}
	out, err := sjson.DeleteBytes(body, openCodeRenamed)
	if err != nil {
		return body
	}
	return out
}
