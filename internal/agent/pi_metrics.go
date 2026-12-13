package agent

import (
	"time"
)

// piMetricsAccumulator extracts bounded InvocationMetrics from pi's
// `--mode json` event stream. Every assistant message_end is one model
// response, so ModelRoundtrips counts those directly. Each finalized tool call
// (tool_execution_end, which pi emits for every call including ones that never
// executed) is one ToolCall; bash calls are categorized by the command recorded
// at tool_execution_start, the built-in file tools by name. The pipeline's own
// structured-output tool is result submission, not work, so it is excluded.
// Subprocess wait prefers pi's own monotonic durationMs and falls back to the
// reader-clocked start->end interval.
type piMetricsAccumulator struct {
	modelRoundtrips  int
	toolCalls        int
	categories       ToolCategoryCounts
	subprocessWaitMS int64
	starts           map[string]piToolStart
}

type piToolStart struct {
	at      time.Time
	command string
}

func (m *piMetricsAccumulator) onAssistantMessageEnd() {
	m.modelRoundtrips++
}

func (m *piMetricsAccumulator) onToolStart(event map[string]any, at time.Time) {
	id, _ := event["toolCallId"].(string)
	if id == "" {
		return
	}
	if m.starts == nil {
		m.starts = make(map[string]piToolStart)
	}
	start := piToolStart{at: at}
	if args, ok := event["args"].(map[string]any); ok {
		start.command, _ = args["command"].(string)
	}
	m.starts[id] = start
}

func (m *piMetricsAccumulator) onToolEnd(event map[string]any, at time.Time) {
	id, _ := event["toolCallId"].(string)
	start, started := m.starts[id]
	delete(m.starts, id)
	name, _ := event["toolName"].(string)
	if name == piOutputTool {
		return
	}
	m.toolCalls++
	switch name {
	case "bash":
		cats := ClassifyToolCommand(start.command)
		if len(cats) == 0 {
			m.categories.Add(ToolOther)
		}
		for _, cat := range cats {
			m.categories.Add(cat)
		}
	case "edit", "write":
		m.categories.Add(ToolEdit)
	case "read", "grep", "find", "ls":
		m.categories.Add(ToolRead)
	default:
		m.categories.Add(ToolOther)
	}
	if d, ok := event["durationMs"].(float64); ok {
		if d > 0 {
			m.subprocessWaitMS += int64(d)
		}
		return
	}
	if started {
		if d := at.Sub(start.at).Milliseconds(); d > 0 {
			m.subprocessWaitMS += d
		}
	}
}

func (m *piMetricsAccumulator) metrics() *InvocationMetrics {
	return &InvocationMetrics{
		ModelRoundtrips:  m.modelRoundtrips,
		ToolCalls:        m.toolCalls,
		ToolCategories:   m.categories,
		SubprocessWaitMS: m.subprocessWaitMS,
	}
}

func piIsAssistantMessage(raw any) bool {
	msg, ok := raw.(map[string]any)
	if !ok {
		return false
	}
	role, _ := msg["role"].(string)
	return role == "assistant"
}
