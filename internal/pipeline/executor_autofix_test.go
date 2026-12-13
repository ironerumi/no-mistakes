package pipeline

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kunchenguid/no-mistakes/internal/config"
	"github.com/kunchenguid/no-mistakes/internal/git"
	"github.com/kunchenguid/no-mistakes/internal/ipc"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

func TestExecutor_AutoFixTriggersWithoutApproval(t *testing.T) {
	database, p, run, repo := setupTest(t)
	workDir := t.TempDir()

	// Config with auto-fix enabled for review (max 3 attempts)
	cfg := &config.Config{AutoFix: config.AutoFix{Review: 3}}

	callCount := 0
	step := &adaptiveCallStep{
		name: types.StepReview,
		fn: func(sctx *StepContext) (*StepOutcome, error) {
			callCount++
			if callCount == 1 {
				return &StepOutcome{
					NeedsApproval: true,
					AutoFixable:   true,
					Findings:      `{"findings":[{"severity":"error","file":"main.go","description":"bug","action":"auto-fix"}],"summary":"1 issue"}`,
				}, nil
			}
			// After auto-fix, verify Fixing is set
			if !sctx.Fixing {
				t.Error("expected Fixing to be true on auto-fix re-execution")
			}
			if sctx.PreviousFindings == "" {
				t.Error("expected PreviousFindings to be set on auto-fix")
			}
			return &StepOutcome{ReviewedPaths: []string{"main.go"}, ReviewablePaths: []string{"main.go"}}, nil
		},
	}

	exec := NewExecutor(database, p, cfg, nil, []Step{step}, nil)

	err := exec.Execute(context.Background(), run, repo, workDir)
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}

	if callCount != 2 {
		t.Errorf("expected step called 2 times (initial + auto-fix), got %d", callCount)
	}

	updated, _ := database.GetRun(run.ID)
	if updated.Status != types.RunCompleted {
		t.Errorf("expected run status %q, got %q", types.RunCompleted, updated.Status)
	}
}

func TestExecutor_AutoFixCarriesUnselectedFindingsSeparately(t *testing.T) {
	database, p, run, repo := setupTest(t)
	workDir := t.TempDir()
	calls := 0
	step := &adaptiveCallStep{name: types.StepCI, fn: func(sctx *StepContext) (*StepOutcome, error) {
		calls++
		if calls == 1 {
			return &StepOutcome{
				NeedsApproval: true,
				AutoFixable:   true,
				Findings: `{"findings":[` +
					`{"id":"ci-1","severity":"error","description":"test failed","action":"auto-fix"},` +
					`{"id":"ci-2","severity":"error","description":"test failed","action":"ask-user"}` +
					`],"summary":"mixed findings"}`,
			}, nil
		}
		selected, err := types.ParseFindingsJSON(sctx.PreviousFindings)
		if err != nil || len(selected.Items) != 1 || selected.Items[0].ID != "ci-1" {
			t.Fatalf("selected findings = %+v, %v", selected.Items, err)
		}
		deferred, err := types.ParseFindingsJSON(sctx.DeferredFindings)
		if err != nil || len(deferred.Items) != 1 || deferred.Items[0].ID != "ci-2" {
			t.Fatalf("deferred findings = %+v, %v", deferred.Items, err)
		}
		return &StepOutcome{}, nil
	}}

	exec := NewExecutor(database, p, &config.Config{AutoFix: config.AutoFix{CI: 1}}, nil, []Step{step}, nil)
	if err := exec.Execute(context.Background(), run, repo, workDir); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
}

func TestExecutor_AutoFixDuplicateIDsKeepUnselectedFindingParked(t *testing.T) {
	database, p, run, repo := setupTest(t)
	workDir := t.TempDir()
	calls := 0
	step := &adaptiveCallStep{name: types.StepTest, fn: func(sctx *StepContext) (*StepOutcome, error) {
		calls++
		if calls == 1 {
			return &StepOutcome{
				NeedsApproval: true,
				AutoFixable:   true,
				Findings: `{"findings":[` +
					`{"id":"x","severity":"error","description":"test failed","action":"auto-fix"},` +
					`{"id":" x ","severity":"warning","description":"confirm isolation","action":"ask-user"}` +
					`],"summary":"mixed findings"}`,
			}, nil
		}
		selected, err := types.ParseFindingsJSON(sctx.PreviousFindings)
		if err != nil || len(selected.Items) != 1 || selected.Items[0].ID != "x" || selected.Items[0].Description != "test failed" {
			return nil, fmt.Errorf("selected findings = %+v, %v", selected.Items, err)
		}
		deferred, err := types.ParseFindingsJSON(sctx.DeferredFindings)
		if err != nil || len(deferred.Items) != 1 || deferred.Items[0].ID != "test-2" || deferred.Items[0].Description != "confirm isolation" || deferred.Items[0].ActionOrDefault() != types.ActionAskUser {
			return nil, fmt.Errorf("deferred findings = %+v, %v", deferred.Items, err)
		}
		return &StepOutcome{Findings: sctx.DeferredFindings}, nil
	}}

	parked := make(chan string, 1)
	exec := NewExecutor(database, p, &config.Config{AutoFix: config.AutoFix{Test: 1}}, nil, []Step{step}, func(event ipc.Event) {
		if event.Type == ipc.EventStepCompleted && event.Status != nil && *event.Status == string(types.StepStatusFixReview) && event.Findings != nil {
			parked <- *event.Findings
		}
	})
	done, _ := startExecutor(t, exec, run, repo, workDir)

	select {
	case gate := <-parked:
		findings, err := types.ParseFindingsJSON(gate)
		if err != nil || len(findings.Items) != 1 || findings.Items[0].Description != "confirm isolation" || findings.Items[0].ActionOrDefault() != types.ActionAskUser {
			t.Fatalf("parked findings = %+v, %v", findings.Items, err)
		}
	case err := <-done:
		t.Fatalf("executor finished without parking on the unselected finding: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("executor neither parked nor finished")
	}
	if err := exec.Respond(types.StepTest, types.ActionApprove, nil); err != nil {
		t.Fatal(err)
	}
	waitExecutorDone(t, done)
}

func TestExecutor_PersistsEffectiveAutoFixLimit(t *testing.T) {
	database, p, run, repo := setupTest(t)
	workDir := t.TempDir()
	cfg := &config.Config{AutoFix: config.AutoFix{Review: 2}}

	step := &adaptiveCallStep{
		name: types.StepReview,
		fn: func(sctx *StepContext) (*StepOutcome, error) {
			return &StepOutcome{ExitCode: 0}, nil
		},
	}

	exec := NewExecutor(database, p, cfg, nil, []Step{step}, nil)
	if err := exec.Execute(context.Background(), run, repo, workDir); err != nil {
		t.Fatalf("execute: %v", err)
	}

	steps, err := database.GetStepsByRun(run.ID)
	if err != nil {
		t.Fatalf("get steps: %v", err)
	}
	if len(steps) != 1 {
		t.Fatalf("steps = %d, want 1", len(steps))
	}
	if steps[0].AutoFixLimit == nil || *steps[0].AutoFixLimit != 2 {
		t.Fatalf("auto-fix limit = %v, want 2", steps[0].AutoFixLimit)
	}
}

func TestExecutor_AutoFixRespectsMaxAttempts(t *testing.T) {
	database, p, run, repo := setupTest(t)
	workDir := t.TempDir()

	// Config with auto-fix limited to 2 attempts for lint
	cfg := &config.Config{AutoFix: config.AutoFix{Lint: 2}}

	callCount := 0
	step := &adaptiveCallStep{
		name: types.StepLint,
		fn: func(sctx *StepContext) (*StepOutcome, error) {
			callCount++
			// Always return NeedsApproval to exhaust auto-fix attempts
			return &StepOutcome{
				NeedsApproval: true,
				AutoFixable:   true,
				Findings:      `{"findings":[{"severity":"warning","description":"style issue","action":"auto-fix"}],"summary":"lint issue"}`,
			}, nil
		},
	}

	exec := NewExecutor(database, p, cfg, nil, []Step{step}, nil)
	done, _ := startExecutor(t, exec, run, repo, workDir)

	// After 2 auto-fix attempts fail, should fall back to manual approval
	// 1 initial + 2 auto-fix = 3 calls, then waits for approval
	// Status is fix_review since auto-fix cycles ran (sctx.Fixing was true)
	waitForStepStatus(t, database, run.ID, types.StepLint, types.StepStatusFixReview)

	if callCount != 3 {
		t.Errorf("expected 3 calls (1 initial + 2 auto-fix), got %d", callCount)
	}

	// Now approve manually to finish
	exec.Respond(types.StepLint, types.ActionApprove, nil)
	waitExecutorDone(t, done)
}

func TestExecutor_AutoFixDisabledWithZero(t *testing.T) {
	database, p, run, repo := setupTest(t)
	workDir := t.TempDir()

	// Config with auto-fix disabled for review
	cfg := &config.Config{AutoFix: config.AutoFix{Review: 0}}

	callCount := 0
	step := &adaptiveCallStep{
		name: types.StepReview,
		fn: func(sctx *StepContext) (*StepOutcome, error) {
			callCount++
			return &StepOutcome{
				NeedsApproval: true,
				Findings:      `{"findings":[{"severity":"error","description":"bug","action":"auto-fix"}],"summary":"1 issue"}`,
			}, nil
		},
	}

	exec := NewExecutor(database, p, cfg, nil, []Step{step}, nil)
	done, _ := startExecutor(t, exec, run, repo, workDir)

	// Should immediately wait for approval (no auto-fix)
	waitForStepStatus(t, database, run.ID, types.StepReview, types.StepStatusAwaitingApproval)

	if callCount != 1 {
		t.Errorf("expected 1 call (no auto-fix), got %d", callCount)
	}

	exec.Respond(types.StepReview, types.ActionApprove, nil)
	waitExecutorDone(t, done)
}

func TestExecutor_AutoFixNilConfigUsesDefaults(t *testing.T) {
	database, p, run, repo := setupTest(t)
	workDir := t.TempDir()

	// nil config - executor should not panic and should use no auto-fix (backwards compat)
	callCount := 0
	step := &adaptiveCallStep{
		name: types.StepReview,
		fn: func(sctx *StepContext) (*StepOutcome, error) {
			callCount++
			return &StepOutcome{
				NeedsApproval: true,
				Findings:      `{"findings":[{"severity":"error","description":"bug","action":"auto-fix"}],"summary":"1 issue"}`,
			}, nil
		},
	}

	exec := NewExecutor(database, p, nil, nil, []Step{step}, nil)
	done, _ := startExecutor(t, exec, run, repo, workDir)

	// With nil config, should wait for approval
	waitForStepStatus(t, database, run.ID, types.StepReview, types.StepStatusAwaitingApproval)

	if callCount != 1 {
		t.Errorf("expected 1 call (nil config, no auto-fix), got %d", callCount)
	}

	exec.Respond(types.StepReview, types.ActionAbort, nil)
	<-done
}

func TestExecutor_AutoFixEmitsEvents(t *testing.T) {
	database, p, run, repo := setupTest(t)
	workDir := t.TempDir()

	cfg := &config.Config{AutoFix: config.AutoFix{Lint: 1}}

	callCount := 0
	step := &adaptiveCallStep{
		name: types.StepLint,
		fn: func(sctx *StepContext) (*StepOutcome, error) {
			callCount++
			if callCount == 1 {
				return &StepOutcome{
					NeedsApproval: true,
					AutoFixable:   true,
					Findings:      `{"findings":[{"severity":"warning","description":"issue","action":"auto-fix"}],"summary":"1 issue"}`,
				}, nil
			}
			return &StepOutcome{}, nil
		},
	}

	exec := NewExecutor(database, p, cfg, nil, []Step{step}, nil)
	events := collectEvents(exec)

	err := exec.Execute(context.Background(), run, repo, workDir)
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}

	// Should have a fixing status event from auto-fix
	fixingEvent := events.findLast(ipc.EventStepCompleted, string(types.StepStatusFixing))
	if fixingEvent == nil {
		t.Error("expected step_completed event with fixing status during auto-fix")
	}
}

func TestExecutor_DoesNotAutoFixManualApprovalOutcome(t *testing.T) {
	database, p, run, repo := setupTest(t)
	workDir := t.TempDir()

	cfg := &config.Config{AutoFix: config.AutoFix{Test: 3}}

	callCount := 0
	step := &adaptiveCallStep{
		name: types.StepTest,
		fn: func(sctx *StepContext) (*StepOutcome, error) {
			callCount++
			return &StepOutcome{
				NeedsApproval: true,
				Findings:      `{"findings":[{"severity":"info","description":"new test file written by agent: agent_test.go","action":"no-op"}],"summary":"tests passed, but agent wrote new test files"}`,
			}, nil
		},
	}

	exec := NewExecutor(database, p, cfg, nil, []Step{step}, nil)
	done, _ := startExecutor(t, exec, run, repo, workDir)

	waitForStepStatus(t, database, run.ID, types.StepTest, types.StepStatusAwaitingApproval)

	if callCount != 1 {
		t.Fatalf("expected 1 call for manual approval outcome, got %d", callCount)
	}

	if err := exec.Respond(types.StepTest, types.ActionApprove, nil); err != nil {
		t.Fatalf("respond error: %v", err)
	}
	waitExecutorDone(t, done)
}

func TestExecutor_AutoFixInfoFindings(t *testing.T) {
	database, p, run, repo := setupTest(t)
	workDir := t.TempDir()

	cfg := &config.Config{AutoFix: config.AutoFix{Review: 3}}

	callCount := 0
	step := &adaptiveCallStep{
		name: types.StepReview,
		fn: func(sctx *StepContext) (*StepOutcome, error) {
			callCount++
			if callCount == 1 {
				// Info findings that are auto-fixable (not blocking, but fixable)
				return &StepOutcome{
					NeedsApproval: false,
					AutoFixable:   true,
					Findings:      `{"findings":[{"severity":"info","file":"main.go","description":"could simplify","action":"auto-fix"}],"summary":"1 suggestion"}`,
				}, nil
			}
			// After auto-fix, step passes clean
			if !sctx.Fixing {
				t.Error("expected Fixing to be true on auto-fix re-execution")
			}
			return &StepOutcome{ReviewedPaths: []string{"main.go"}, ReviewablePaths: []string{"main.go"}}, nil
		},
	}

	exec := NewExecutor(database, p, cfg, nil, []Step{step}, nil)

	err := exec.Execute(context.Background(), run, repo, workDir)
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}

	if callCount != 2 {
		t.Errorf("expected 2 calls (initial + auto-fix), got %d", callCount)
	}
}

func TestExecutor_AutoFixInfoFindingNoOpParksAfterBudget(t *testing.T) {
	database, p, run, repo := setupTest(t)
	workDir := t.TempDir()
	cfg := &config.Config{AutoFix: config.AutoFix{Review: 1}}

	callCount := 0
	step := &adaptiveCallStep{
		name: types.StepReview,
		fn: func(sctx *StepContext) (*StepOutcome, error) {
			callCount++
			return &StepOutcome{
				AutoFixable:   true,
				NeedsApproval: false,
				Findings:      `{"findings":[{"id":"review-1","severity":"info","file":"main.go","description":"could simplify","action":"auto-fix"}],"summary":"1 suggestion"}`,
			}, nil
		},
	}

	exec := NewExecutor(database, p, cfg, nil, []Step{step}, nil)
	done, _ := startExecutor(t, exec, run, repo, workDir)

	waitForStepStatus(t, database, run.ID, types.StepReview, types.StepStatusFixReview)
	if callCount != 2 {
		t.Fatalf("expected initial review plus one no-op fix round, got %d calls", callCount)
	}
	parked, err := database.GetRun(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if parked.Status == types.RunCompleted {
		t.Fatal("selected info finding was allowed to complete without verification")
	}

	if err := exec.Respond(types.StepReview, types.ActionApprove, nil); err != nil {
		t.Fatalf("approve: %v", err)
	}
	waitExecutorDone(t, done)
}

func TestExecutor_AutoFixSkipsHumanReviewFindings(t *testing.T) {
	database, p, run, repo := setupTest(t)
	workDir := t.TempDir()

	cfg := &config.Config{AutoFix: config.AutoFix{Review: 3}}

	callCount := 0
	step := &adaptiveCallStep{
		name: types.StepReview,
		fn: func(sctx *StepContext) (*StepOutcome, error) {
			callCount++
			// All findings are ask-user - auto-fix should not trigger
			return &StepOutcome{
				NeedsApproval: true,
				AutoFixable:   true,
				Findings:      `{"findings":[{"severity":"warning","description":"design choice","action":"ask-user"}],"summary":"1 issue"}`,
			}, nil
		},
	}

	exec := NewExecutor(database, p, cfg, nil, []Step{step}, nil)
	done, _ := startExecutor(t, exec, run, repo, workDir)

	// Should go straight to user approval without auto-fix
	waitForStepStatus(t, database, run.ID, types.StepReview, types.StepStatusAwaitingApproval)

	if callCount != 1 {
		t.Fatalf("expected 1 call (no auto-fix for ask-user findings), got %d", callCount)
	}

	exec.Respond(types.StepReview, types.ActionApprove, nil)
	waitExecutorDone(t, done)
}

func TestExecutor_HumanReviewFindingsRequireApprovalWithoutNeedsApprovalFlag(t *testing.T) {
	database, p, run, repo := setupTest(t)
	workDir := t.TempDir()

	step := &adaptiveCallStep{
		name: types.StepReview,
		fn: func(sctx *StepContext) (*StepOutcome, error) {
			return &StepOutcome{
				NeedsApproval: false,
				AutoFixable:   true,
				Findings:      `{"findings":[{"severity":"info","description":"design choice","action":"ask-user"}],"summary":"1 issue"}`,
			}, nil
		},
	}

	exec := NewExecutor(database, p, &config.Config{AutoFix: config.AutoFix{Review: 3}}, nil, []Step{step}, nil)
	done, _ := startExecutor(t, exec, run, repo, workDir)

	waitForStepStatus(t, database, run.ID, types.StepReview, types.StepStatusAwaitingApproval)

	exec.Respond(types.StepReview, types.ActionApprove, nil)
	waitExecutorDone(t, done)
}

func TestExecutor_AutoFixMixedFindings(t *testing.T) {
	database, p, run, repo := setupTest(t)
	workDir := t.TempDir()

	cfg := &config.Config{AutoFix: config.AutoFix{Review: 3}}

	callCount := 0
	step := &adaptiveCallStep{
		name: types.StepReview,
		fn: func(sctx *StepContext) (*StepOutcome, error) {
			callCount++
			if callCount == 1 {
				// Mix: one auto-fixable, one ask-user
				return &StepOutcome{
					NeedsApproval: true,
					AutoFixable:   true,
					Findings: `{"findings":[
						{"id":"review-1","severity":"error","description":"bug","action":"auto-fix"},
						{"id":"review-2","severity":"warning","description":"design choice","action":"ask-user"}
					],"summary":"2 issues","risk_level":"medium","risk_rationale":"mixed"}`,
				}, nil
			}
			// After auto-fix: verify only fixable finding was sent
			if sctx.PreviousFindings == "" {
				t.Error("expected PreviousFindings")
			}
			parsed, _ := types.ParseFindingsJSON(sctx.PreviousFindings)
			if len(parsed.Items) != 1 {
				t.Errorf("expected 1 fixable finding passed to fix, got %d", len(parsed.Items))
			}
			if len(parsed.Items) > 0 && parsed.Items[0].Description != "bug" {
				t.Errorf("expected fixable finding 'bug', got %q", parsed.Items[0].Description)
			}
			// Return only the ask-user finding remaining
			return &StepOutcome{
				NeedsApproval: true,
				AutoFixable:   true,
				Findings:      `{"findings":[{"id":"review-2","severity":"warning","description":"design choice","action":"ask-user"}],"summary":"1 issue"}`,
			}, nil
		},
	}

	exec := NewExecutor(database, p, cfg, nil, []Step{step}, nil)
	done, _ := startExecutor(t, exec, run, repo, workDir)

	// After auto-fixing the bug, only ask-user finding remains.
	// No more fixable findings, so falls through to user approval.
	waitForStepStatus(t, database, run.ID, types.StepReview, types.StepStatusFixReview)

	if callCount != 2 {
		t.Errorf("expected 2 calls (initial + 1 auto-fix), got %d", callCount)
	}

	exec.Respond(types.StepReview, types.ActionApprove, nil)
	waitExecutorDone(t, done)
}

func TestExecutor_ParkedStepReleasesLogFileAfterCancel(t *testing.T) {
	database, p, run, repo := setupTest(t)
	workDir := t.TempDir()
	cfg := &config.Config{AutoFix: config.AutoFix{Lint: 0}}
	step := &adaptiveCallStep{
		name: types.StepLint,
		fn: func(sctx *StepContext) (*StepOutcome, error) {
			return &StepOutcome{
				NeedsApproval: true,
				Findings:      `{"findings":[{"severity":"warning","description":"style issue","action":"auto-fix"}],"summary":"lint issue"}`,
			}, nil
		},
	}

	exec := NewExecutor(database, p, cfg, nil, []Step{step}, nil)
	done, cancel := startExecutor(t, exec, run, repo, workDir)

	waitForStepStatus(t, database, run.ID, types.StepLint, types.StepStatusAwaitingApproval)
	logPath := filepath.Join(p.RunLogDir(run.ID), "lint.log")
	if _, err := os.Stat(logPath); err != nil {
		t.Fatalf("expected lint.log while parked: %v", err)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("executor did not return after cancel")
	}
	// Windows refuses unlinkat on a handle the parked executor still holds
	// (run 31829193856). Cancel must close the log before cleanup.
	if err := os.Remove(logPath); err != nil {
		t.Fatalf("parked step must close lint.log on cancel so the worktree can be removed: %v", err)
	}
}

const (
	noOpFailure  = `{"severity":"error","file":"a_test.go","line":3,"description":"TestA fails: want 1, got 2","action":"auto-fix"}`
	noOpFailureB = `{"severity":"error","file":"b_test.go","line":7,"description":"TestB fails: missing input","action":"auto-fix"}`
	noOpDeferred = `{"severity":"warning","description":"confirm the fixture host is reachable","action":"ask-user"}`
)

func noOpFindings(items ...string) string {
	return `{"findings":[` + strings.Join(items, ",") + `],"summary":"test failures"}`
}

// testFixNoOpHarness runs a Test step whose first execution reports
// initialFindings and whose fix rounds are answered by fixRound. It returns
// the findings of the first gate the step parks on and how many times the
// step ran by then.
type testFixNoOpHarness struct {
	t        *testing.T
	exec     *Executor
	done     <-chan error
	parked   chan string
	workDir  string
	calls    int
	contexts []StepContext
}

func startTestFixNoOpHarness(t *testing.T, limit int, initialFindings string, fixRound func(h *testFixNoOpHarness, sctx *StepContext) string) *testFixNoOpHarness {
	t.Helper()
	database, p, _, repo := setupTest(t)
	workDir := t.TempDir()
	initGitRepo(t, workDir)
	head, err := git.HeadSHA(context.Background(), workDir)
	if err != nil {
		t.Fatal(err)
	}
	run, err := database.InsertRun(repo.ID, "feature", head, head)
	if err != nil {
		t.Fatal(err)
	}
	h := &testFixNoOpHarness{t: t, parked: make(chan string, 4), workDir: workDir}
	step := &adaptiveCallStep{name: types.StepTest, fn: func(sctx *StepContext) (*StepOutcome, error) {
		h.calls++
		h.contexts = append(h.contexts, *sctx)
		findings := initialFindings
		if h.calls > 1 {
			findings = fixRound(h, sctx)
		}
		if findings == "" {
			return &StepOutcome{}, nil
		}
		return &StepOutcome{NeedsApproval: true, AutoFixable: true, Findings: findings}, nil
	}}
	h.exec = NewExecutor(database, p, &config.Config{AutoFix: config.AutoFix{Test: limit}}, nil, []Step{step}, func(event ipc.Event) {
		if event.Type != ipc.EventStepCompleted || event.Status == nil || event.Findings == nil {
			return
		}
		if status := types.StepStatus(*event.Status); status == types.StepStatusFixReview || status == types.StepStatusAwaitingApproval {
			h.parked <- *event.Findings
		}
	})
	h.done, _ = startExecutor(t, h.exec, run, repo, workDir)
	return h
}

func (h *testFixNoOpHarness) waitPark() types.Findings {
	h.t.Helper()
	select {
	case raw := <-h.parked:
		findings, err := types.ParseFindingsJSON(raw)
		if err != nil {
			h.t.Fatalf("parse parked findings: %v", err)
		}
		return findings
	case err := <-h.done:
		h.t.Fatalf("executor finished without parking: %v", err)
	case <-time.After(30 * time.Second):
		h.t.Fatal("executor neither parked nor finished")
	}
	return types.Findings{}
}

func (h *testFixNoOpHarness) finish() {
	h.t.Helper()
	if err := h.exec.Respond(types.StepTest, types.ActionApprove, nil); err != nil {
		h.t.Fatal(err)
	}
	waitExecutorDone(h.t, h.done)
}

func (h *testFixNoOpHarness) commit(name string) {
	h.t.Helper()
	writeTestFile(h.t, h.workDir, name, fmt.Sprintf("round %d\n", h.calls))
	execGit(h.t, h.workDir, "add", name)
	execGit(h.t, h.workDir, "commit", "-m", "fixer commit "+name)
}

func assertAllAskUser(t *testing.T, findings types.Findings, want int) {
	t.Helper()
	if len(findings.Items) != want {
		t.Fatalf("parked findings = %+v, want %d", findings.Items, want)
	}
	for _, item := range findings.Items {
		if item.ActionOrDefault() != types.ActionAskUser {
			t.Fatalf("parked finding %s action = %q, want ask-user: %+v", item.ID, item.ActionOrDefault(), findings.Items)
		}
	}
}

func TestExecutor_TestNoOpAutoFixRoundParksAsAskUser(t *testing.T) {
	// The deferred ask-user finding is part of the identity set the round is
	// compared against, so a rerun that re-reports it still counts as a no-op.
	initial := noOpFindings(noOpFailure, noOpDeferred)
	h := startTestFixNoOpHarness(t, 3, initial, func(_ *testFixNoOpHarness, sctx *StepContext) string {
		if !sctx.AutoFixRound {
			t.Errorf("round ran without an automatic fix selection")
		}
		return initial
	})
	findings := h.waitPark()
	if h.calls != 2 {
		t.Fatalf("step ran %d times, want 2: a no-op round must stop the automatic loop", h.calls)
	}
	assertAllAskUser(t, findings, 2)
	if findings.Items[0].Description != "TestA fails: want 1, got 2" {
		t.Fatalf("parked without the finding: %+v", findings.Items)
	}
	h.finish()
}

func TestExecutor_TestNoOpAutoFixRoundIgnoresReportOrder(t *testing.T) {
	h := startTestFixNoOpHarness(t, 3, noOpFindings(noOpFailure, noOpFailureB), func(*testFixNoOpHarness, *StepContext) string {
		return noOpFindings(noOpFailureB, noOpFailure)
	})
	findings := h.waitPark()
	if h.calls != 2 {
		t.Fatalf("step ran %d times, want 2: reordering identical findings is not progress", h.calls)
	}
	assertAllAskUser(t, findings, 2)
	h.finish()
}

func TestExecutor_TestNoOpAutoFixRoundParksWhenTheFindingsAreReworded(t *testing.T) {
	// The evidence turn rewords its findings on every rerun. A round that
	// moved no commit changed no code, so a reworded finding is not progress.
	h := startTestFixNoOpHarness(t, 3, noOpFindings(noOpFailure), func(h *testFixNoOpHarness, _ *StepContext) string {
		return noOpFindings(strings.Replace(noOpFailure, "got 2", fmt.Sprintf("got %d", h.calls+1), 1))
	})
	findings := h.waitPark()
	if h.calls != 2 {
		t.Fatalf("step ran %d times, want 2: a zero-diff round must stop the automatic loop however its findings are worded", h.calls)
	}
	assertAllAskUser(t, findings, 1)
	h.finish()
}

func TestExecutor_TestNoOpAutoFixRoundParksWhenADeferredFindingChanges(t *testing.T) {
	h := startTestFixNoOpHarness(t, 3, noOpFindings(noOpFailure, noOpDeferred), func(h *testFixNoOpHarness, _ *StepContext) string {
		return noOpFindings(noOpFailure, strings.Replace(noOpDeferred, "reachable", fmt.Sprintf("reachable (round %d)", h.calls), 1))
	})
	h.waitPark()
	if h.calls != 2 {
		t.Fatalf("step ran %d times, want 2: a changed deferred finding is not a code change", h.calls)
	}
	h.finish()
}

func TestExecutor_TestZeroDiffRoundThatClearsTheFindingsCompletes(t *testing.T) {
	// A rerun can pass without a code change (a flaky failure, an environment
	// the fixer repaired outside the worktree). Zero diff only stops a loop
	// that would otherwise continue; it never parks a clean step.
	h := startTestFixNoOpHarness(t, 3, noOpFindings(noOpFailure), func(*testFixNoOpHarness, *StepContext) string {
		return ""
	})
	waitExecutorDone(t, h.done)
	if h.calls != 2 {
		t.Fatalf("step ran %d times, want 2", h.calls)
	}
}

func TestExecutor_TestAutoFixContinuesAfterAFixerSelfCommit(t *testing.T) {
	h := startTestFixNoOpHarness(t, 2, noOpFindings(noOpFailure), func(h *testFixNoOpHarness, _ *StepContext) string {
		h.commit(fmt.Sprintf("fix-%d.txt", h.calls))
		return noOpFindings(noOpFailure)
	})
	findings := h.waitPark()
	if h.calls != 3 {
		t.Fatalf("step ran %d times, want 3: a round that moved HEAD is not a no-op", h.calls)
	}
	if len(findings.Items) != 1 || findings.Items[0].ActionOrDefault() != types.ActionAutoFix {
		t.Fatalf("budget-exhausted gate must keep the finding's own action: %+v", findings.Items)
	}
	h.finish()
}

func TestExecutor_TestNoOpParkStillAllowsAManualFixRetry(t *testing.T) {
	initial := noOpFindings(noOpFailure)
	h := startTestFixNoOpHarness(t, 3, initial, func(*testFixNoOpHarness, *StepContext) string {
		return initial
	})
	findings := h.waitPark()
	if h.calls != 2 {
		t.Fatalf("step ran %d times before the park, want 2", h.calls)
	}
	assertAllAskUser(t, findings, 1)
	if err := h.exec.Respond(types.StepTest, types.ActionFix, []string{findings.Items[0].ID}); err != nil {
		t.Fatalf("manual fix refused at a no-op park: %v", err)
	}
	h.waitPark()
	// The explicit fix runs, and the automatic round its unchanged result
	// earns is itself a no-op, so the step parks again after it.
	if h.calls != 4 {
		t.Fatalf("step ran %d times, want 4: an explicit fix must run another round", h.calls)
	}
	if retry := h.contexts[2]; !retry.Fixing || retry.AutoFixRound {
		t.Fatalf("manual retry ran with Fixing=%v AutoFixRound=%v, want a human fix round", retry.Fixing, retry.AutoFixRound)
	}
	h.finish()
}
