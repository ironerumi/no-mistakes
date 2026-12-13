package steps

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/kunchenguid/no-mistakes/internal/config"
)

// moveRepo commits, on top of the template head, a pure git-mv of base.txt,
// an edited rename, a rename that only flips the executable bit, and an
// outright deletion, so every exemption class sits in one base..head range.
func moveRepo(t *testing.T) (dir, baseSHA, headSHA string) {
	t.Helper()
	dir, baseSHA, _ = setupGitRepo(t)
	write := func(name, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The review step resolves its base from the main branch, so the files a
	// later commit moves must exist there.
	gitCmd(t, dir, "checkout", "-q", "main")
	write("edited.txt", "one\ntwo\nthree\nfour\nfive\nsix\n")
	write("modeflip.sh", "echo hi\n")
	write("gone.txt", "obsolete\n")
	gitCmd(t, dir, "add", "-A")
	gitCmd(t, dir, "commit", "-q", "-m", "base files")
	baseSHA = gitCmd(t, dir, "rev-parse", "HEAD")
	gitCmd(t, dir, "checkout", "-q", "-b", "moves")
	if err := os.MkdirAll(filepath.Join(dir, "moved"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, dir, "mv", "base.txt", "moved/base.txt")
	gitCmd(t, dir, "mv", "edited.txt", "moved/edited.txt")
	write("moved/edited.txt", "one\ntwo\nthree\nfour\nfive\nsix\nseven\n")
	gitCmd(t, dir, "mv", "modeflip.sh", "moved/modeflip.sh")
	if err := os.Chmod(filepath.Join(dir, "moved/modeflip.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, dir, "rm", "-q", "gone.txt")
	write("feature.txt", "feature code\n")
	gitCmd(t, dir, "add", "-A")
	gitCmd(t, dir, "commit", "-q", "-m", "move things")
	return dir, baseSHA, gitCmd(t, dir, "rev-parse", "HEAD")
}

func TestReviewCoverageExemptions_ClassifiesMovesAndDeletions(t *testing.T) {
	t.Parallel()
	dir, baseSHA, headSHA := moveRepo(t)
	got, err := reviewCoverageExemptions(context.Background(), dir, baseSHA+".."+headSHA)
	if err != nil {
		t.Fatal(err)
	}
	byPath := make(map[string]coverageExemption, len(got))
	for _, e := range got {
		byPath[e.Path] = e
	}
	want := map[string]coverageExemption{
		"base.txt":       {Path: "base.txt", Partner: "moved/base.txt", Deleted: true},
		"moved/base.txt": {Path: "moved/base.txt", Partner: "base.txt"},
		"edited.txt":     {Path: "edited.txt", Partner: "moved/edited.txt", Deleted: true},
		"modeflip.sh":    {Path: "modeflip.sh", Partner: "moved/modeflip.sh", Deleted: true},
		"gone.txt":       {Path: "gone.txt", Deleted: true},
	}
	if !reflect.DeepEqual(byPath, want) {
		t.Fatalf("exemptions = %+v\nwant %+v", byPath, want)
	}
}

func TestReviewPathsAndInstructions_InstructionCoverageKeepsARenamePairReviewable(t *testing.T) {
	t.Parallel()
	changed := []string{"old/a.go", "new/a.go", "gone.go", "app.go"}
	exemptions := []coverageExemption{
		{Path: "old/a.go", Partner: "new/a.go", Deleted: true},
		{Path: "new/a.go", Partner: "old/a.go"},
		{Path: "gone.go", Deleted: true},
	}
	t.Run("no instruction", func(t *testing.T) {
		reviewable, _, dropped := reviewPathsAndInstructions(changed, exemptions, &config.Config{}, nil)
		if !reflect.DeepEqual(reviewable, []string{"app.go"}) {
			t.Fatalf("reviewable = %v, want [app.go]", reviewable)
		}
		if len(dropped) != 3 {
			t.Fatalf("dropped = %+v, want all three exemptions", dropped)
		}
	})
	t.Run("instruction on the rename source", func(t *testing.T) {
		cfg := &config.Config{}
		cfg.Review.PathInstructions = []config.PathInstruction{{Path: "old/**", Instructions: "Moves out of old/ need a migration note."}}
		reviewable, prompt, dropped := reviewPathsAndInstructions(changed, exemptions, cfg, nil)
		if !reflect.DeepEqual(reviewable, []string{"old/a.go", "new/a.go", "app.go"}) {
			t.Fatalf("reviewable = %v, want the whole rename pair kept", reviewable)
		}
		if !strings.Contains(prompt, "old/a.go") {
			t.Fatalf("instruction block lost its file: %s", prompt)
		}
		if len(dropped) != 1 || dropped[0].Path != "gone.go" {
			t.Fatalf("dropped = %+v, want only gone.go", dropped)
		}
	})
}

func TestReviewCoverageExemptions_ReorderedLinesAreNotIdenticalContent(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"committed", "staged", "worktree"} {
		for _, reordered := range []bool{false, true} {
			t.Run(state+"/reordered="+fmt.Sprint(reordered), func(t *testing.T) {
				t.Parallel()
				dir, _, _ := setupGitRepo(t)
				original := "one\ntwo\nthree\nfour\nfive\nsix\n"
				if err := os.WriteFile(filepath.Join(dir, "base.txt"), []byte(original), 0o644); err != nil {
					t.Fatal(err)
				}
				gitCmd(t, dir, "add", "base.txt")
				gitCmd(t, dir, "commit", "-qm", "original lines")
				base := gitCmd(t, dir, "rev-parse", "HEAD")
				gitCmd(t, dir, "mv", "base.txt", "moved.txt")
				if reordered {
					if err := os.WriteFile(filepath.Join(dir, "moved.txt"), []byte("six\nfive\nfour\nthree\ntwo\none\n"), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				if state != "worktree" {
					gitCmd(t, dir, "add", "-A")
				}
				diffRange := base
				if state == "committed" {
					gitCmd(t, dir, "commit", "-qm", "rename")
					diffRange += "..HEAD"
				}
				if raw := gitCmd(t, dir, "diff", "--raw", "-M", diffRange); !strings.Contains(raw, "R100") {
					t.Fatalf("fixture must exercise Git's identical similarity score: %s", raw)
				}
				got, err := reviewCoverageExemptions(context.Background(), dir, diffRange)
				if err != nil {
					t.Fatal(err)
				}
				want := []coverageExemption{{Path: "base.txt", Partner: "moved.txt", Deleted: true}}
				if !reordered {
					want = append(want, coverageExemption{Path: "moved.txt", Partner: "base.txt"})
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("exemptions = %+v, want %+v for identical-content-only coverage", got, want)
				}
			})
		}
	}
}

func TestReviewPathsAndInstructions_RenameInstructionsOverridePushedIgnores(t *testing.T) {
	t.Parallel()
	changed := []string{"old/a.go", "new/a.go"}
	for _, pure := range []bool{false, true} {
		for _, instructionPath := range changed {
			for _, trustedIgnore := range []string{"", "old/**", "new/**"} {
				for _, anchored := range []bool{false, true} {
					name := fmt.Sprintf("pure=%t/instruction=%s/trustedIgnore=%s/anchored=%t", pure, instructionPath, trustedIgnore, anchored)
					t.Run(name, func(t *testing.T) {
						exemptions := []coverageExemption{{Path: changed[0], Partner: changed[1], Deleted: true}}
						if pure {
							exemptions = append(exemptions, coverageExemption{Path: changed[1], Partner: changed[0]})
						}
						cfg := &config.Config{IgnorePatterns: []string{"old/**", "new/**"}}
						if trustedIgnore != "" {
							cfg.TrustedIgnorePatterns = []string{trustedIgnore}
						}
						cfg.Review.PathInstructions = []config.PathInstruction{{Path: instructionPath, Instructions: "Check migration compatibility."}}
						findings := ""
						if anchored {
							findings = `{"findings":[{"id":"f1","severity":"warning","file":"old/a.go","description":"Check this move."}]}`
						}
						got, _, dropped := reviewPathsAndInstructions(changed, exemptions, cfg, nil, findings)
						want := changed
						switch trustedIgnore {
						case "old/**":
							want = []string{"new/a.go"}
						case "new/**":
							want = []string{"old/a.go"}
						}
						if !reflect.DeepEqual(got, want) || len(dropped) != 0 {
							t.Fatalf("reviewable = %v, dropped = %+v; want %v with no exemptions", got, dropped, want)
						}
					})
				}
			}
		}
	}
}

func TestWithoutAnchoredExemptions_KeepsFilesAFindingMustBeVerifiedOn(t *testing.T) {
	t.Parallel()
	exemptions := []coverageExemption{
		{Path: "old/a.go", Partner: "new/a.go", Deleted: true},
		{Path: "new/a.go", Partner: "old/a.go"},
		{Path: "gone.go", Deleted: true},
		{Path: "other.go", Deleted: true},
	}
	selected := `{"findings":[{"id":"f1","severity":"warning","file":"gone.go","line":3,"description":"x"},{"id":"f2","severity":"warning","file":"new/a.go","line":1,"description":"y"}]}`
	got := withoutAnchoredExemptions(exemptions, selected, "")
	if len(got) != 1 || got[0].Path != "other.go" {
		t.Fatalf("exemptions = %+v, want only other.go left exempt", got)
	}
}

func TestReviewStep_PureMovesAndDeletionsLeaveTheCoverageChecklist(t *testing.T) {
	t.Parallel()
	dir, baseSHA, headSHA := moveRepo(t)
	// The reviewer honestly lists a moved file it read; that must not count
	// as an out-of-scope coverage entry.
	ag := newStaticReviewAgent(coverageFindingJSON([]string{"feature.txt", "moved/edited.txt", "moved/modeflip.sh", "moved/base.txt"}))
	sctx := newTestContextWithDBRecords(t, ag, dir, baseSHA, headSHA, config.Commands{})

	outcome, err := (&ReviewStep{}).Execute(sctx)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if outcome.NeedsApproval {
		t.Fatal("a full checklist record must certify the head")
	}
	if len(ag.calls) != 1 {
		t.Fatalf("review invocations = %d, want 1 (no coverage completion pass)", len(ag.calls))
	}
	wantReviewable := []string{"feature.txt", "moved/edited.txt", "moved/modeflip.sh"}
	if !reflect.DeepEqual(outcome.ReviewablePaths, wantReviewable) {
		t.Fatalf("ReviewablePaths = %v, want %v", outcome.ReviewablePaths, wantReviewable)
	}
	prompt := ag.calls[0].Prompt
	for _, want := range []string{
		"Moved or deleted files outside that checklist",
		"- moved/base.txt (pure rename of base.txt: identical content and mode)\n",
		"- base.txt (renamed to moved/base.txt)\n",
		"- edited.txt (renamed to moved/edited.txt)\n",
		"- gone.txt (deleted)\n",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q:\n%s", want, prompt)
		}
	}
}

func TestReviewStep_MoveOnlyChangeStillGetsAReviewTurn(t *testing.T) {
	t.Parallel()
	dir, baseSHA, _ := setupGitRepo(t)
	gitCmd(t, dir, "checkout", "-q", baseSHA)
	gitCmd(t, dir, "mv", "base.txt", "moved.txt")
	gitCmd(t, dir, "commit", "-q", "-m", "move")
	headSHA := gitCmd(t, dir, "rev-parse", "HEAD")
	ag := newStaticReviewAgent(coverageFindingJSON([]string{}))
	sctx := newTestContextWithDBRecords(t, ag, dir, baseSHA, headSHA, config.Commands{})

	outcome, err := (&ReviewStep{}).Execute(sctx)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if len(ag.calls) != 1 {
		t.Fatalf("review invocations = %d, want 1: a move can leave a reference dangling", len(ag.calls))
	}
	if outcome.NeedsApproval || len(outcome.ReviewablePaths) != 0 {
		t.Fatalf("outcome = %+v, want a clean round with an empty checklist", outcome)
	}
}

func TestReviewCoverageExemptionSectionIsBounded(t *testing.T) {
	t.Parallel()
	if got := reviewCoverageExemptionSection(nil); got != "" {
		t.Fatalf("no exemptions must leave the prompt unchanged, got %q", got)
	}
	many := make([]coverageExemption, maxCoverageExemptionPromptLines+5)
	for i := range many {
		many[i] = coverageExemption{Path: "f" + strings.Repeat("x", i%3), Deleted: true}
	}
	got := reviewCoverageExemptionSection(many)
	if n := strings.Count(got, " (deleted)\n"); n != maxCoverageExemptionPromptLines {
		t.Fatalf("listed %d entries, want %d", n, maxCoverageExemptionPromptLines)
	}
	if !strings.Contains(got, "and 5 more") {
		t.Fatalf("missing overflow count: %s", got)
	}
}

// A round with a blocking finding skips the completion pass, and its
// ReviewedPaths is what clears carried findings; one out-of-checklist entry
// there would make the executor ignore the whole record.
func TestReviewStep_ExemptedPathsNeverReachTheCoverageRecord(t *testing.T) {
	t.Parallel()
	dir, baseSHA, headSHA := moveRepo(t)
	output := `{"findings":[{"id":"f1","severity":"warning","file":"feature.txt","line":1,"description":"d","action":"auto-fix"}],"risk_level":"low","risk_rationale":"r","risk_scope":"source-or-external","reviewed_paths":["feature.txt","moved/edited.txt","moved/modeflip.sh","moved/base.txt","gone.txt"]}`
	ag := newStaticReviewAgent(output)
	sctx := newTestContextWithDBRecords(t, ag, dir, baseSHA, headSHA, config.Commands{})

	outcome, err := (&ReviewStep{}).Execute(sctx)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !outcome.NeedsApproval {
		t.Fatal("a blocking finding must park")
	}
	want := []string{"feature.txt", "moved/edited.txt", "moved/modeflip.sh"}
	if !reflect.DeepEqual(outcome.ReviewedPaths, want) {
		t.Fatalf("ReviewedPaths = %v, want %v", outcome.ReviewedPaths, want)
	}
}
