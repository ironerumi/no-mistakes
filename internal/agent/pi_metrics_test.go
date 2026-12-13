package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// The event shapes follow pi's documented JSON stream (docs/json.md, pi 1.10.0):
// tool_execution_start carries toolCallId/toolName/args, tool_execution_end
// carries toolCallId/toolName/isError and, when the tool ran, durationMs.
func TestPiParser_RecordsInvocationMetrics(t *testing.T) {
	lines := []string{
		`{"type":"message_end","message":{"role":"user","content":"prompt"}}`,
		`{"type":"tool_execution_start","toolCallId":"c1","toolName":"bash","args":{"command":"go test ./... && git status"}}`,
		`{"type":"tool_execution_start","toolCallId":"c2","toolName":"read","args":{"path":"a.go"}}`,
		`{"type":"message_end","message":{"role":"assistant","responseId":"r1","content":[]}}`,
		`{"type":"turn_end","message":{"role":"assistant","responseId":"r1","content":[]}}`,
		`{"type":"tool_execution_end","toolCallId":"c1","toolName":"bash","isError":false,"durationMs":1200}`,
		`{"type":"tool_execution_end","toolCallId":"c2","toolName":"read","isError":false,"durationMs":5}`,
		`{"type":"message_end","message":{"role":"toolResult","toolCallId":"c1"}}`,
		`{"type":"tool_execution_start","toolCallId":"c3","toolName":"edit","args":{"path":"a.go"}}`,
		`{"type":"tool_execution_end","toolCallId":"c3","toolName":"edit","isError":false,"durationMs":7}`,
		`{"type":"tool_execution_end","toolCallId":"c4","toolName":"nonexistent","isError":true}`,
		`{"type":"message_end","message":{"role":"assistant","responseId":"r2","content":[]}}`,
		`{"type":"tool_execution_start","toolCallId":"out","toolName":"no_mistakes_output","args":{}}`,
		`{"type":"tool_execution_end","toolCallId":"out","toolName":"no_mistakes_output","isError":false,"durationMs":1}`,
		`{"type":"message_end","message":{"role":"assistant","responseId":"r3","content":[]}}`,
	}
	p := &piParser{}
	for _, line := range lines {
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		p.handleEvent(event)
	}
	got := p.metrics.metrics()
	want := InvocationMetrics{
		ModelRoundtrips:  3,
		ToolCalls:        4,
		ToolCategories:   ToolCategoryCounts{TestLint: 1, Git: 1, Read: 1, Edit: 1, Other: 1},
		SubprocessWaitMS: 1212,
	}
	if *got != want {
		t.Fatalf("metrics = %+v, want %+v", *got, want)
	}
	if len(p.metrics.starts) != 0 {
		t.Fatalf("finished tool calls left %d pending starts", len(p.metrics.starts))
	}
}

func TestPiParser_ToolWithoutDurationUsesReaderClock(t *testing.T) {
	var m piMetricsAccumulator
	start := piTestTime(0)
	m.onToolStart(map[string]any{"toolCallId": "c1", "toolName": "bash", "args": map[string]any{"command": "sleep 1"}}, start)
	m.onToolEnd(map[string]any{"toolCallId": "c1", "toolName": "bash"}, piTestTime(250))
	got := m.metrics()
	if got.ToolCalls != 1 || got.SubprocessWaitMS != 250 || got.ToolCategories.Wait != 1 {
		t.Fatalf("metrics = %+v, want one wait call timed at 250ms", *got)
	}
}

func TestPiParser_FailedResultRetainsMetricsWithoutUsageOrIdentity(t *testing.T) {
	p := &piParser{}
	stream := strings.Join([]string{
		`{"type":"message_end","message":{"role":"assistant","content":[]}}`,
		`{"type":"tool_execution_end","toolCallId":"c1","toolName":"edit","durationMs":8}`,
	}, "\n")
	if err := p.parse(context.Background(), strings.NewReader(stream)); err != nil {
		t.Fatal(err)
	}
	result := p.failedResult()
	want := InvocationMetrics{ModelRoundtrips: 1, ToolCalls: 1, ToolCategories: ToolCategoryCounts{Edit: 1}, SubprocessWaitMS: 8}
	if result == nil || result.Metrics == nil || *result.Metrics != want {
		t.Fatalf("partial result = %+v, want observed metrics %+v", result, want)
	}
	if result.UsageReported {
		t.Fatal("metrics-only activity must not fabricate token usage")
	}
}

func piTestTime(ms int) time.Time {
	return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(ms) * time.Millisecond)
}
