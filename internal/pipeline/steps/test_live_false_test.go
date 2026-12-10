package steps

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kunchenguid/no-mistakes/internal/agent"
	"github.com/kunchenguid/no-mistakes/internal/config"
	"github.com/kunchenguid/no-mistakes/internal/pipeline"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

func boolPtr(v bool) *bool { return &v }

func TestDecideTestLiveCoverage(t *testing.T) {
	t.Parallel()
	notLive := config.TestPathInstruction{Path: "deploy/**", Live: boolPtr(false)}
	notLiveBase := config.TestPathInstruction{Path: "*.service", Live: boolPtr(false)}
	live := config.TestPathInstruction{Path: "app/**", Instructions: "x", Live: boolPtr(true)}
	plain := config.TestPathInstruction{Path: "app/**", Instructions: "x"}
	cases := []struct {
		name    string
		changed []string
		entries []config.TestPathInstruction
		all     bool
		notLive []string
		pats    []string
	}{
		{"all matched", []string{"deploy/a.sh", "unit.service"}, []config.TestPathInstruction{notLive, notLiveBase}, true, []string{"deploy/a.sh", "unit.service"}, []string{"deploy/**", "*.service"}},
		{"mixed", []string{"deploy/a.sh", "app/main.go"}, []config.TestPathInstruction{notLive, plain}, false, []string{"deploy/a.sh"}, []string{"deploy/**"}},
		{"none marked", []string{"app/main.go"}, []config.TestPathInstruction{live, plain}, false, nil, nil},
		{"no entries", []string{"app/main.go"}, nil, false, nil, nil},
		{"marked but unmatched", []string{"app/main.go"}, []config.TestPathInstruction{notLive}, false, nil, nil},
		{"empty change", nil, []config.TestPathInstruction{notLive}, false, nil, nil},
	}
	for _, tc := range cases {
		got := decideTestLiveCoverage(tc.changed, tc.entries)
		if got.AllNotLive != tc.all || strings.Join(got.NotLive, ",") != strings.Join(tc.notLive, ",") || strings.Join(got.Patterns, ",") != strings.Join(tc.pats, ",") {
			t.Errorf("%s: got %+v, want all=%v notLive=%v patterns=%v", tc.name, got, tc.all, tc.notLive, tc.pats)
		}
	}
}

func TestTestNotLiveFindings(t *testing.T) {
	t.Parallel()
	cov := testLiveCoverage{Patterns: []string{"deploy/**"}, NotLive: []string{"deploy/a.sh"}, AllNotLive: true}
	withCmd := testNotLiveFindings(cov, true)
	if withCmd.Verdict != types.TestVerdictGo || len(withCmd.Scenarios) != 1 {
		t.Fatalf("findings = %+v", withCmd)
	}
	s := withCmd.Scenarios[0]
	if s.Result != types.ScenarioResultUntested || s.Live || s.Reason != "covered by commands.test" {
		t.Fatalf("scenario = %+v", s)
	}
	if len(verdictFindings(withCmd)) != 0 {
		t.Fatal("a skipped live turn must not add a verdict finding")
	}
	noCmd := testNotLiveFindings(cov, false)
	if noCmd.Scenarios[0].Reason != "not drivable from the worktree" || len(noCmd.Tested) == 0 {
		t.Fatalf("no-command findings = %+v", noCmd)
	}
}

// commitExtraFile adds a second changed path on the feature branch and returns
// the new head.
func commitExtraFile(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, dir, "add", ".")
	gitCmd(t, dir, "commit", "-q", "-m", "extra")
	return gitCmd(t, dir, "rev-parse", "HEAD")
}

func runLiveFalseStep(t *testing.T, dir, baseSHA, headSHA string, cmds config.Commands, entries []config.TestPathInstruction) (*pipeline.StepOutcome, []string, int) {
	t.Helper()
	calls := 0
	var prompts []string
	ag := &mockAgent{name: "test", runFn: func(_ context.Context, opts agent.RunOpts) (*agent.Result, error) {
		calls++
		prompts = append(prompts, opts.Prompt)
		return &agent.Result{Output: json.RawMessage(passingScenarioFindingsJSON)}, nil
	}}
	sctx := newTestContextWithDBRecords(t, ag, dir, baseSHA, headSHA, cmds)
	sctx.Config.Commands = cmds
	sctx.Config.Test.PathInstructions = entries
	outcome, err := (&TestStep{}).Execute(sctx)
	if err != nil {
		t.Fatal(err)
	}
	return outcome, prompts, calls
}

func TestTestStep_LiveFalseSkipsLiveTurnWhenEveryPathMatches(t *testing.T) {
	t.Parallel()
	for _, withCommand := range []bool{true, false} {
		dir, baseSHA, headSHA := setupGitRepo(t)
		cmds := config.Commands{}
		reason := "not drivable from the worktree"
		if withCommand {
			cmds.Test = "true"
			reason = "covered by commands.test"
		}
		outcome, _, calls := runLiveFalseStep(t, dir, baseSHA, headSHA, cmds, []config.TestPathInstruction{{Path: "*.txt", Live: boolPtr(false)}})
		if calls != 0 {
			t.Fatalf("withCommand=%v: live turn ran %d time(s)", withCommand, calls)
		}
		if outcome.NeedsApproval {
			t.Fatalf("withCommand=%v: skipped live validation must not park: %s", withCommand, outcome.Findings)
		}
		parsed, err := types.ParseFindingsJSON(outcome.Findings)
		if err != nil {
			t.Fatal(err)
		}
		if parsed.Verdict != types.TestVerdictGo || len(parsed.Scenarios) != 1 || parsed.Scenarios[0].Reason != reason || parsed.Scenarios[0].Result != types.ScenarioResultUntested {
			t.Fatalf("withCommand=%v: findings = %s", withCommand, outcome.Findings)
		}
		if withCommand && (len(parsed.Tested) != 1 || !strings.Contains(parsed.Tested[0], "true")) {
			t.Fatalf("configured command missing from tested: %v", parsed.Tested)
		}
	}
}

func TestTestStep_LiveFalseCommandCoverageExcludesLocalChecks(t *testing.T) {
	t.Parallel()
	for _, repositoryCommand := range []string{"", "true"} {
		for _, localCommand := range []string{"exit 0", "exit 9"} {
			dir, baseSHA, headSHA := setupGitRepo(t)
			ag := &mockAgent{name: "test", runFn: func(context.Context, agent.RunOpts) (*agent.Result, error) {
				t.Fatal("all matched paths must skip the evidence agent")
				return nil, nil
			}}
			sctx := newTestContextWithDBRecords(t, ag, dir, baseSHA, headSHA, config.Commands{Test: repositoryCommand})
			sctx.Config.CommandOverrides = map[string]config.CommandOverride{"test": {Additional: []string{localCommand}}}
			sctx.Config.Test.PathInstructions = []config.TestPathInstruction{{Path: "*.txt", Live: boolPtr(false)}}
			outcome, err := (&TestStep{}).Execute(sctx)
			if err != nil {
				t.Fatal(err)
			}
			parsed, err := types.ParseFindingsJSON(outcome.Findings)
			if err != nil {
				t.Fatal(err)
			}
			wantReason := "not drivable from the worktree"
			if repositoryCommand != "" {
				wantReason = "covered by commands.test"
			}
			if len(parsed.Scenarios) != 1 || parsed.Scenarios[0].Reason != wantReason || parsed.Scenarios[0].Live || parsed.Scenarios[0].Result != types.ScenarioResultUntested || parsed.Verdict != types.TestVerdictGo {
				t.Fatalf("repository=%q local=%q: unexpected scenario evidence: %s", repositoryCommand, localCommand, outcome.Findings)
			}
			for _, summary := range []string{parsed.Summary, parsed.TestingSummary} {
				if !strings.Contains(summary, wantReason) || (repositoryCommand == "" && strings.Contains(summary, "covered by commands.test")) {
					t.Fatalf("repository=%q local=%q: incorrect attribution: %s", repositoryCommand, localCommand, summary)
				}
			}
			if len(parsed.Tested) == 0 || !strings.Contains(strings.Join(parsed.Tested, "\n"), localCommand) {
				t.Fatalf("local check missing from tested: %v", parsed.Tested)
			}
			wantFailure := localCommand == "exit 9"
			if outcome.NeedsApproval != wantFailure || (outcome.ExitCode != 0) != wantFailure {
				t.Fatalf("local=%q: approval=%v exit=%d", localCommand, outcome.NeedsApproval, outcome.ExitCode)
			}
		}
	}
}

func TestTestStep_LiveFalseMixedChangeKeepsNormalPrompts(t *testing.T) {
	t.Parallel()
	dir, baseSHA, _ := setupGitRepo(t)
	headSHA := commitExtraFile(t, dir, "app/main.go")
	for _, fixing := range []bool{false, true} {
		baseline, _, err := runTestStepPrompts(t, dir, baseSHA, headSHA, fixing, nil)
		if err != nil {
			t.Fatal(err)
		}
		mixed, _, err := runTestStepPrompts(t, dir, baseSHA, headSHA, fixing, func(sctx *pipeline.StepContext) {
			sctx.Config.Test.PathInstructions = []config.TestPathInstruction{{Path: "feature.txt", Live: boolPtr(false)}}
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(baseline) == 0 || len(mixed) != len(baseline) {
			t.Fatalf("fixing=%v: got %d prompts, want %d nonempty baseline prompts", fixing, len(mixed), len(baseline))
		}
		for i := range baseline {
			if mixed[i] != baseline[i] {
				t.Fatalf("fixing=%v turn %d: a partial live:false match changed the emitted prompt", fixing, i)
			}
		}
	}
}

func TestTestStep_LiveFalseUnsetOrUnmatchedKeepsLiveTurn(t *testing.T) {
	t.Parallel()
	dir, baseSHA, headSHA := setupGitRepo(t)
	for _, entries := range [][]config.TestPathInstruction{
		nil,
		{{Path: "docs/**", Live: boolPtr(false)}},
		{{Path: "*.txt", Instructions: "x", Live: boolPtr(true)}},
	} {
		_, prompts, calls := runLiveFalseStep(t, dir, baseSHA, headSHA, config.Commands{}, entries)
		if calls != 1 || strings.Contains(prompts[0], "marked not drivable live") {
			t.Fatalf("entries %+v: calls=%d prompt=%s", entries, calls, prompts[0])
		}
	}
}
