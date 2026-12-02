package agent

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func piOutputEvents(output string) []string {
	return []string{
		`{"type":"message_end","message":{"role":"assistant","provider":"openai-codex","model":"gpt-6.1-sol","stopReason":"toolUse","content":[{"type":"toolCall","id":"final-1","name":"no_mistakes_output","arguments":` + output + `}],"usage":{"input":11,"output":7,"cacheRead":9,"cacheWrite":2}}}`,
		`{"type":"tool_execution_end","toolCallId":"final-1","toolName":"no_mistakes_output","isError":false,"result":{"content":[],"details":{"output":` + output + `},"terminate":true}}`,
	}
}

const piStrictVersion = "0.99.1"

// writePiOutputFixture fakes a Pi binary that answers --version with version,
// records each run's argv and prompt in its working directory, and replays
// strictEvents when launched with the output extension and promptEvents
// otherwise.
func writePiOutputFixture(t *testing.T, version string, strictEvents, promptEvents []string, session string) string {
	t.Helper()
	if session != "" {
		header := `{"type":"session","id":"` + session + `"}`
		strictEvents = append([]string{header}, strictEvents...)
		promptEvents = append([]string{header}, promptEvents...)
	}
	posixEvents := func(events []string) string {
		var b strings.Builder
		for _, event := range events {
			b.WriteString("printf '%s\\n' '" + strings.ReplaceAll(event, "'", "'\\''") + "'\n")
		}
		return b.String()
	}
	windowsEvents := func(events []string) string {
		var b strings.Builder
		for _, event := range events {
			b.WriteString("echo " + event + "\r\n")
		}
		return b.String()
	}
	posix := "#!/bin/sh\n" +
		"if [ \"$1\" = \"--version\" ]; then echo " + version + "; exit 0; fi\n" +
		"cat > pi-prompt.txt\nprintf '%s\\n' \"$@\" > pi-argv.txt\necho run >> pi-runs.txt\n" +
		"case \" $* \" in *\" --extension \"*)\n" + posixEvents(strictEvents) + ";;\n*)\n" + posixEvents(promptEvents) + ";;\nesac\n"
	windows := "@echo off\r\n" +
		"if \"%1\"==\"--version\" (echo " + version + "& exit /b 0)\r\n" +
		"more > pi-prompt.txt\r\necho %* > pi-argv.txt\r\necho run>> pi-runs.txt\r\n" +
		"echo %* | findstr /C:\"--extension\" >nul && goto strict\r\n" +
		windowsEvents(promptEvents) + "exit /b 0\r\n:strict\r\n" + windowsEvents(strictEvents)
	return writeFakePi(t, t.TempDir(), posix, windows)
}

func piTextEvents(text string) []string {
	encoded, _ := json.Marshal(text)
	return []string{`{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":` + string(encoded) + `}],"usage":{"input":11,"output":7}}}`}
}

func piOutputPathMessages(events *[]LifecycleEvent) func(LifecycleEvent) {
	return func(event LifecycleEvent) {
		if event.Phase == piLifecycleOutputPath || event.Phase == LifecyclePhaseFallback {
			*events = append(*events, event)
		}
	}
}

func readPiRuns(t *testing.T, cwd string) int {
	t.Helper()
	runs, err := os.ReadFile(filepath.Join(cwd, "pi-runs.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return len(strings.Fields(string(runs)))
}

func TestPiAgent_StructuredOutputUsesAnEphemeralExtension(t *testing.T) {
	const sessionID = "019ff2f3-5f31-744b-90b8-679074ff7686"
	cwd := t.TempDir()
	bin := writePiOutputFixture(t, piStrictVersion, piOutputEvents(`{"ok":true}`), piTextEvents(`{"ok":true}`), sessionID)
	pa := &piAgent{bin: bin, extraArgs: []string{"--no-extensions"}}
	var logged []LifecycleEvent
	result, err := pa.Run(context.Background(), RunOpts{
		Prompt: "review", CWD: cwd,
		JSONSchema:  json.RawMessage(`{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]}`),
		Session:     &SessionRef{ID: sessionID},
		OnLifecycle: piOutputPathMessages(&logged),
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(result.Output) != `{"ok":true}` || result.Model != "gpt-6.1-sol" || result.ModelProvider != "openai-codex" {
		t.Fatalf("structured result: %+v", result)
	}
	if result.SessionID != sessionID || !result.Resumed || result.SessionUsageCumulative {
		t.Fatalf("session: %+v", result)
	}
	if result.Usage.InputTokens != 22 || result.Usage.OutputTokens != 7 || result.Usage.CacheReadTokens != 9 || result.Usage.CacheCreationTokens != 2 {
		t.Fatalf("usage: %+v", result.Usage)
	}
	argv, err := os.ReadFile(filepath.Join(cwd, "pi-argv.txt"))
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Fields(string(argv))
	if len(args) < 2 || args[len(args)-2] != "--extension" {
		t.Fatalf("missing managed extension: %q", argv)
	}
	path := strings.Trim(args[len(args)-1], `"`)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("extension was not removed: %s: %v", path, err)
	}
	if len(logged) != 1 || !strings.Contains(logged[0].Message, "strict schema-constrained no_mistakes_output") {
		t.Fatalf("step log must name the strict path: %+v", logged)
	}
}

func TestPiAgent_OlderPiUsesThePromptInlinedSchema(t *testing.T) {
	for _, version := range []string{"0.81.9", "0.82.0-beta", "v0.82.0-rc.1", "unknown"} {
		t.Run(version, func(t *testing.T) {
			cwd := t.TempDir()
			bin := writePiOutputFixture(t, version, piOutputEvents(`{"ok":false}`), piTextEvents("```json\n{\"ok\":true}\n```"), "")
			var logged []LifecycleEvent
			result, err := (&piAgent{bin: bin}).Run(context.Background(), RunOpts{
				Prompt: "review", CWD: cwd,
				JSONSchema:  json.RawMessage(`{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]}`),
				OnLifecycle: piOutputPathMessages(&logged),
			})
			if err != nil {
				t.Fatal(err)
			}
			if string(result.Output) != `{"ok":true}` {
				t.Fatalf("prompt-path output: %+v", result)
			}
			argv, err := os.ReadFile(filepath.Join(cwd, "pi-argv.txt"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(argv), "--extension") {
				t.Fatalf("older Pi was given the output extension: %q", argv)
			}
			prompt, err := os.ReadFile(filepath.Join(cwd, "pi-prompt.txt"))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(prompt), `"required": [`) {
				t.Fatalf("prompt path must inline the schema: %s", prompt)
			}
			if len(logged) != 1 || !strings.Contains(logged[0].Message, "prompt-inlined schema") || !strings.Contains(logged[0].Message, version) {
				t.Fatalf("step log must name the prompt path and why: %+v", logged)
			}
		})
	}
}

func TestPiAgent_RestrictedToolsUseThePromptInlinedSchema(t *testing.T) {
	for flag, extra := range map[string][]string{
		"--no-tools": {"--no-tools"},
		"-nt":        {"-nt"},
		"--tools":    {"--tools", "read"},
		"-t":         {"--model", "m", "-t", "read,grep"},
	} {
		t.Run(flag, func(t *testing.T) {
			cwd := t.TempDir()
			bin := writePiOutputFixture(t, piStrictVersion, piTextEvents("TOOL_NOT_AVAILABLE"), piTextEvents(`{"ok":true}`), "")
			var logged []LifecycleEvent
			result, err := (&piAgent{bin: bin, extraArgs: extra}).Run(context.Background(), RunOpts{
				Prompt: "review", CWD: cwd,
				JSONSchema:  json.RawMessage(`{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]}`),
				OnLifecycle: piOutputPathMessages(&logged),
			})
			if err != nil {
				t.Fatal(err)
			}
			if string(result.Output) != `{"ok":true}` {
				t.Fatalf("output: %s", result.Output)
			}
			if len(logged) != 1 || !strings.Contains(logged[0].Message, "prompt-inlined schema") || !strings.Contains(logged[0].Message, "configured "+flag+" ") {
				t.Fatalf("step log must name the prompt path and the flag: %+v", logged)
			}
		})
	}
}

func TestPiAgent_AToolFlagValueIsNotARestriction(t *testing.T) {
	if flag := piToolRestrictionArg([]string{"--system-prompt", "--no-tools", "--no-builtin-tools"}); flag != "" {
		t.Fatalf("a flag's value was read as a tool restriction: %q", flag)
	}
}

func TestPiVersionSupportsStrictOutput(t *testing.T) {
	for version, want := range map[string]bool{
		"0.82.0": true, "0.82.1": true, "0.99.1": true, "1.0.0": true, "v0.82.0": true,
		"0.83.0-beta": true, "0.82.0+build.7": true,
		"0.82.0-beta": false, "0.81.9": false, "0.9.0": false, "": false, "0.82": false, "x.y.z": false,
	} {
		if got := piVersionSupportsStrictOutput(version); got != want {
			t.Errorf("%q = %v, want %v", version, got, want)
		}
	}
}

func TestPiAgent_ProviderWithoutStrictToolsFallsBackToThePromptPath(t *testing.T) {
	cwd := t.TempDir()
	refusal := `{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"Tool \"no_mistakes_output\" requires JSON-schema constrained sampling, but strict tools are unsupported.","content":[]}}`
	bin := writePiOutputFixture(t, piStrictVersion, []string{refusal}, piTextEvents(`{"ok":true}`), "")
	pa := &piAgent{bin: bin}
	schema := json.RawMessage(`{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]}`)
	var logged []LifecycleEvent
	result, err := pa.Run(context.Background(), RunOpts{Prompt: "review", CWD: cwd, JSONSchema: schema, OnLifecycle: piOutputPathMessages(&logged)})
	if err != nil {
		t.Fatal(err)
	}
	if string(result.Output) != `{"ok":true}` {
		t.Fatalf("fallback output: %+v", result)
	}
	if len(logged) != 2 || logged[0].Phase != piLifecycleOutputPath || logged[1].Phase != LifecyclePhaseFallback ||
		!strings.Contains(logged[1].Message, "prompt-inlined schema") {
		t.Fatalf("step log must record the fallback: %+v", logged)
	}
	if runs := readPiRuns(t, cwd); runs != 2 {
		t.Fatalf("runs = %d, want the refused strict run plus the prompt run", runs)
	}

	logged = nil
	if _, err := pa.Run(context.Background(), RunOpts{Prompt: "review", CWD: cwd, JSONSchema: schema, OnLifecycle: piOutputPathMessages(&logged)}); err != nil {
		t.Fatal(err)
	}
	if runs := readPiRuns(t, cwd); runs != 3 {
		t.Fatalf("runs = %d; a known refusal must go straight to the prompt path", runs)
	}
	if len(logged) != 1 || !strings.Contains(logged[0].Message, "prompt-inlined schema (provider/model cannot take strict") {
		t.Fatalf("step log must name the cached prompt path: %+v", logged)
	}
}

func TestPreparePiOutputKeepsTheSchemaContract(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"required":{"type":"string","enum":["yes","no"]},"optional":{"type":"array","items":{"type":"integer"}}},"required":["required"]}`)
	path, cleanup, err := preparePiOutput(schema, false)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	prefix := "const parameters = "
	_, tail, found := strings.Cut(string(content), prefix)
	if !found {
		t.Fatal("missing schema declaration")
	}
	// The embedded template is checked out with CRLF line endings on Windows.
	line, _, _ := strings.Cut(tail, "\n")
	parameters := strings.TrimSuffix(strings.TrimRight(line, "\r"), ";")
	// The declaration is the provider's strict function contract: every
	// property is required with its concrete type and extra keys are
	// refused. The run's own validation schema still accepts a missing
	// optional field, but output conforming to the declaration must too.
	for _, tc := range []struct {
		output string
		valid  bool
	}{
		{`{"required":"yes"}`, false},
		{`{"required":"yes","optional":null}`, false},
		{`{"required":"yes","optional":[]}`, true},
		{`{"required":"yes","optional":[1]}`, true},
		{`{"required":"yes","optional":null,"surprise":1}`, false},
		{`{}`, false},
		{`{"required":null}`, false},
		{`{"required":"maybe"}`, false},
		{`{"required":"yes","optional":"wrong"}`, false},
	} {
		err := validateStructuredOutput(json.RawMessage(tc.output), json.RawMessage(parameters))
		if (err == nil) != tc.valid {
			t.Errorf("%s valid=%v: %v", tc.output, tc.valid, err)
		}
	}
}

func TestPreparePiOutputWithoutSchemaCreatesNothing(t *testing.T) {
	path, cleanup, err := preparePiOutput(nil, false)
	if err != nil || path != "" || cleanup == nil {
		t.Fatalf("empty schema: %q %v", path, err)
	}
	cleanup()
	if _, _, err := preparePiOutput(json.RawMessage(`not json`), false); err == nil {
		t.Fatal("malformed schema accepted")
	}
}

func TestPiAgent_StrictRunWithoutTheOutputToolIsASchemaRejection(t *testing.T) {
	good := piOutputEvents(`{"ok":true}`)
	for name, events := range map[string][]string{
		"plain text": piTextEvents(`{"ok":true}`),
		"batched then text": {
			strings.Replace(good[0], `"content":[`, `"content":[{"type":"toolCall","id":"read-1","name":"read"},`, 1),
			good[1],
			piTextEvents(`{"ok":true}`)[0],
		},
	} {
		t.Run(name, func(t *testing.T) {
			bin := writePiOutputFixture(t, piStrictVersion, events, piTextEvents(`{"ok":true}`), "")
			result, err := (&piAgent{bin: bin}).Run(context.Background(), RunOpts{
				Prompt: "review", CWD: t.TempDir(), JSONSchema: json.RawMessage(`{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]}`),
			})
			if err == nil || !IsStructuredOutputRejected(err) || !strings.Contains(err.Error(), "no_mistakes_output") {
				t.Fatalf("a strict run without the output tool must be a schema rejection: %v", err)
			}
			if result == nil || result.Output != nil || !result.UsageReported {
				t.Fatalf("rejection must keep usage and carry no output: %+v", result)
			}
		})
	}
}

// strictPiToolViolations walks the declaration the strict output tool carries
// and reports every level that violates the provider's strict function
// contract: objects must forbid additional properties and require every
// declared property, because strict-capable pi-ai before 0.84.4 forwards these
// parameters verbatim instead of normalizing them first.
func strictPiToolViolations(value any, path string) []string {
	schema, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	var violations []string
	if schema["type"] == "object" || schema["properties"] != nil {
		if schema["additionalProperties"] != false {
			violations = append(violations, path+": additionalProperties must be false")
		}
		properties, _ := schema["properties"].(map[string]any)
		required := map[string]bool{}
		if names, ok := schema["required"].([]any); ok {
			for _, name := range names {
				if s, ok := name.(string); ok {
					required[s] = true
				}
			}
		}
		for name := range properties {
			if !required[name] {
				violations = append(violations, path+": required must name property "+name)
			}
		}
	}
	if properties, ok := schema["properties"].(map[string]any); ok {
		for name, property := range properties {
			violations = append(violations, strictPiToolViolations(property, path+"/properties/"+name)...)
		}
	}
	if items, ok := schema["items"]; ok {
		violations = append(violations, strictPiToolViolations(items, path+"/items")...)
	}
	return violations
}

// piDeclaredToolSchema reads the parameters the generated output extension
// declares, the exact schema Pi forwards to the provider.
func piDeclaredToolSchema(t *testing.T, path string) map[string]any {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, tail, found := strings.Cut(string(content), "const parameters = ")
	if !found {
		t.Fatal("extension declares no tool parameters")
	}
	line, _, _ := strings.Cut(tail, "\n")
	var declaration map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSuffix(strings.TrimRight(line, "\r"), ";")), &declaration); err != nil {
		t.Fatal(err)
	}
	return declaration
}

func TestPreparePiOutputDeclaresAStrictValidSchema(t *testing.T) {
	t.Parallel()
	schema := json.RawMessage(`{
		"type": "object",
		"properties": {
			"findings": {"type": "array", "items": {"type": "object",
				"properties": {"id": {"type": "string"}, "severity": {"type": "string", "enum": ["error", "warning"]}},
				"required": ["severity"]}},
			"note": {"type": "string", "description": "optional remark"}
		},
		"required": ["findings"]
	}`)
	path, cleanup, err := preparePiOutput(schema, false)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	declaration := piDeclaredToolSchema(t, path)
	if violations := strictPiToolViolations(declaration, "/"); len(violations) > 0 {
		t.Fatalf("strict declaration violates the function contract: %s", strings.Join(violations, "; "))
	}

	properties := declaration["properties"].(map[string]any)
	note := properties["note"].(map[string]any)
	if note["description"] != "optional remark" {
		t.Fatalf("optional property lost its description: %v", note)
	}
	if note["type"] != "string" {
		t.Fatalf("optional property must keep its concrete type for legacy Pi: %v", note)
	}
	items := properties["findings"].(map[string]any)["items"].(map[string]any)
	itemProperties := items["properties"].(map[string]any)
	id := itemProperties["id"].(map[string]any)
	if id["type"] != "string" {
		t.Fatalf("optional item property must keep its concrete type for legacy Pi: %v", id)
	}
	parameters, err := json.Marshal(declaration)
	if err != nil {
		t.Fatal(err)
	}
	// Exercise both the emitted tool contract and the run's validation schema.
	// Legacy Pi cannot validate null array arguments safely; never invite them.
	for _, output := range []string{
		`{"findings":[],"note":""}`,
		`{"findings":[{"id":"","severity":"warning"}],"note":""}`,
	} {
		for _, contract := range []json.RawMessage{parameters, schema} {
			if err := validateStructuredOutput(json.RawMessage(output), contract); err != nil {
				t.Fatalf("concrete output %s rejected: %v", output, err)
			}
		}
	}
	for _, output := range []string{
		`{"findings":null,"note":""}`,
		`{"findings":[],"note":null}`,
		`{"findings":[{"id":null,"severity":"warning"}],"note":""}`,
	} {
		if err := validateStructuredOutput(json.RawMessage(output), parameters); err == nil {
			t.Fatalf("legacy Pi declaration must reject null: %s", output)
		}
	}
	severity := itemProperties["severity"].(map[string]any)
	if enum, _ := severity["enum"].([]any); len(enum) != 2 || enum[0] != "error" || enum[1] != "warning" {
		t.Fatalf("required enum property must stay unchanged: %v", severity)
	}
}

func TestPiParser_OnlyAcceptsTheFinalSuccessfulTerminatingOutput(t *testing.T) {
	good := piOutputEvents(`{"ok":true}`)
	for _, tc := range []struct {
		name   string
		events []string
		want   string
	}{
		{"valid", good, `{"ok":true}`},
		{"failed", []string{good[0], strings.Replace(good[1], `"isError":false`, `"isError":true`, 1)}, ""},
		{"unterminated", []string{good[0], strings.Replace(good[1], `"terminate":true`, `"terminate":false`, 1)}, ""},
		{"wrong call", []string{good[0], strings.Replace(good[1], `"toolCallId":"final-1"`, `"toolCallId":"other"`, 1)}, ""},
		{"wrong tool", []string{good[0], strings.Replace(good[1], `"toolName":"no_mistakes_output"`, `"toolName":"bash"`, 1)}, ""},
		{"later assistant", append(append([]string{}, good...), `{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"later"}]}}`), ""},
		{"mixed batch", []string{strings.Replace(good[0], `"content":[`, `"content":[{"type":"toolCall","id":"read-1","name":"read"},`, 1), good[1]}, ""},
		{"missing result", good[:1], ""},
		{"result without call", good[1:], ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &piParser{}
			if err := p.parse(context.Background(), strings.NewReader(strings.Join(tc.events, "\n"))); err != nil {
				t.Fatal(err)
			}
			if got := p.finalOutputToolText(); got != tc.want {
				t.Fatalf("output = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPiVersionSupportsSettleReminder(t *testing.T) {
	for version, want := range map[string]bool{
		"0.87.0": true, "v0.87.0": true, "0.87.1": true, "1.7.0": true, "0.88.0-beta": true,
		"0.87.0-beta": false, "0.86.9": false, "0.82.0": false, "": false, "unknown": false,
	} {
		if got := piVersionSupportsSettleReminder(version); got != want {
			t.Errorf("%q = %v, want %v", version, got, want)
		}
	}
}

// Messages as Pi passes them to agent_before_settle in event.context.llmMessages,
// in the shape captured from a real Pi 1.7.0 run.
const (
	piSettlePrompt   = `{"role":"user","content":[{"type":"text","text":"review"}]}`
	piSettleText     = `{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"I reviewed it and I am done."}]}`
	piSettleReminder = `{"role":"user","content":[{"type":"text","text":"Call no_mistakes_output now."}]}`
	piSettleCall     = `{"role":"assistant","stopReason":"toolUse","content":[{"type":"toolCall","id":"call_2","name":"no_mistakes_output","arguments":{"ok":true}}]}`
	piSettleResult   = `{"role":"toolResult","toolCallId":"call_2","toolName":"no_mistakes_output","content":[{"type":"text","text":"{\"ok\":true}"}],"isError":false}`
)

// piSettleDriver loads a generated output extension against a stub
// ExtensionAPI and feeds each agent_before_settle event in turn to the handler
// it registered, printing what it registered and every handler result.
const piSettleDriver = `
import fs from "node:fs";
import { pathToFileURL } from "node:url";
const [extension, eventsFile] = process.argv.slice(2);
const tools = [], handlers = {};
const pi = { registerTool: (tool) => tools.push(tool.name), on: (name, handler) => { (handlers[name] ??= []).push(handler); } };
(await import(pathToFileURL(extension).href)).default(pi);
const results = [];
for (const event of JSON.parse(fs.readFileSync(eventsFile, "utf8"))) {
	for (const handler of handlers.agent_before_settle ?? []) results.push((await handler(event, {})) ?? null);
}
console.log(JSON.stringify({ tools, handlers: Object.keys(handlers), results }));
`

type piSettleEvent struct {
	Type     string            `json:"type"`
	Outcome  string            `json:"outcome"`
	Entries  []json.RawMessage `json:"entries"`
	Continue bool              `json:"continue"`
	Context  struct {
		LLMMessages []json.RawMessage `json:"llmMessages"`
	} `json:"context"`
}

func piSettle(outcome string, messages ...string) piSettleEvent {
	event := piSettleEvent{Type: "agent_before_settle", Outcome: outcome, Entries: []json.RawMessage{}}
	for _, message := range messages {
		event.Context.LLMMessages = append(event.Context.LLMMessages, json.RawMessage(message))
	}
	return event
}

type piSettleRun struct {
	Tools    []string `json:"tools"`
	Handlers []string `json:"handlers"`
	Results  []*struct {
		Entries []struct {
			Type       string `json:"type"`
			CustomType string `json:"customType"`
			Content    string `json:"content"`
			Display    bool   `json:"display"`
		} `json:"entries"`
		Continue bool `json:"continue"`
	} `json:"results"`
}

// runPiSettleHandler runs the extension preparePiOutput generates under Node,
// which loads it as TypeScript the way Pi does, and dispatches events to it.
func runPiSettleHandler(t *testing.T, settleReminder bool, events ...piSettleEvent) piSettleRun {
	t.Helper()
	path, cleanup, err := preparePiOutput(json.RawMessage(`{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]}`), settleReminder)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	return runPiOutputExtension(t, path, events...)
}

func runPiOutputExtension(t *testing.T, path string, events ...piSettleEvent) piSettleRun {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	dir := t.TempDir()
	probe := filepath.Join(dir, "probe.ts")
	if err := os.WriteFile(probe, []byte("const probe: number = 1;\nexport default probe;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, "--input-type=module", "-e", "await import(process.argv[1])", probe).CombinedOutput(); err != nil {
		t.Skipf("node cannot load TypeScript: %v: %s", err, out)
	}
	driver := filepath.Join(dir, "driver.mjs")
	if err := os.WriteFile(driver, []byte(piSettleDriver), 0o644); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(events)
	if err != nil {
		t.Fatal(err)
	}
	eventsFile := filepath.Join(dir, "events.json")
	if err := os.WriteFile(eventsFile, encoded, 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, driver, path, eventsFile)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("driver: %v: %s", err, stderr.String())
	}
	var run piSettleRun
	if err := json.Unmarshal(out, &run); err != nil {
		t.Fatalf("driver output %q: %v", out, err)
	}
	if len(run.Tools) != 1 || run.Tools[0] != piOutputTool {
		t.Fatalf("extension must register the output tool: %+v", run)
	}
	return run
}

func TestPiOutputExtension_RemindsOnceBeforeSettlingWithoutOutput(t *testing.T) {
	t.Run("missing output, reminded, then accepted", func(t *testing.T) {
		first := piSettle("completed", piSettlePrompt, piSettleText)
		first.Entries = []json.RawMessage{json.RawMessage(`{"type":"custom","customType":"earlier"}`)}
		run := runPiSettleHandler(t, true,
			first,
			piSettle("completed", piSettlePrompt, piSettleText, piSettleReminder, piSettleCall, piSettleResult),
		)
		if len(run.Results) != 2 || run.Results[0] == nil || run.Results[1] != nil {
			t.Fatalf("want one reminder, then settling on the accepted output: %+v", run.Results)
		}
		nudge := run.Results[0]
		if !nudge.Continue || len(nudge.Entries) != 2 || nudge.Entries[0].CustomType != "earlier" {
			t.Fatalf("reminder must continue the run and keep earlier proposals: %+v", nudge)
		}
		reminder := nudge.Entries[1]
		if reminder.Type != "custom_message" || reminder.Display || !strings.Contains(reminder.Content, "Call "+piOutputTool+" now") {
			t.Fatalf("reminder entry: %+v", reminder)
		}
	})
	t.Run("second miss settles for the existing retry", func(t *testing.T) {
		run := runPiSettleHandler(t, true,
			piSettle("completed", piSettlePrompt, piSettleText),
			piSettle("completed", piSettlePrompt, piSettleText, piSettleReminder, piSettleText),
		)
		if len(run.Results) != 2 || run.Results[0] == nil || run.Results[1] != nil {
			t.Fatalf("want exactly one reminder per invocation: %+v", run.Results)
		}
	})
	for name, event := range map[string]piSettleEvent{
		"valid output": piSettle("completed", piSettlePrompt, piSettleCall, piSettleResult),
		"aborted run":  piSettle("aborted", piSettlePrompt, piSettleText),
		"errored run":  piSettle("error", piSettlePrompt, piSettleText),
	} {
		t.Run(name, func(t *testing.T) {
			run := runPiSettleHandler(t, true, event)
			if len(run.Results) != 1 || run.Results[0] != nil {
				t.Fatalf("must settle without a reminder: %+v", run.Results)
			}
		})
	}
	for name, final := range map[string][]string{
		"rejected output call": {piSettleCall, strings.Replace(piSettleResult, `"isError":false`, `"isError":true`, 1)},
		"output in a batch":    {strings.Replace(piSettleCall, `"content":[`, `"content":[{"type":"toolCall","id":"read-1","name":"read","arguments":{}},`, 1), piSettleResult},
	} {
		t.Run(name, func(t *testing.T) {
			run := runPiSettleHandler(t, true, piSettle("completed", append([]string{piSettlePrompt}, final...)...))
			if len(run.Results) != 1 || run.Results[0] == nil {
				t.Fatalf("output the adapter would reject must still be reminded: %+v", run.Results)
			}
		})
	}
	t.Run("unsupported version", func(t *testing.T) {
		run := runPiSettleHandler(t, false, piSettle("completed", piSettlePrompt, piSettleText))
		if len(run.Handlers) != 0 || len(run.Results) != 0 {
			t.Fatalf("Pi before 0.87.0 must get no settle hook: %+v", run)
		}
	})
}

func TestPiAgent_SettleReminderFollowsTheProbedVersion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake Pi copies its extension argument with a POSIX shell")
	}
	for version, wantReminder := range map[string]bool{
		"0.87.0": true,
		"0.86.9": false,
	} {
		t.Run(version, func(t *testing.T) {
			cwd := t.TempDir()
			events := strings.Join(piOutputEvents(`{"ok":true}`), "'\nprintf '%s\\n' '")
			bin := writeFakePi(t, t.TempDir(), "#!/bin/sh\n"+
				"if [ \"$1\" = \"--version\" ]; then echo "+version+"; exit 0; fi\n"+
				"cat > /dev/null\nfor arg; do last=$arg; done\ncp \"$last\" pi-extension.ts\n"+
				"printf '%s\\n' '"+events+"'\n", "")
			result, err := (&piAgent{bin: bin}).Run(context.Background(), RunOpts{
				Prompt: "review", CWD: cwd,
				JSONSchema: json.RawMessage(`{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]}`),
			})
			if err != nil || string(result.Output) != `{"ok":true}` {
				t.Fatalf("strict run: %+v %v", result, err)
			}
			run := runPiOutputExtension(t, filepath.Join(cwd, "pi-extension.ts"),
				piSettle("completed", piSettlePrompt, piSettleText))
			if wantReminder {
				if len(run.Results) != 1 || run.Results[0] == nil || !run.Results[0].Continue || len(run.Results[0].Entries) != 1 {
					t.Fatalf("Pi %s must remind and continue when output is missing: %+v", version, run)
				}
			} else if len(run.Handlers) != 0 || len(run.Results) != 0 {
				t.Fatalf("Pi %s must register no settle handler: %+v", version, run)
			}
		})
	}
}

// A reminded run continues as a second low-level run in the same Pi process;
// its agent_end carries only its own messages, as a real Pi 1.7.0 run emits.
func TestPiAgent_RemindedRunAcceptsTheOutputAndKeepsEveryRunsUsage(t *testing.T) {
	good := piOutputEvents(`{"ok":true}`)
	call := strings.Replace(good[0], `"cacheRead":9,"cacheWrite":2`, `"cacheRead":0,"cacheWrite":0`, 1)
	call = strings.Replace(call, `"stopReason"`, `"responseId":"resp-2","stopReason"`, 1)
	callMessage := strings.TrimSuffix(strings.TrimPrefix(call, `{"type":"message_end","message":`), "}")
	text := `{"role":"assistant","responseId":"resp-1","stopReason":"stop","content":[{"type":"text","text":"I am done."}],"usage":{"input":100,"output":10,"cacheRead":0,"cacheWrite":0}}`
	events := []string{
		`{"type":"agent_start"}`,
		`{"type":"message_end","message":` + text + `}`,
		`{"type":"agent_end","messages":[{"role":"user","content":[{"type":"text","text":"review"}]},` + text + `]}`,
		`{"type":"agent_start"}`,
		call,
		good[1],
		`{"type":"agent_end","messages":[` + callMessage + `,{"role":"toolResult","toolCallId":"final-1","toolName":"no_mistakes_output","isError":false,"content":[]}]}`,
		`{"type":"agent_settled","aborted":false}`,
	}
	cwd := t.TempDir()
	bin := writePiOutputFixture(t, piStrictVersion, events, piTextEvents(`{"ok":false}`), "")
	result, err := (&piAgent{bin: bin}).Run(context.Background(), RunOpts{
		Prompt: "review", CWD: cwd,
		JSONSchema: json.RawMessage(`{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(result.Output) != `{"ok":true}` {
		t.Fatalf("output: %s", result.Output)
	}
	if runs := readPiRuns(t, cwd); runs != 1 {
		t.Fatalf("runs = %d; the reminded run must not be rerun", runs)
	}
	if result.Usage.InputTokens != 111 || result.Usage.OutputTokens != 17 {
		t.Fatalf("usage must cover both low-level runs: %+v", result.Usage)
	}
}
