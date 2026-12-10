package steps

import (
	"fmt"
	"slices"
	"strings"

	"github.com/kunchenguid/no-mistakes/internal/config"
	"github.com/kunchenguid/no-mistakes/internal/git"
	"github.com/kunchenguid/no-mistakes/internal/pipeline"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

// testRunbookSections renders the Test step's repository guidance for both the
// repair and the evidence prompt: the operator's machine-local runbook, then
// the trusted runbook (inline test.instructions or test.instructions_file),
// then the trusted test.path_instructions blocks that match the change. With
// none of the trusted file-backed or path-scoped settings configured it makes
// no Git call and returns exactly the runbook text it returned before they
// existed. A trusted file that cannot be read, or guidance over the prompt
// budget, fails the step closed.
func testRunbookSections(sctx *pipeline.StepContext, baseSHA string) (string, error) {
	trusted, err := trustedTestInstructionsSection(sctx)
	if err != nil {
		return "", err
	}
	scoped, err := testPathInstructionsSection(sctx, baseSHA)
	if err != nil {
		return "", err
	}
	return repositoryTestInstructionsSection(sctx) + trusted + scoped, nil
}

func trustedTestInstructionsSection(sctx *pipeline.StepContext) (string, error) {
	if sctx.Config == nil {
		return "", nil
	}
	if instructions := strings.TrimSpace(sctx.Config.Test.Instructions); instructions != "" {
		return "\nRepository live-validation runbook (trusted, from the default branch):\n" +
			sanitizePromptMultilineText(instructions) + "\n", nil
	}
	name := sctx.Config.Test.InstructionsFile
	if name == "" {
		return "", nil
	}
	text, err := readTrustedInstructionsFile(sctx, "test.instructions_file", name)
	if err != nil {
		return "", err
	}
	return "\nRepository live-validation runbook (trusted, from " + promptPath(name) + " on the default branch):\n" + text + "\n", nil
}

// readTrustedInstructionsFile reads one instructions_file from the pinned
// trusted commit and returns it as the prompt will carry it. A file the prompt
// renderer would reduce to nothing fails like a missing one, so configured
// guidance never disappears without a word.
func readTrustedInstructionsFile(sctx *pipeline.StepContext, setting, name string) (string, error) {
	raw, err := readTrustedTreeFile(sctx.Ctx, sctx.WorkDir, sctx.Config.TrustedConfigSHA, setting, name, config.MaxTrustedInstructionsFileBytes)
	if err != nil {
		return "", err
	}
	text := sanitizePromptMultilineText(raw)
	if text == "" || config.RenderedInstructions(raw) == "" {
		return "", fmt.Errorf("%s %q is left empty once merge-conflict markers and whitespace are removed", setting, name)
	}
	return text, nil
}

// testPathInstructionsSection renders the trusted test.path_instructions
// blocks whose glob matches the change. Matching uses the COMPLETE changed-file
// list between the base and the current head, never the ignore_patterns
// subset, for the reason matchPathInstructions documents: ignore_patterns comes
// from the pushed branch and must not be able to drop a maintainer's rule.
// Every instructions_file is read, matched or not, so a broken entry fails the
// first run rather than the first run that happens to touch its path.
func testPathInstructionsSection(sctx *pipeline.StepContext, baseSHA string) (string, error) {
	if sctx.Config == nil || len(sctx.Config.Test.PathInstructions) == 0 {
		return "", nil
	}
	rules := make([]config.PathInstruction, 0, len(sctx.Config.Test.PathInstructions))
	for i, entry := range sctx.Config.Test.PathInstructions {
		text := entry.Instructions
		if entry.InstructionsFile != "" {
			read, err := readTrustedInstructionsFile(sctx, fmt.Sprintf("test.path_instructions[%d].instructions_file", i), entry.InstructionsFile)
			if err != nil {
				return "", err
			}
			text = read
		}
		if text == "" {
			continue // a bare live: false marker has no prompt text
		}
		if text == "" {
			continue // a bare live: false marker has no prompt text
		}
		rules = append(rules, config.PathInstruction{Path: entry.Path, Instructions: text})
	}
	if err := config.ValidateTestPathInstructionsBudget(rules); err != nil {
		return "", err
	}
	changedFiles, err := git.Run(sctx.Ctx, sctx.WorkDir, "diff", "--name-only", "-z", "--no-renames", baseSHA+".."+sctx.Run.HeadSHA)
	if err != nil {
		return "", fmt.Errorf("get changed files for test.path_instructions: %w", err)
	}
	matches := matchPathInstructions(changedPathList(changedFiles), rules)
	logStepPathInstructions(sctx.Log, "test", "trusted", matches)
	if len(matches.Blocks) == 0 {
		return "", nil
	}
	return "\n" + config.TestPathInstructionsHeading + "\n" + pathInstructionBlocksText(matches) + "\n", nil
}

// logUnknownTestKeys reports keys under test: that this version ignores. Only
// the step log carries it; the prompt is unchanged.
func logUnknownTestKeys(sctx *pipeline.StepContext) {
	if sctx.Config == nil || len(sctx.Config.Test.UnknownKeys) == 0 {
		return
	}
	sctx.Log(fmt.Sprintf("warning: ignoring unrecognized test setting(s), which have no effect: %s; check the spelling against the repository config reference", strings.Join(sctx.Config.Test.UnknownKeys, ", ")))
}

// Reasons recorded for a scenario the Test step skipped because its paths are
// marked live: false.
const (
	testNotLiveReasonCovered       = "covered by commands.test"
	testNotLiveReasonNotDrivable   = "not drivable from the worktree"
	testNotLiveScenarioNamePattern = "changes under %s"
)

// testLiveCoverage is the Test step's live-validation decision for one run.
// NotLive holds the changed paths matched by a live: false entry and Patterns
// the matching entries' globs, in config order. AllNotLive is true only when
// the change is non-empty and every changed path is in NotLive; only then is
// the live-validation turn skipped.
type testLiveCoverage struct {
	NotLive    []string
	Patterns   []string
	AllNotLive bool
}

// decideTestLiveCoverage matches the COMPLETE changed-file list (never the
// ignore_patterns subset, for the reason matchPathInstructions documents)
// against the live: false entries. With no such entry it is the zero value.
func decideTestLiveCoverage(changed []string, entries []config.TestPathInstruction) testLiveCoverage {
	var out testLiveCoverage
	var patterns []string
	for _, entry := range entries {
		if entry.NotLive() {
			patterns = append(patterns, strings.TrimSpace(entry.Path))
		}
	}
	if len(patterns) == 0 {
		return out
	}
	used := make(map[string]bool, len(patterns))
	for _, path := range changed {
		for _, pattern := range patterns {
			if matchIgnorePattern(path, pattern) {
				out.NotLive = append(out.NotLive, path)
				used[pattern] = true
				break
			}
		}
	}
	for _, pattern := range patterns {
		if used[pattern] {
			out.Patterns = append(out.Patterns, pattern)
			delete(used, pattern)
		}
	}
	out.AllNotLive = len(changed) > 0 && len(out.NotLive) == len(changed)
	return out
}

// testLiveCoverageForRun resolves the decision from the trusted
// test.path_instructions. With no live: false entry it makes no Git call.
func testLiveCoverageForRun(sctx *pipeline.StepContext, baseSHA string) (testLiveCoverage, error) {
	if sctx.Config == nil || !slices.ContainsFunc(sctx.Config.Test.PathInstructions, config.TestPathInstruction.NotLive) {
		return testLiveCoverage{}, nil
	}
	changedFiles, err := git.Run(sctx.Ctx, sctx.WorkDir, "diff", "--name-only", "-z", "--no-renames", baseSHA+".."+sctx.Run.HeadSHA)
	if err != nil {
		return testLiveCoverage{}, fmt.Errorf("get changed files for test.path_instructions: %w", err)
	}
	return decideTestLiveCoverage(changedPathList(changedFiles), sctx.Config.Test.PathInstructions), nil
}

// testNotLiveReason is the reason recorded for every skipped scenario: the
// configured test command covers them when one ran, otherwise nothing could.
func testNotLiveReason(ranCommand bool) string {
	if ranCommand {
		return testNotLiveReasonCovered
	}
	return testNotLiveReasonNotDrivable
}

// testNotLiveFindings builds the evidence the skipped live-validation turn
// would have returned: one untested, not-live scenario per matching live:
// false entry, verdict "go" (which never parks), and a summary naming what ran.
func testNotLiveFindings(coverage testLiveCoverage, ranCommand bool) Findings {
	reason := testNotLiveReason(ranCommand)
	scenarios := make([]types.TestScenario, 0, len(coverage.Patterns))
	for _, pattern := range coverage.Patterns {
		scenarios = append(scenarios, types.TestScenario{
			Name:   fmt.Sprintf(testNotLiveScenarioNamePattern, pattern),
			Result: types.ScenarioResultUntested,
			Live:   false,
			Reason: reason,
		})
	}
	summary := "Every changed path is marked live: false in test.path_instructions, so live validation was skipped; its scenarios are untested (" + reason + ")."
	var tested []string
	if !ranCommand {
		tested = []string{"no live validation: every changed path is marked live: false in test.path_instructions"}
	}
	return Findings{
		Summary:        summary,
		Tested:         tested,
		TestingSummary: summary,
		Scenarios:      scenarios,
		Verdict:        types.TestVerdictGo,
	}
}

// testNotLivePromptSection tells the evidence turn which changed paths are not
// drivable live when only some of the change is. Empty when none is.
func testNotLivePromptSection(coverage testLiveCoverage, ranCommand bool) string {
	if len(coverage.NotLive) == 0 || coverage.AllNotLive {
		return ""
	}
	return "\nPaths marked not drivable live (trusted test.path_instructions live: false): " + matchedFilesSummary(coverage.NotLive) +
		"\nDo not derive or drive scenarios for those paths. Report one untested scenario for them with the reason \"" + testNotLiveReason(ranCommand) + "\". Drive scenarios for every other changed path as usual.\n"
}
