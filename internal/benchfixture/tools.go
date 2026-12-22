package benchfixture

import (
	"fmt"
	"strings"
)

// promptSections are the paragraphs SystemPrompt repeats: prose with an
// XML-ish tag per section, as coding-agent prompts are written.
var promptSections = [...]string{
	"<role>\nYou are a coding agent running in the user's terminal. You help with software engineering tasks: fixing bugs, adding features, refactoring, explaining code and running commands. Use the tools to read and change files; never guess at file contents you have not read.\n</role>\n",
	"<communication>\nBe concise. Answer in a few lines unless the user asks for detail. Do not restate the question, do not narrate what you are about to do, and do not apologise. When you finish a task, say what changed and what you could not do, with file paths.\n</communication>\n",
	"<editing>\nBefore editing a file, view it. Keep the existing style: indentation, naming, comment conventions and import grouping. Make the smallest change that solves the problem; do not reformat unrelated code. After editing, run the formatter and the tests that cover the change.\n</editing>\n",
	"<tools>\nPrefer the dedicated tools over shell commands: view instead of cat, grep instead of shell grep, glob instead of find, edit instead of sed. Run independent tool calls in parallel. Paths you pass to tools must be absolute.\n</tools>\n",
	"<testing>\nFind out how the project runs its tests from the README, the Makefile or the CI configuration; never assume a framework. Run the narrowest set of tests first, then the package, then the whole suite when the change is broad. A failing test you did not touch is worth reporting, not fixing silently.\n</testing>\n",
	"<git>\nNever commit, push or change branches unless the user asks. When asked to commit, look at the recent history for the message style, stage only the files you changed and write a message that says why the change exists.\n</git>\n",
	"<safety>\nRefuse to write code that is clearly malicious. Never print secrets or API keys, even when a file you read contains them; refer to them by name. Ask before deleting files or running commands with side effects outside the project directory.\n</safety>\n",
	"<memory>\nIf the project has a CRUSH.md or AGENTS.md file, read it first and follow it: it holds the build commands, the code style and the preferences of the people who work on the project. Suggest additions when you learn something they would want written down.\n</memory>\n",
}

// SystemPrompt is a 20 KB coding-agent system prompt.
func SystemPrompt() string {
	var b strings.Builder
	for i := 0; b.Len() < 20_000; i++ {
		b.WriteString(promptSections[i%len(promptSections)])
	}
	return b.String()
}

// toolDefs are shaped like a coding agent's tools: varied schemas with
// nested objects, arrays, enums and long descriptions.
var toolDefs = [...]struct{ name, desc, schema string }{
	{
		"bash", "Executes a shell command in a persistent session with an optional timeout. Use it for builds, tests, git and package managers; prefer the dedicated tools for reading, searching and editing files. Output longer than 30000 characters is truncated.",
		`{"type":"object","properties":{"command":{"type":"string","description":"The command to execute"},"description":{"type":"string","description":"What the command does, in five to ten words"},"timeout":{"type":"integer","description":"Timeout in milliseconds (max 600000)"},"run_in_background":{"type":"boolean","description":"Start the command as a background job"}},"required":["command","description"]}`,
	},
	{
		"view", "Reads a file with line numbers. Supports an offset and a line limit for large files; renders images. Use ls for directories.",
		`{"type":"object","properties":{"file_path":{"type":"string","description":"Absolute path of the file"},"offset":{"type":"integer","description":"0-based line to start at"},"limit":{"type":"integer","description":"Number of lines to read (default 2000)"}},"required":["file_path"]}`,
	},
	{
		"edit", "Replaces exact text in a file. old_string must match exactly once unless replace_all is set; an empty old_string creates the file. Read the file before editing it.",
		`{"type":"object","properties":{"file_path":{"type":"string","description":"Absolute path of the file"},"old_string":{"type":"string","description":"Text to replace"},"new_string":{"type":"string","description":"Replacement text"},"replace_all":{"type":"boolean","description":"Replace every occurrence"}},"required":["file_path","old_string","new_string"]}`,
	},
	{
		"multiedit", "Applies several find-and-replace edits to one file in order; either all apply or none do.",
		`{"type":"object","properties":{"file_path":{"type":"string"},"edits":{"type":"array","items":{"type":"object","properties":{"old_string":{"type":"string"},"new_string":{"type":"string"},"replace_all":{"type":"boolean"}},"required":["old_string","new_string"]},"minItems":1}},"required":["file_path","edits"]}`,
	},
	{
		"write", "Creates or overwrites a file with the given content and creates parent directories. Read the file first if it exists.",
		`{"type":"object","properties":{"file_path":{"type":"string","description":"Absolute path of the file"},"content":{"type":"string","description":"The full file content"}},"required":["file_path","content"]}`,
	},
	{
		"grep", "Searches file contents with a regular expression (or literal text) and returns matching files sorted by modification time; respects .gitignore.",
		`{"type":"object","properties":{"pattern":{"type":"string","description":"Regex to search for"},"path":{"type":"string","description":"Directory to search (default: project root)"},"include":{"type":"string","description":"File glob, e.g. \"*.{ts,tsx}\""},"literal_text":{"type":"boolean","description":"Match the pattern literally"}},"required":["pattern"]}`,
	},
	{
		"glob", "Finds files by name pattern, sorted by modification time; at most 100 results.",
		`{"type":"object","properties":{"pattern":{"type":"string","description":"Glob such as **/*.go"},"path":{"type":"string","description":"Directory to search"}},"required":["pattern"]}`,
	},
	{
		"ls", "Lists files and directories as a tree, skipping hidden files and common build output.",
		`{"type":"object","properties":{"path":{"type":"string"},"depth":{"type":"integer","minimum":1},"ignore":{"type":"array","items":{"type":"string"},"description":"Glob patterns to skip"}}}`,
	},
	{
		"fetch", "Fetches a URL and returns its content as text, markdown or HTML (up to 100 KB).",
		`{"type":"object","properties":{"url":{"type":"string","format":"uri"},"format":{"type":"string","enum":["text","markdown","html"]},"timeout":{"type":"integer","description":"Seconds (max 120)"}},"required":["url","format"]}`,
	},
	{
		"download", "Downloads a URL to a file, streaming binary content to disk.",
		`{"type":"object","properties":{"url":{"type":"string","format":"uri"},"file_path":{"type":"string"},"timeout":{"type":"integer"}},"required":["url","file_path"]}`,
	},
	{
		"sourcegraph", "Searches public code with Sourcegraph: regex, language, repo and file filters.",
		`{"type":"object","properties":{"query":{"type":"string"},"count":{"type":"integer","minimum":1,"maximum":20},"context_window":{"type":"integer"},"timeout":{"type":"integer"}},"required":["query"]}`,
	},
	{
		"diagnostics", "Returns language-server errors and warnings for a file or the whole project.",
		`{"type":"object","properties":{"file_path":{"type":"string","description":"Omit for the whole project"}}}`,
	},
	{
		"references", "Finds references to a symbol with the language server.",
		`{"type":"object","properties":{"symbol":{"type":"string"},"path":{"type":"string"}},"required":["symbol"]}`,
	},
	{
		"agent", "Starts a sub-agent with read-only tools for a search or research task and returns its final answer.",
		`{"type":"object","properties":{"prompt":{"type":"string","description":"The task, with everything the sub-agent needs to know"}},"required":["prompt"]}`,
	},
	{
		"todos", "Manages the task list for multi-step work; keep exactly one task in progress.",
		`{"type":"object","properties":{"todos":{"type":"array","items":{"type":"object","properties":{"content":{"type":"string"},"status":{"type":"string","enum":["pending","in_progress","completed"]},"active_form":{"type":"string"}},"required":["content","status","active_form"]}}},"required":["todos"]}`,
	},
	{
		"job_output", "Returns the output of a background shell job.",
		`{"type":"object","properties":{"shell_id":{"type":"string"},"wait":{"type":"boolean"}},"required":["shell_id"]}`,
	},
	{
		"job_kill", "Stops a background shell job.",
		`{"type":"object","properties":{"shell_id":{"type":"string"}},"required":["shell_id"]}`,
	},
	{
		"web_search", "Searches the web and returns the top results with titles, URLs and snippets.",
		`{"type":"object","properties":{"query":{"type":"string"},"max_results":{"type":"integer","minimum":1,"maximum":10}},"required":["query"]}`,
	},
	{
		"list_mcp_resources", "Lists the resources an MCP server offers.",
		`{"type":"object","properties":{"server":{"type":"string"}},"required":["server"]}`,
	},
	{
		"read_mcp_resource", "Reads one resource from an MCP server.",
		`{"type":"object","properties":{"server":{"type":"string"},"uri":{"type":"string"}},"required":["server","uri"]}`,
	},
}

// Tools is the 20-tool set every request carries.
func Tools() []Tool {
	out := make([]Tool, len(toolDefs))
	for i, d := range toolDefs {
		out[i] = Tool{Name: d.name, Description: d.desc, Schema: d.schema}
	}
	return out
}

// ToolByName finds one of Tools.
func ToolByName(name string) Tool {
	for _, d := range toolDefs {
		if d.name == name {
			return Tool{Name: d.name, Description: d.desc, Schema: d.schema}
		}
	}
	panic(fmt.Sprintf("benchfixture: no tool %q", name))
}
