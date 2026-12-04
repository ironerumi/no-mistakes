package steps

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kunchenguid/no-mistakes/internal/agent"
	"github.com/kunchenguid/no-mistakes/internal/config"
	"github.com/kunchenguid/no-mistakes/internal/db"
	"github.com/kunchenguid/no-mistakes/internal/pipeline"
	"github.com/kunchenguid/no-mistakes/internal/scm"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

// Without --closes the body never gains a closing reference, even though
// the intent names an issue.
func TestPRStep_NeverInfersClosingReferenceFromIntent(t *testing.T) {
	t.Parallel()
	dir, baseSHA, headSHA := setupGitRepo(t)
	env, _ := fakeGH(t, "")
	bodyFile := envEntry(env, "FAKE_CLI_PR_BODY_FILE")
	sctx := newPRTestContext(t, &mockAgent{name: "test"}, dir, baseSHA, headSHA, config.Commands{})
	sctx.Env = env
	sctx.UserIntent = "Implement issue #95"

	if _, err := (&PRStep{}).Execute(sctx); err != nil {
		t.Fatal(err)
	}
	body := readPRBodyFile(t, bodyFile)
	if strings.Contains(body, "## Issues") || len(extractClosingKeywordLines(body, githubClosingGrammar)) != 0 {
		t.Fatalf("closing reference inferred without --closes:\n%s", body)
	}
}

// The pipeline publishes a closing reference in the intent neutralized, so
// without --closes the PR closes nothing.
func TestPRStep_NeutralizesClosingReferenceInPublishedIntent(t *testing.T) {
	t.Parallel()
	dir, baseSHA, headSHA := setupGitRepo(t)
	env, _ := fakeGH(t, "")
	bodyFile := envEntry(env, "FAKE_CLI_PR_BODY_FILE")
	sctx := newPRTestContext(t, &mockAgent{name: "test"}, dir, baseSHA, headSHA, config.Commands{})
	sctx.Env = env
	sctx.UserIntent = "Refactor X\nFixes #12"

	if _, err := (&PRStep{}).Execute(sctx); err != nil {
		t.Fatal(err)
	}
	body := readPRBodyFile(t, bodyFile)
	if !strings.Contains(body, "Refs #12") || strings.Contains(body, "## Issues") || len(extractClosingKeywordLines(body, githubClosingGrammar)) != 0 {
		t.Fatalf("intent's Fixes #12 must be published neutralized:\n%s", body)
	}
}

// A closing reference in the agent-drafted narrative is published as a plain
// non-closing reference: closure comes only from --closes.
func TestPRStep_NeutralizesClosingReferenceInDraftedNarrative(t *testing.T) {
	t.Parallel()
	dir, baseSHA, headSHA := setupGitRepo(t)
	env, _ := fakeGH(t, "")
	bodyFile := envEntry(env, "FAKE_CLI_PR_BODY_FILE")
	ag := &mockAgent{name: "test", runFn: func(ctx context.Context, opts agent.RunOpts) (*agent.Result, error) {
		payload := json.RawMessage(`{"title":"add widget","body":"## What Changed\n\n- add widget\n\nCloses #7"}`)
		return &agent.Result{Output: payload}, nil
	}}
	sctx := newPRTestContext(t, ag, dir, baseSHA, headSHA, config.Commands{})
	sctx.Env = env

	if _, err := (&PRStep{}).Execute(sctx); err != nil {
		t.Fatal(err)
	}
	body := readPRBodyFile(t, bodyFile)
	if !strings.Contains(body, "Refs #7") || strings.Contains(body, "`#7`") || strings.Contains(body, "## Issues") || len(extractClosingKeywordLines(body, githubClosingGrammar)) != 0 {
		t.Fatalf("drafted closing reference not neutralized:\n%s", body)
	}
}

// A drafted reference to a --closes target stays closing (issue #24); the
// Issues section still carries the explicit line.
func TestPRStep_ClosesKeepsDraftedReferenceAndAddsIssues(t *testing.T) {
	t.Parallel()
	dir, baseSHA, headSHA := setupGitRepo(t)
	env, _ := fakeGH(t, "")
	bodyFile := envEntry(env, "FAKE_CLI_PR_BODY_FILE")
	ag := &mockAgent{name: "test", runFn: func(ctx context.Context, opts agent.RunOpts) (*agent.Result, error) {
		payload := json.RawMessage(`{"title":"add widget","body":"## What Changed\n\n- add widget\n\nCloses #95"}`)
		return &agent.Result{Output: payload}, nil
	}}
	sctx := newPRTestContext(t, ag, dir, baseSHA, headSHA, config.Commands{})
	sctx.Env = env
	if err := sctx.DB.UpdateRunClosingIssueRefs(sctx.Run.ID, []string{"95"}); err != nil {
		t.Fatal(err)
	}

	if _, err := (&PRStep{}).Execute(sctx); err != nil {
		t.Fatal(err)
	}
	body := readPRBodyFile(t, bodyFile)
	if got := strings.Join(extractClosingKeywordLines(body, githubClosingGrammar), "|"); got != "Closes #95" || !strings.Contains(body, "- add widget\n\nCloses #95") || !strings.Contains(body, "## Issues\n\nCloses #95") || strings.Contains(body, "Refs #95") {
		t.Fatalf("closing lines = %q, want the drafted Closes kept and an explicit Issues line:\n%s", got, body)
	}
}

func TestNeutralizeClosingReferences(t *testing.T) {
	t.Parallel()
	in := "Fixes #12 and resolved: owner/repo#3\n- closes #4.\nsee #5, fixes `#6`, `Fixes #7`\n```\nCloses #8\n```\n    Fixes #9"
	want := "Refs #12 and refs owner/repo#3\n- refs #4.\nsee #5, refs #6, `Fixes #7`\n```\nCloses #8\n```\n    Fixes #9"
	got := neutralizeGitHubClosingReferences(in, nil)
	if got != want {
		t.Fatalf("neutralizeClosingReferences = %q, want %q", got, want)
	}
	if again := neutralizeGitHubClosingReferences(got, nil); again != got {
		t.Fatalf("neutralizeClosingReferences is not idempotent: %q", again)
	}
}

func TestNeutralizeClosingReferencesURLForm(t *testing.T) {
	t.Parallel()
	in := "Fixes https://github.com/o/r/issues/12\nresolves: http://ghe.example.com:8080/o/r/pull/3.\nsee https://github.com/o/r/issues/5, `Closes https://github.com/o/r/issues/6`"
	want := "Refs https://github.com/o/r/issues/12\nrefs http://ghe.example.com:8080/o/r/pull/3.\nsee https://github.com/o/r/issues/5, `Closes https://github.com/o/r/issues/6`"
	got := neutralizeGitHubClosingReferences(in, nil)
	if got != want {
		t.Fatalf("neutralizeClosingReferences = %q, want %q", got, want)
	}
	if again := neutralizeGitHubClosingReferences(got, nil); again != got {
		t.Fatalf("neutralizeClosingReferences is not idempotent: %q", again)
	}
}

// A tested command containing backticks renders as an HTML <code> element; it
// must be published exactly as recorded, while prose around it is neutralized.
func TestNeutralizeClosingReferencesLeavesHTMLCodeUnchanged(t *testing.T) {
	t.Parallel()
	rendered := renderTestedDetailFor("git commit -m \"`Fixes #12`\" && echo Fixes #12", prBodyHTML)
	if !strings.HasPrefix(rendered, "<code>") {
		t.Fatalf("tested command did not render as HTML code: %q", rendered)
	}
	in := "Fixes #3 via " + rendered + " then fixes #4\n<pre>\nCloses #5\n</pre>\nresolves #6"
	want := "Refs #3 via " + rendered + " then refs #4\n<pre>\nCloses #5\n</pre>\nrefs #6"
	if got := neutralizeAttestationMarkers(nil, scm.ProviderGitHub, in); got != want {
		t.Fatalf("neutralizeAttestationMarkers = %q, want %q", got, want)
	}
}

// pr.template bodies keep author text verbatim, so the requested reference
// lives in the regenerated appendix, and is not repeated once the author's
// own text closes the same issue.
func TestPRTemplate_ClosesRendersOnceAcrossCreateAndAuthorEditedUpdate(t *testing.T) {
	t.Parallel()
	sctx, _, _ := templateTestContext(t)
	if err := sctx.DB.UpdateRunClosingIssueRefs(sctx.Run.ID, []string{"42", "owner/repo#5"}); err != nil {
		t.Fatal(err)
	}
	env, _ := fakeGH(t, "")
	bodyFile := filepath.Join(t.TempDir(), "body.md")
	sctx.Env = append(env, "FAKE_CLI_PR_BODY_FILE="+bodyFile)

	if _, err := (&PRStep{}).Execute(sctx); err != nil {
		t.Fatalf("create: %v", err)
	}
	created := readPRBodyFile(t, bodyFile)
	parts, err := parsePROwnedBody(created)
	if err != nil {
		t.Fatalf("created body ownership: %v\n%s", err, created)
	}
	for _, line := range []string{"Closes #42", "Closes owner/repo#5"} {
		if strings.Count(created, line) != 1 || !strings.Contains(parts.appendix, line) {
			t.Fatalf("created body should carry %q once in the appendix:\n%s", line, created)
		}
	}

	// The author now closes #42 in their own text; the next refresh keeps it
	// verbatim and stops rendering a second reference to the same issue.
	edited := strings.Replace(created, "# Overview\n", "# Overview\n\nFixes #42\n", 1)
	if err := os.WriteFile(bodyFile, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	env, _ = fakeGH(t, "https://github.com/test/repo/pull/99")
	sctx.Env = append(env, "FAKE_CLI_PR_BODY_FILE="+bodyFile)
	if _, err := (&PRStep{}).Execute(sctx); err != nil {
		t.Fatalf("update: %v", err)
	}
	updated := readPRBodyFile(t, bodyFile)
	if strings.Count(updated, "Fixes #42") != 1 || strings.Contains(updated, "Closes #42") {
		t.Fatalf("#42 should be closed once, by the author's line:\n%s", updated)
	}
	if strings.Count(updated, "Closes owner/repo#5") != 1 {
		t.Fatalf("requested reference dropped on update:\n%s", updated)
	}
}

// The Issues section is derived from the author text actually being written:
// an author removing their own closing line between reads gets the requested
// reference back in the appendix instead of a body that closes nothing.
func TestPROwnershipUpdateRecomputesIssuesFromLatestAuthorText(t *testing.T) {
	t.Parallel()
	_, appendix := ownedFixture(t)
	content, err := composeOwnedPRContent(prOwnedBody{before: "## Summary\n\nFixes #95"}, scm.ProviderGitHub, "", appendix, 0, "", "")
	if err != nil {
		t.Fatal(err)
	}
	host := &ownershipRaceHost{body: content.Body, read: func(h *ownershipRaceHost) error {
		if h.reads == 1 {
			h.body = strings.Replace(h.body, "Fixes #95", "No longer closing here.", 1)
		}
		return nil
	}}
	sctx := &pipeline.StepContext{Ctx: context.Background(), ClosingIssueRefs: []string{"95"}}
	if err := updateOwnedPR(sctx, host, &scm.PR{Number: "42"}, scm.PRContent{Title: content.Title, Body: content.Body}, "", "", appendix, 0); err != nil {
		t.Fatal(err)
	}
	if host.writes != 1 || strings.Contains(host.body, "Fixes #95") || strings.Count(host.body, "Closes #95") != 1 {
		t.Fatalf("written body must close #95 once after the author's edit: writes=%d\n%s", host.writes, host.body)
	}
}

func readPRBodyFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// A run carrying --closes must not skip publication because the PR host is
// unavailable: nothing would close the requested issues. Without --closes the
// step still skips.
func TestPRStep_ClosesFailsInsteadOfSkippingWhenHostUnavailable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, *pipeline.StepContext)
	}{
		{"unauthenticated", func(t *testing.T, sctx *pipeline.StepContext) {
			sctx.Env = append(fakeCIGH(t, "OPEN", `[]`), "FAKE_CLI_AUTH_ERR=not logged in")
		}},
		{"no host", func(_ *testing.T, sctx *pipeline.StepContext) {
			sctx.Repo.UpstreamURL = "https://bitbucket.org/test/repo.git"
		}},
		{"base branch", func(_ *testing.T, sctx *pipeline.StepContext) {
			sctx.Run.Branch = effectivePRBaseBranch(sctx)
		}},
	} {
		for _, refs := range [][]string{nil, {"42"}} {
			t.Run(fmt.Sprintf("%s/closes=%v", tc.name, refs), func(t *testing.T) {
				t.Parallel()
				dir, baseSHA, headSHA := setupGitRepo(t)
				sctx := newPRTestContext(t, &mockAgent{name: "test"}, dir, baseSHA, headSHA, config.Commands{})
				tc.setup(t, sctx)
				if refs != nil {
					if err := sctx.DB.UpdateRunClosingIssueRefs(sctx.Run.ID, refs); err != nil {
						t.Fatal(err)
					}
				}
				outcome, err := (&PRStep{}).Execute(sctx)
				if refs == nil {
					if err != nil || outcome == nil || !outcome.Skipped {
						t.Fatalf("outcome = %+v, err = %v; want skipped", outcome, err)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), "--closes requires publishing a pull request") {
					t.Fatalf("outcome = %+v, err = %v; want failure", outcome, err)
				}
			})
		}
	}
}

// Trailing punctuation and ordered-list items are ordinary ways to write a
// standalone closing line; verification must see them.
func TestClosingKeywordLinesAcceptPunctuationAndOrderedLists(t *testing.T) {
	t.Parallel()
	body := "Fixes #4.\n1. Closes #5\n2) Resolves owner/repo#6;\nThis fixes #7 partly.\n"
	got := strings.Join(extractClosingKeywordLines(body, githubClosingGrammar), "|")
	if got != "Fixes #4.|1. Closes #5|2) Resolves owner/repo#6;" {
		t.Fatalf("extractClosingKeywordLines() = %q", got)
	}
	sctx := &pipeline.StepContext{ClosingIssueRefs: []string{"4", "5", "owner/repo#6"}}
	if err := verifyClosingIssuesInBody(body, sctx); err != nil {
		t.Fatalf("verifyClosingIssuesInBody() = %v", err)
	}
	if err := verifyClosingIssuesInBody("Fixes #5.\n", sctx); err == nil {
		t.Fatal("verifyClosingIssuesInBody() accepted a body missing requested references")
	}
}

// `95` and `<own repo>#95` name the same issue, so it renders exactly once,
// and an author's qualified line for the PR's own repository covers `95`.
func TestPRStep_OwnRepositoryQualifiedReferenceRendersOnce(t *testing.T) {
	t.Parallel()
	dir, baseSHA, headSHA := setupGitRepo(t)
	env, _ := fakeGH(t, "")
	bodyFile := envEntry(env, "FAKE_CLI_PR_BODY_FILE")
	sctx := newPRTestContext(t, &mockAgent{name: "test"}, dir, baseSHA, headSHA, config.Commands{})
	sctx.Env = env
	if err := sctx.DB.UpdateRunClosingIssueRefs(sctx.Run.ID, []string{"95", "Test/Repo#95", "other/repo#95"}); err != nil {
		t.Fatal(err)
	}

	if _, err := (&PRStep{}).Execute(sctx); err != nil {
		t.Fatal(err)
	}
	lines := extractClosingKeywordLines(readPRBodyFile(t, bodyFile), githubClosingGrammar)
	if got := strings.Join(lines, "|"); got != "Closes #95|Closes other/repo#95" {
		t.Fatalf("closing lines = %q, want #95 and other/repo#95 exactly once each", got)
	}

	authored := &pipeline.StepContext{ClosingIssueRefs: []string{"95"}, Repo: sctx.Repo}
	if got := issuesSection(authored, "Closes TEST/repo#95"); got != "" {
		t.Fatalf("issuesSection() = %q, want the author line to cover #95", got)
	}
	if err := verifyClosingIssuesInBody("Closes test/repo#95\n", authored); err != nil {
		t.Fatalf("verifyClosingIssuesInBody() = %v", err)
	}
}

// The GitLab half of the grammar: its default closing pattern adds the gerunds
// and "implements" to GitHub's words and lets a project path nest under
// subgroups. A line GitHub would not close on must not be counted as a closing
// declaration there either, or an author's ordinary sentence would silently
// cover a requested reference.
func TestClosingGrammar_GitLabWordsAndNestedReferences(t *testing.T) {
	t.Parallel()

	for _, line := range []string{
		"Implements #12",
		"Implement #12",
		"Fixing #12",
		"Resolving #12",
		"- Closes: #12.",
		"Closes group/subgroup/project#12",
		"Fixes #1, #2 and #3",
		"Closes issues #12",
	} {
		if got := extractClosingKeywordLines(line, gitlabClosingGrammar); len(got) != 1 {
			t.Fatalf("extractClosingKeywordLines(%q, gitlab) = %v, want the line recognised", line, got)
		}
	}
	// A URL closing reference is protected from generated prose (the neutralizer
	// covers it) but is not a comparable target, so it is deliberately not a
	// closing *line* here: nothing links its host and path back to a
	// canonicalizable reference.
	if got := extractClosingKeywordLines("Closes https://gitlab.example.com/group/subgroup/project/-/issues/12", gitlabClosingGrammar); len(got) != 0 {
		t.Fatalf("extractClosingKeywordLines(URL, gitlab) = %v, want none", got)
	}
	if got := neutralizeGitLabClosingReferences("Closes https://gitlab.example.com/group/subgroup/project/-/issues/12", nil); !strings.Contains(got, `Closes&#32;https://`) {
		t.Fatalf("neutralizeGitLabClosingReferences(URL) = %q, want the URL reference neutralized", got)
	}
	for _, line := range []string{"Implements #12", "Fixing #12"} {
		if got := extractClosingKeywordLines(line, githubClosingGrammar); len(got) != 0 {
			t.Fatalf("extractClosingKeywordLines(%q, github) = %v, want none - GitHub has no such keyword", line, got)
		}
	}
}

func TestNeutralizeGitLabClosingReferences(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		in   string
		want string
	}{
		{"leading zero", "Fixes #012, #34", "Fixes&#32;#012, #34"},
		{"project leading zero", "Fixes project#012, #34", "Fixes&#32;project#012, #34"},
		{"bracket leading zero", "Fixes [issue:012], #34", "Fixes&#32;[issue:012], #34"},
		{"unknown reference", "Fixes future-reference, #34", "Fixes&#32;future-reference, #34"},
		{"colon and spaces", "Closes:   #12", "Closes:&#32;  #12"},
		{"implements", "Implements #12", "Implements&#32;#12"},
		{"gerund", "Fixing #12", "Fixing&#32;#12"},
		{"issues prefix", "Closes issues #12", "Closes&#32;issues #12"},
		{"nested project path", "Closes group/subgroup/project#12", "Closes&#32;group/subgroup/project#12"},
		{"issue url", "Closes https://gitlab.example.com/group/project/-/issues/12", "Closes&#32;https://gitlab.example.com/group/project/-/issues/12"},
		{"legacy issue url", "Closes https://gitlab.com/group/project/issues/12", "Closes&#32;https://gitlab.com/group/project/issues/12"},
		{"incident url", "Closes https://gitlab.com/group/project/-/issues/incident/12", "Closes&#32;https://gitlab.com/group/project/-/issues/incident/12"},
		{"legacy incident url", "Closes https://gitlab.com/group/project/issues/incident/12", "Closes&#32;https://gitlab.com/group/project/issues/incident/12"},
		{"jira key", "Fixes PROJECT-7", "Fixes&#32;PROJECT-7"},
		{"jira key with digits and underscore", "Resolves PROJ_2-7", "Resolves&#32;PROJ_2-7"},
		{"alternative issue prefix", "Closes GL-12", "Closes&#32;GL-12"},
		{"bracketed issue", "Closes [issue:12]", "Closes&#32;[issue:12]"},
		{"bracketed cross-project issue", "Closes [issue:group/subgroup/project/12]", "Closes&#32;[issue:group/subgroup/project/12]"},
		{"mixed targets", "Fixes PROJECT-7, #12 and GL-13", "Fixes&#32;PROJECT-7, #12 and GL-13"},
		{"generic url before issue", "Fixes https://example.com/docs, #12", "Fixes&#32;https://example.com/docs, #12"},
		{"http url before issue", "Fixes http://example.com/docs, #12", "Fixes&#32;http://example.com/docs, #12"},
		{"complete mixed statement", "Closes https://example.com/docs, #12 and group/subgroup/project#13, [issue:14], PROJECT-15", "Closes&#32;https://example.com/docs, #12 and group/subgroup/project#13, [issue:14], PROJECT-15"},
		{"url after native reference", "Fixes #12, https://example.com/docs and #13", "Fixes&#32;#12, https://example.com/docs and #13"},
		{"comma without spaces", "Fixes https://example.com/docs,#12", "Fixes&#32;https://example.com/docs,#12"},
		{"space separated references", "Fixes #12 #13", "Fixes&#32;#12 #13"},
		{"adjacent references", "Fixes #12#13", "Fixes&#32;#12#13"},
		{"repeated issues prefix", "Fixes issues #12, issues #13", "Fixes&#32;issues #12, issues #13"},
		{"statement stops at prose", "Fixes #12, related to #13", "Fixes&#32;#12, related to #13"},
		{"multiple statements", "Fixes #12, #13; Implements #14 and #15", "Fixes&#32;#12, #13; Implements&#32;#14 and #15"},
		{"project work item url", "Closes https://gitlab.example.com/group/project/-/work_items/12", "Closes&#32;https://gitlab.example.com/group/project/-/work_items/12"},
		{"group work item url", "Closes https://gitlab.example.com/groups/group/subgroup/-/work_items/12", "Closes&#32;https://gitlab.example.com/groups/group/subgroup/-/work_items/12"},
		{"fenced work item url", "```\nCloses https://gitlab.com/group/project/-/work_items/12\n```", "```\nCloses&#32;https://gitlab.com/group/project/-/work_items/12\n```"},
		{"inside a fenced block", "```text\nFixes #12\n```", "```text\nFixes&#32;#12\n```"},
		{"inside an indented block", "    Closes #12", "    Closes&#32;#12"},
		{"a reference without a keyword", "Related to #12", "Related to #12"},
		{"an already neutralized reference", "Fixes `#12`", "Fixes&#32;`#12`"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := neutralizeGitLabClosingReferences(tc.in, nil)
			if html.UnescapeString(got) != tc.in {
				t.Fatalf("neutralization changed readable text: %q", got)
			}
			for _, wrap := range [][2]string{{"", ""}, {"```text\n", "\n```"}, {"    ", ""}, {"`", "`"}} {
				input, want := wrap[0]+tc.in+wrap[1], wrap[0]+tc.want+wrap[1]
				if published := neutralizeAttestationMarkers(nil, scm.ProviderGitLab, input); published != want {
					t.Fatalf("published text = %q, want %q", published, want)
				}
			}
			if got != tc.want {
				t.Fatalf("neutralizeGitLabClosingReferences(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if again := neutralizeGitLabClosingReferences(got, nil); again != got {
				t.Fatalf("neutralization is not idempotent: %q -> %q", got, again)
			}
		})
	}
}

// GitHub's neutralizer leaves the GitLab-only words as ordinary text and keeps
// its code-block exemption.
func TestNeutralizeGitHubClosingReferencesLeavesGitLabOnlyFormsAlone(t *testing.T) {
	t.Parallel()

	in := "Implements #12\nFixing #13\n```\nFixes #14\n```\nFixes #15"
	want := "Implements #12\nFixing #13\n```\nFixes #14\n```\nRefs #15"
	if got := neutralizeGitHubClosingReferences(in, nil); got != want {
		t.Fatalf("neutralizeGitHubClosingReferences() = %q, want %q", got, want)
	}
}

// gitlabClosingContext is a StepContext whose repository resolves to GitLab, so
// the closing grammar, the project path, and the rendered references all come
// from the GitLab side.
func gitlabClosingContext(refs ...string) *pipeline.StepContext {
	return &pipeline.StepContext{
		Ctx:              context.Background(),
		Repo:             &db.Repo{ID: "repo-1", UpstreamURL: "https://gitlab.com/group/subgroup/project.git"},
		Run:              &db.Run{ID: "run-1"},
		Config:           &config.Config{},
		ClosingIssueRefs: refs,
	}
}

// A requested reference renders in the Issues section and verifies against the
// published body on GitLab, including a cross-project reference to a project
// nested under subgroups.
func TestIssuesSectionOnGitLabRendersAndVerifiesEveryReferenceForm(t *testing.T) {
	t.Parallel()

	sctx := gitlabClosingContext("42", "77", "other/subgroup/project#5")
	section := issuesSection(sctx, "")
	want := "## Issues\n\nCloses #42\nCloses #77\nCloses other/subgroup/project#5"
	if section != want {
		t.Fatalf("issuesSection() =\n%s\nwant:\n%s", section, want)
	}
	if err := verifyClosingIssuesInBody("body\n\n"+section+"\n", sctx); err != nil {
		t.Fatalf("verifyClosingIssuesInBody() = %v", err)
	}
	if err := verifyClosingIssuesInBody("## Issues\n\nCloses #42\n", sctx); err == nil {
		t.Fatal("verifyClosingIssuesInBody() accepted a body missing two requested references")
	}
}

// The author's own closing line covers a requested reference on GitLab for the
// words GitLab closes on - including "Implements", which GitHub does not.
func TestIssuesSectionAuthorCoverageFollowsTheGitLabGrammar(t *testing.T) {
	t.Parallel()

	sctx := gitlabClosingContext("42")
	if got := issuesSection(sctx, "## Overview\n\nImplements #42\n"); got != "" {
		t.Fatalf("issuesSection() = %q, want the author's GitLab closing line to cover #42", got)
	}
	// The same author text on GitHub closes nothing, so the reference is
	// rendered rather than silently assumed closed.
	sctx.Repo.UpstreamURL = "https://github.com/owner/repo.git"
	if got := issuesSection(sctx, "## Overview\n\nImplements #42\n"); !strings.Contains(got, "Closes #42") {
		t.Fatalf("issuesSection() = %q, want the reference rendered on GitHub", got)
	}
}

// closesBoundaryHost is a Host that only declares the capabilities a case needs
// plus the body read every closing-reference publication verifies against.
type closesBoundaryHost struct {
	scm.Host
	caps scm.Capabilities
}

func (h closesBoundaryHost) Capabilities() scm.Capabilities { return h.caps }

func (h closesBoundaryHost) GetPRContent(context.Context, *scm.PR) (scm.PRContent, error) {
	return scm.PRContent{Title: "title", Body: "body"}, nil
}

// claimClosingIssueRefs is the one gate --closes passes through: it localizes
// the run's references, fails closed on a reference shape the hosting provider
// would misread, and fails closed when the provider does not close issues from
// the body at all.
func TestClaimClosingIssueRefsProviderBoundaries(t *testing.T) {
	t.Parallel()

	closingCaps := scm.Capabilities{ClosingReferences: true}
	for _, tc := range []struct {
		name     string
		upstream string
		provider scm.Provider
		caps     scm.Capabilities
		refs     []string
		wantRefs []string
		wantErr  string
	}{
		{
			name:     "gitlab accepts bare, own-project nested, and cross-project references",
			upstream: "https://gitlab.com/group/subgroup/project.git",
			provider: scm.ProviderGitLab,
			caps:     closingCaps,
			refs:     []string{"42", "GROUP/Subgroup/Project#42", "other/project#7"},
			wantRefs: []string{"42", "other/project#7"},
		},
		{
			name:     "github refuses a nested subgroup reference",
			upstream: "https://github.com/owner/repo.git",
			provider: scm.ProviderGitHub,
			caps:     closingCaps,
			refs:     []string{"group/subgroup/project#42"},
			wantErr:  "GitLab subgroup reference",
		},
		{
			name:     "a provider that cannot close issues from the body is refused",
			upstream: "https://bitbucket.org/test/repo.git",
			provider: scm.ProviderBitbucket,
			caps:     scm.Capabilities{},
			refs:     []string{"42"},
			wantErr:  "does not support closing references",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, baseSHA, headSHA := setupGitRepo(t)
			sctx := newPRTestContext(t, &mockAgent{name: "test"}, dir, baseSHA, headSHA, config.Commands{})
			sctx.Repo.UpstreamURL = tc.upstream
			if err := sctx.DB.UpdateRunClosingIssueRefs(sctx.Run.ID, tc.refs); err != nil {
				t.Fatal(err)
			}

			host := closesBoundaryHost{caps: tc.caps}
			err := claimClosingIssueRefs(sctx, host, tc.provider)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("claimClosingIssueRefs() error = %v, want %q", err, tc.wantErr)
				}
				if len(sctx.ClosingIssueRefs) != 0 {
					t.Fatalf("refs = %v, want none claimed on a refusal", sctx.ClosingIssueRefs)
				}
				return
			}
			if err != nil {
				t.Fatalf("claimClosingIssueRefs() error = %v", err)
			}
			if got := strings.Join(sctx.ClosingIssueRefs, ","); got != strings.Join(tc.wantRefs, ",") {
				t.Fatalf("refs = %q, want %q", got, strings.Join(tc.wantRefs, ","))
			}
		})
	}
}

// End to end on GitLab: a run carrying --closes publishes the reference in the
// merge request description and verifies it by reading the description back.
// The referenceless prose around it stays neutralized, including a drafted
// closing sentence - GitLab's closing pattern is a raw regex over the whole
// description, so that sentence in the body would otherwise close the issue.
func TestPRStep_GitLabClosesRendersAndVerifiesOnTheMR(t *testing.T) {
	t.Parallel()
	dir, baseSHA, headSHA := setupGitRepo(t)

	env, _, stateFile := fakeGlabWithMRState(t)

	ag := &mockAgent{name: "test", runFn: func(ctx context.Context, opts agent.RunOpts) (*agent.Result, error) {
		payload := json.RawMessage(`{"title":"fix: implement the widget","body":"## What Changed\n\n- implement the widget\n\nImplements #95"}`)
		return &agent.Result{Output: payload}, nil
	}}
	sctx := newPRTestContext(t, ag, dir, baseSHA, headSHA, config.Commands{})
	sctx.Env = env
	sctx.Repo.UpstreamURL = "https://gitlab.com/test/repo.git"
	if err := sctx.DB.UpdateRunClosingIssueRefs(sctx.Run.ID, []string{"95", "other/subgroup/project#7"}); err != nil {
		t.Fatal(err)
	}

	assertNotice := capturePRProofNotice(t, sctx, "gitlab")
	step := &PRStep{}
	if _, err := step.Execute(sctx); err != nil {
		t.Fatal(err)
	}
	state, err := os.ReadFile(stateFile)
	if err != nil {
		t.Fatalf("the merge request was never published: %v", err)
	}
	var published struct {
		Description *string `json:"description"`
	}
	if err := json.Unmarshal(state, &published); err != nil {
		t.Fatal(err)
	}
	if published.Description == nil {
		t.Fatal("the created merge request carried no description")
	}
	body := *published.Description
	assertNotice(body)
	if !strings.Contains(body, "## Issues\n\nCloses #95\nCloses other/subgroup/project#7") {
		t.Fatalf("published body lacks the requested closing references:\n%s", body)
	}
	if err := verifyClosingIssuesInBody(body, sctx); err != nil {
		t.Fatalf("verifyClosingIssuesInBody() = %v", err)
	}
	lines := extractClosingKeywordLines(body, gitlabClosingGrammar)
	if got := strings.Join(lines, "|"); got != "Closes #95|Closes other/subgroup/project#7" {
		t.Fatalf("closing lines = %q, want exactly the two requested references:\n%s", got, body)
	}
	if !strings.Contains(body, `Implements&#32;#95`) {
		t.Fatalf("the drafted closing sentence was published live:\n%s", body)
	}
}

// The same run on GitHub publishes the GitHub spelling of protection: the
// drafted sentence's reference is code-spanned, and no backslash escape appears.
func TestPRStep_GitHubClosesKeepsGitHubNeutralization(t *testing.T) {
	t.Parallel()
	dir, baseSHA, headSHA := setupGitRepo(t)

	env, _ := fakeGH(t, "")
	bodyFile := envEntry(env, "FAKE_CLI_PR_BODY_FILE")

	ag := &mockAgent{name: "test", runFn: func(ctx context.Context, opts agent.RunOpts) (*agent.Result, error) {
		payload := json.RawMessage(`{"title":"fix: implement the widget","body":"## What Changed\n\n- implement the widget\n\nImplements #95"}`)
		return &agent.Result{Output: payload}, nil
	}}
	sctx := newPRTestContext(t, ag, dir, baseSHA, headSHA, config.Commands{})
	sctx.Env = env
	if err := sctx.DB.UpdateRunClosingIssueRefs(sctx.Run.ID, []string{"95"}); err != nil {
		t.Fatal(err)
	}

	if _, err := (&PRStep{}).Execute(sctx); err != nil {
		t.Fatal(err)
	}
	body := readPRBodyFile(t, bodyFile)
	if !strings.Contains(body, "## Issues\n\nCloses #95") {
		t.Fatalf("published body lacks the requested closing reference:\n%s", body)
	}
	// "Implements" is not a GitHub closing keyword, so it stays verbatim.
	if !strings.Contains(body, "Implements #95") || strings.Contains(body, `Implements&#32;#95`) {
		t.Fatalf("GitHub body neutralization changed:\n%s", body)
	}
}

func TestHTMLCodeClosingCoverage(t *testing.T) {
	t.Parallel()
	if err := verifyClosingIssuesInBody("Example `<pre>` tag\nCloses #333", &pipeline.StepContext{ClosingIssueRefs: []string{"333"}}); err != nil {
		t.Fatalf("inline code tag hid a live closing declaration: %v", err)
	}
	for _, tag := range []string{"pre", "code", "PRE class=\"example\""} {
		t.Run(tag, func(t *testing.T) {
			name := strings.Fields(tag)[0]
			body := "<" + tag + ">\nCloses #333\n</" + name + ">"
			sctx := &pipeline.StepContext{ClosingIssueRefs: []string{"333"}}
			if err := verifyClosingIssuesInBody(body, sctx); err == nil {
				t.Fatal("GitHub verification credited a reference inside HTML code")
			}
			section := issuesSection(sctx, body)
			if section != "## Issues\n\nCloses #333" {
				t.Fatalf("Issues section = %q, want a live closing declaration", section)
			}
			published := appendIssuesSection(body, section)
			if err := verifyClosingIssuesInBody(published, sctx); err != nil {
				t.Fatal(err)
			}
			if got := issuesSection(sctx, published); got != "" {
				t.Fatalf("live declaration after HTML code was not credited: %q", got)
			}
			if err := verifyClosingIssuesInBody(body, gitlabClosingContext("333")); err != nil {
				t.Fatalf("GitLab raw-text closing declaration was not credited: %v", err)
			}
		})
	}
}

// An HTML code element stays open until its closing tag, even when that tag
// is indented or the element holds a fence marker: the fence and indentation
// rules apply only outside it, so a closing line inside never counts and the
// live Issues line after it always does.
func TestHTMLCodeClosingCoverageWithIndentedClosingTag(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		"<pre>\nCloses #333\n    </pre>",
		"<code>\nCloses #333\n\t</code>",
		"<pre>\n```\nCloses #333\n    </pre>",
		"<code>\n`literal\nCloses #333\n    </code>",
	} {
		t.Run(body, func(t *testing.T) {
			sctx := &pipeline.StepContext{ClosingIssueRefs: []string{"333"}}
			if err := verifyClosingIssuesInBody(body, sctx); err == nil {
				t.Fatal("code-only declaration must not satisfy GitHub closing coverage")
			}
			section := issuesSection(sctx, body)
			if section != "## Issues\n\nCloses #333" {
				t.Fatalf("code-only declaration suppressed the live Issues entry: %q", section)
			}
			if err := verifyClosingIssuesInBody(appendIssuesSection(body, section), sctx); err != nil {
				t.Fatalf("live declaration after the HTML element did not verify: %v", err)
			}
		})
	}
}

func TestHTMLCommentsDoNotChangeClosingCoverage(t *testing.T) {
	t.Parallel()
	for _, comment := range []string{
		"<!-- Use <pre> for logs -->",
		"<!-- Use <code> for commands -->",
		"<!--\nUse <PRE class=\"logs\">\nCloses #333\n-->",
		"<!--\n```\n<code>\nCloses #333\n    -->",
		"<!-- `<pre> -->",
		"<!-- first --> <!-- <code> -->",
	} {
		t.Run(comment, func(t *testing.T) {
			sctx := &pipeline.StepContext{ClosingIssueRefs: []string{"333"}}
			body := comment + "\n\n## Issues\n\nCloses #333"
			if err := verifyClosingIssuesInBody(body, sctx); err != nil {
				t.Fatalf("comment hid the live Issues line: %v", err)
			}
			if got := issuesSection(sctx, body); got != "" {
				t.Fatalf("comment caused duplicate closure: %q", got)
			}
			if err := verifyClosingIssuesInBody(comment, sctx); err == nil {
				t.Fatal("comment alone satisfied closing coverage")
			}
			if got := issuesSection(sctx, comment); got != "## Issues\n\nCloses #333" {
				t.Fatalf("comment suppressed the Issues line: %q", got)
			}
			if got := neutralizeGitHubClosingReferences(body, nil); got != comment+"\n\n## Issues\n\nRefs #333" {
				t.Fatalf("comment changed generated-text neutralization: %q", got)
			}
		})
	}
	for _, tag := range []string{"pre", "code"} {
		t.Run(tag, func(t *testing.T) {
			sctx := &pipeline.StepContext{ClosingIssueRefs: []string{"333"}}
			body := "<" + tag + ">\n<!-- </" + tag + "> -->\nCloses #333\n</" + tag + ">"
			if err := verifyClosingIssuesInBody(body, sctx); err == nil {
				t.Fatal("commented closing tag ended the actual code element")
			}
			if got := issuesSection(sctx, body); got != "## Issues\n\nCloses #333" {
				t.Fatalf("code-only reference suppressed closure: %q", got)
			}
			if got := neutralizeGitHubClosingReferences(body+"\nCloses `#333`", nil); got != body+"\nRefs #333" {
				t.Fatalf("commented closing tag changed neutralization: %q", got)
			}
			if err := verifyClosingIssuesInBody(body+"\nCloses #333", sctx); err != nil {
				t.Fatalf("actual closing tag did not restore coverage: %v", err)
			}
		})
	}
}

func TestDraftedMultiLineCodeSpanDoesNotSuppressIssues(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{config.PRAppendixFull, config.PRAppendixCollapsed, config.PRAppendixMinimal} {
		for _, limit := range []int{0, 2048} {
			t.Run(fmt.Sprintf("%s/limit-%d", mode, limit), func(t *testing.T) {
				sctx := &pipeline.StepContext{Config: &config.Config{}, ClosingIssueRefs: []string{"333"}}
				sctx.Config.PR.Appendix = mode
				body := assembleDraftPRBody(sctx, "Example: `literal\nCloses #333\nend`", "low", "", "", "", limit, scm.ProviderGitHub)
				if !strings.Contains(body, "Example: `literal\nCloses #333\nend`") || !strings.HasSuffix(body, "## Issues\n\nCloses #333") {
					t.Fatalf("drafted code span suppressed the explicit Issues line:\n%s", body)
				}
			})
		}
	}
}

func TestPRStep_HTMLCodeReferenceDoesNotSuppressIssues(t *testing.T) {
	t.Parallel()
	dir, baseSHA, headSHA := setupGitRepo(t)
	env, _ := fakeGH(t, "")
	bodyFile := envEntry(env, "FAKE_CLI_PR_BODY_FILE")
	ag := &mockAgent{name: "test", runFn: func(context.Context, agent.RunOpts) (*agent.Result, error) {
		payload, err := json.Marshal(prContent{Title: "add widget", Body: "## What Changed\n\n- add widget\n\n<pre>\nCloses #333\n</pre>"})
		return &agent.Result{Output: payload}, err
	}}
	sctx := newPRTestContext(t, ag, dir, baseSHA, headSHA, config.Commands{})
	sctx.Env = env
	if err := sctx.DB.UpdateRunClosingIssueRefs(sctx.Run.ID, []string{"333"}); err != nil {
		t.Fatal(err)
	}
	if _, err := (&PRStep{}).Execute(sctx); err != nil {
		t.Fatal(err)
	}
	body := readPRBodyFile(t, bodyFile)
	if !strings.Contains(body, "<pre>\nCloses #333\n</pre>") || !strings.Contains(body, "## Issues\n\nCloses #333") {
		t.Fatalf("published body must preserve code and add a live closing declaration:\n%s", body)
	}
}

func TestGitLabClosingCoverageRequiresLiteralSpaces(t *testing.T) {
	for _, line := range []string{
		"Closes\t#42", "Closes:\t#42", "Closes issues\t#42",
		"Closes #1,\t#42", "Closes #1\tand #42", "Closes #1 and\t#42",
		"Closes #1\t,#42", "Closes #1, and\t#42",
	} {
		t.Run(line, func(t *testing.T) {
			sctx := gitlabClosingContext("42")
			if got := issuesSection(sctx, line); got != "## Issues\n\nCloses #42" {
				t.Fatalf("issuesSection(%q) = %q", line, got)
			}
			if err := verifyClosingIssuesInBody(line, sctx); err == nil {
				t.Fatalf("verification accepted %q", line)
			}
			valid := strings.ReplaceAll(line, "\t", " ")
			if got := issuesSection(sctx, valid); got != "" {
				t.Fatalf("valid line %q not credited: %q", valid, got)
			}
			if err := verifyClosingIssuesInBody(valid, sctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestGitLabClosingCoverageRejectsTabs(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		"Closes\t#42", "Closes: \t#42", "Closes issues\t#42",
		"Closes #1,\t#42", "Closes #1 and\t#42", "Closes #1\tand #42",
	} {
		t.Run(body, func(t *testing.T) {
			sctx := gitlabClosingContext("42")
			if got := issuesSection(sctx, body); got != "## Issues\n\nCloses #42" {
				t.Fatalf("author text suppressed requested closure: %q", got)
			}
			if err := verifyClosingIssuesInBody(body, sctx); err == nil {
				t.Fatal("tab-separated reference verified as a live closure")
			}
			if err := verifyClosingIssuesInBody(appendIssuesSection(body, issuesSection(sctx, body)), sctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPRStep_SuppliedBodyRequestedReferenceStaysClosingOnce(t *testing.T) {
	t.Parallel()
	dir, baseSHA, headSHA := setupGitRepo(t)
	env, _ := fakeGH(t, "")
	bodyFile := envEntry(env, "FAKE_CLI_PR_BODY_FILE")
	sctx := newPRTestContext(t, &mockAgent{name: "test"}, dir, baseSHA, headSHA, config.Commands{})
	sctx.Env = env
	insertCompletedStep(t, sctx, types.StepReview, "", "")
	title, body := "Add widget", "Adds the widget.\n\nCloses #95\n"
	sctx.Run.PRTitle, sctx.Run.PRBody = &title, &body
	if err := sctx.DB.UpdateRunClosingIssueRefs(sctx.Run.ID, []string{"95"}); err != nil {
		t.Fatal(err)
	}
	if _, err := (&PRStep{}).Execute(sctx); err != nil {
		t.Fatal(err)
	}
	published := readPRBodyFile(t, bodyFile)
	if got := strings.Join(extractClosingKeywordLines(published, githubClosingGrammar), "|"); got != "Closes #95" || strings.Count(published, "Closes #95") != 1 || !strings.Contains(published, "Adds the widget.\n\nCloses #95") || strings.Contains(published, "## Issues") || strings.Contains(published, "Refs #95") {
		t.Fatalf("closing lines = %q, want the author's Closes kept once and no duplicate Issues line:\n%s", got, published)
	}
}

// A closing reference is never published code-wrapped: GitHub ignores a
// reference in code, so "Closes `#333`" reads as closing and closes nothing.
func TestNeutralizeGitHubClosingReferencesUnwrapsCodeWrappedTarget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, in, want string }{
		{"requested", "Closes `#333`", "Refs #333"},
		{"requested plain", "Closes #333", "Refs #333"},
		{"not requested", "Fixes `#334`", "Refs #334"},
		{"not requested plain", "fixes #334 partly", "refs #334 partly"},
		{"cross-repo and URL", "Resolves: `o/r#5` and closes `https://github.com/o/r/issues/6`", "Refs o/r#5 and refs https://github.com/o/r/issues/6"},
		{"other spans kept", "Run `make` then Closes `#333`; see `Fixes #7` and `#8`", "Run `make` then Refs #333; see `Fixes #7` and `#8`"},
		{"span with more than the target", "Closes `#333 now`", "Closes `#333 now`"},
		{"double backtick span", "Closes ``#333``", "Refs #333"},
		{"padded span", "Closes ` #333 `", "Refs #333"},
		{"padded longer span", "Closes ```  #333  ```", "Refs #333"},
		{"unrequested longer span", "Fixes `` #334 ``", "Refs #334"},
		{"padded cross-repo and URL", "Resolves: `` o/r#5 `` and closes ``` https://github.com/o/r/issues/6 ```", "Refs o/r#5 and refs https://github.com/o/r/issues/6"},
		{"other longer span kept", "Closes `` #333 now ``", "Closes `` #333 now ``"},
		{"fenced", "```\nCloses `#333`\n```", "```\nCloses `#333`\n```"},
		{"HTML code", "<code>Fixes `#334`</code> then Fixes `#334`", "<code>Fixes `#334`</code> then Refs #334"},
		{"indented HTML close", "<pre>\nCloses #334\n    </pre>\nCloses `#334`", "<pre>\nCloses #334\n    </pre>\nRefs #334"},
		{"HTML precedence over fence", "<code>\n```\nCloses #334\n\t</code>\nCloses `#334`", "<code>\n```\nCloses #334\n\t</code>\nRefs #334"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := neutralizeGitHubClosingReferences(tc.in, nil)
			if got != tc.want {
				t.Fatalf("neutralizeGitHubClosingReferences(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if again := neutralizeGitHubClosingReferences(got, nil); again != got {
				t.Fatalf("not idempotent: %q -> %q", got, again)
			}
		})
	}
}

func TestPRStep_CodeWrappedDraftedClosingReferenceIsPublishedPlain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		closes     []string
		updateText string
		want       string
		target     string
	}{
		{name: "requested double backticks", closes: []string{"333"}, target: "``#333``", want: "Closes #333"},
		{name: "requested padded", closes: []string{"333"}, target: "` #333 `", want: "Closes #333"},
		{name: "unrequested padded double backticks", target: "`` #333 ``", want: "Refs #333"},
		{name: "requested", closes: []string{"333"}, want: "Closes #333"},
		{name: "requested kept update text", closes: []string{"333"}, updateText: config.PRUpdateTextKeep, want: "Closes #333"},
		{name: "not requested", want: "Refs #333"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, baseSHA, headSHA := setupGitRepo(t)
			env, _ := fakeGH(t, "")
			bodyFile := envEntry(env, "FAKE_CLI_PR_BODY_FILE")
			ag := &mockAgent{name: "test", runFn: func(ctx context.Context, opts agent.RunOpts) (*agent.Result, error) {
				target := tc.target
				if target == "" {
					target = "`#333`"
				}
				payload, err := json.Marshal(prContent{Title: "add widget", Body: "## What Changed\n\n- add widget\n\nCloses " + target})
				return &agent.Result{Output: payload}, err
			}}
			sctx := newPRTestContext(t, ag, dir, baseSHA, headSHA, config.Commands{})
			sctx.Env = env
			if tc.updateText != "" {
				sctx.Config.PR.UpdateText = tc.updateText
				sr, err := sctx.DB.InsertStepResult(sctx.Run.ID, types.StepReview)
				if err != nil {
					t.Fatal(err)
				}
				if err := sctx.DB.UpdateStepStatus(sr.ID, types.StepStatusCompleted); err != nil {
					t.Fatal(err)
				}
			}
			if tc.closes != nil {
				if err := sctx.DB.UpdateRunClosingIssueRefs(sctx.Run.ID, tc.closes); err != nil {
					t.Fatal(err)
				}
			}

			if _, err := (&PRStep{}).Execute(sctx); err != nil {
				t.Fatal(err)
			}
			body := readPRBodyFile(t, bodyFile)
			// A requested target stays closing in the drafted narrative (issue
			// #24); the Issues section repeats it only where the body is not
			// author-owned, since an owned body's own Closes line already covers it.
			wantIssues := tc.closes != nil && tc.updateText == ""
			wantCount := 1
			if wantIssues {
				wantCount = 2
			}
			if strings.Contains(body, "`#333`") || strings.Count(body, tc.want) != wantCount || strings.Contains(body, "Refs #333") != (tc.closes == nil) || strings.Contains(body, "## Issues\n\nCloses #333") != wantIssues {
				t.Fatalf("want %q %d times, plain, and Issues only for a requested non-owned body:\n%s", tc.want, wantCount, body)
			}
			wantLines := ""
			if tc.closes != nil {
				wantLines = "Closes #333"
			}
			if got := strings.Join(extractClosingKeywordLines(body, githubClosingGrammar), "|"); got != wantLines {
				t.Fatalf("closing lines = %q, want %q:\n%s", got, wantLines, body)
			}
		})
	}
}

func TestPRTemplate_CodeWrappedRequestedReferenceRendersOnce(t *testing.T) {
	t.Parallel()
	sctx, ag, _ := templateTestContext(t)
	ag.runFn = func(context.Context, agent.RunOpts) (*agent.Result, error) {
		data, _ := json.Marshal(prContent{Title: "feat(pipeline): fill template", Body: filledPRTemplate + "\n\nCloses `#42`\n"})
		return &agent.Result{Output: data}, nil
	}
	if err := sctx.DB.UpdateRunClosingIssueRefs(sctx.Run.ID, []string{"42"}); err != nil {
		t.Fatal(err)
	}
	env, _ := fakeGH(t, "")
	bodyFile := filepath.Join(t.TempDir(), "body.md")
	sctx.Env = append(env, "FAKE_CLI_PR_BODY_FILE="+bodyFile)

	if _, err := (&PRStep{}).Execute(sctx); err != nil {
		t.Fatal(err)
	}
	body := readPRBodyFile(t, bodyFile)
	if strings.Contains(body, "`#42`") || strings.Count(body, "Closes #42") != 1 || strings.Contains(body, "## Issues") || strings.Contains(body, "Refs #42") {
		t.Fatalf("want the narrative's plain Closes kept once and no duplicate Issues line:\n%s", body)
	}
}

func TestPRStep_SuppliedRequestedIssueURLStaysClosing(t *testing.T) {
	t.Parallel()
	dir, baseSHA, headSHA := setupGitRepo(t)
	env, _ := fakeGH(t, "")
	sctx := newPRTestContext(t, &mockAgent{name: "test"}, dir, baseSHA, headSHA, config.Commands{})
	sctx.Env = env
	insertCompletedStep(t, sctx, types.StepReview, "", "")
	title, body := "Add widget", "Adds the widget.\n\nCloses https://github.com/test/repo/issues/325\nCloses https://github.com/other/project/issues/7"
	sctx.Run.PRTitle, sctx.Run.PRBody = &title, &body
	if err := sctx.DB.UpdateRunClosingIssueRefs(sctx.Run.ID, []string{"325", "other/project#7"}); err != nil {
		t.Fatal(err)
	}
	if _, err := (&PRStep{}).Execute(sctx); err != nil {
		t.Fatal(err)
	}
	published := readPRBodyFile(t, envEntry(env, "FAKE_CLI_PR_BODY_FILE"))
	if !strings.Contains(published, body) || strings.Contains(published, "Refs https://github.com/test/repo/issues/325") {
		t.Fatalf("requested issue URL must stay closing in the published author narrative:\n%s", published)
	}
}

func TestRequestedReferencesAreNeutralizedOutsideAuthorNarrative(t *testing.T) {
	t.Parallel()
	sctx := &pipeline.StepContext{Config: &config.Config{}, ClosingIssueRefs: []string{"325"}, UserIntent: "Closes #325"}
	body := assembleDraftPRBody(sctx, "Author: Closes #325", "Risk: Closes #325", "## Testing\n\nTesting: Closes #325", "", "## Evidence\n\nEvidence: Closes #325", 0, scm.ProviderGitHub)
	for _, want := range []string{"Author: Closes #325", "Risk: Refs #325", "Testing: Refs #325", "Evidence: Refs #325", "## Intent\n\nRefs #325", "## Issues\n\nCloses #325"} {
		if !strings.Contains(body, want) {
			t.Fatalf("published body missing %q:\n%s", want, body)
		}
	}
	for _, mode := range []string{config.PRAppendixFull, config.PRAppendixCollapsed, config.PRAppendixMinimal} {
		appendix := appendixEvidence(mode, prBodyFlavorFor(scm.ProviderGitHub), "Risk: Closes #325", "## Testing\n\nTesting: Closes #325", "", scm.ProviderGitHub)
		if strings.Contains(appendix, "Closes #325") || !strings.Contains(appendix, "Refs #325") {
			t.Fatalf("%s appendix must neutralize requested references:\n%s", mode, appendix)
		}
	}
}

// A closing reference to one of the run's own --closes targets stays closing
// in author text: the PR closes it anyway, and a "Refs" there reads as
// "named but kept open" to a repository's PR-body check (issue #24). Shapes
// from ironerumi-tools#342 (--closes 325) and #348 (--closes 326); every other
// target is still neutralized.
func TestNeutralizeKeepsTheRunsOwnClosesTargets(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, closes, in, want string
	}{
		{
			name:   "342 shape: standalone line in the narrative",
			closes: "325",
			in:     "## Summary\n\nAdds the pr-body check.\n\n- one\n- two\n\nCloses #325",
			want:   "## Summary\n\nAdds the pr-body check.\n\n- one\n- two\n\nCloses #325",
		},
		{
			name:   "348 shape: early prose line",
			closes: "326",
			in:     "## Summary\n\nFixes #326 by reading the author section.",
			want:   "## Summary\n\nFixes #326 by reading the author section.",
		},
		{
			name:   "own-repository qualified form",
			closes: "325",
			in:     "Closes test/repo#325",
			want:   "Closes test/repo#325",
		},
		{
			name:   "code-wrapped requested target is unwrapped and kept",
			closes: "325",
			in:     "Closes `#325`",
			want:   "Closes #325",
		},
		{
			name:   "other target is still neutralized",
			closes: "325",
			in:     "Closes #325\nfixes #19\nResolves other/repo#325",
			want:   "Closes #325\nrefs #19\nRefs other/repo#325",
		},
		{
			name:   "same-forge own-repository issue URL stays closing",
			closes: "325",
			in:     "Closes https://github.com/test/repo/issues/325",
			want:   "Closes https://github.com/test/repo/issues/325",
		},
		{
			name:   "code-wrapped requested issue URL stays closing",
			closes: "325",
			in:     "Closes `https://github.com/test/repo/issues/325`",
			want:   "Closes https://github.com/test/repo/issues/325",
		},
		{
			name:   "other forge URL is neutralized",
			closes: "325",
			in:     "Closes https://elsewhere.example/test/repo/issues/325",
			want:   "Refs https://elsewhere.example/test/repo/issues/325",
		},
		{
			name:   "requested other repository issue URL stays closing",
			closes: "other/repo#325",
			in:     "Closes https://github.com/other/repo/issues/325",
			want:   "Closes https://github.com/other/repo/issues/325",
		},
		{
			name:   "unrequested other repository issue URL is neutralized",
			closes: "325",
			in:     "Closes https://github.com/other/repo/issues/325",
			want:   "Refs https://github.com/other/repo/issues/325",
		},
		{
			name:   "requested other repository on another forge is neutralized",
			closes: "other/repo#325",
			in:     "Closes https://elsewhere.example/other/repo/issues/325",
			want:   "Refs https://elsewhere.example/other/repo/issues/325",
		},
		{
			name:   "other repository pull request is not the requested issue",
			closes: "other/repo#325",
			in:     "Closes https://github.com/other/repo/pull/325",
			want:   "Refs https://github.com/other/repo/pull/325",
		},
		{
			name:   "unrequested issue URL is neutralized",
			closes: "325",
			in:     "Closes https://github.com/test/repo/issues/326",
			want:   "Refs https://github.com/test/repo/issues/326",
		},
		{
			name:   "pull request URL is not the requested issue",
			closes: "325",
			in:     "Closes https://github.com/test/repo/pull/325",
			want:   "Refs https://github.com/test/repo/pull/325",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sctx := &pipeline.StepContext{
				ClosingIssueRefs: []string{tc.closes},
				Repo:             &db.Repo{UpstreamURL: "https://github.com/test/repo"},
			}
			got := neutralizeAttestationMarkers(sctx, scm.ProviderGitHub, tc.in)
			if got != tc.want {
				t.Fatalf("neutralizeAttestationMarkers(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if again := neutralizeAttestationMarkers(sctx, scm.ProviderGitHub, got); again != got {
				t.Fatalf("not idempotent: %q -> %q", got, again)
			}
			if without := neutralizeAttestationMarkers(nil, scm.ProviderGitHub, tc.in); strings.Contains(without, "Closes #") || strings.Contains(without, "Fixes #") {
				t.Fatalf("without --closes every reference must be neutralized: %q", without)
			}
		})
	}
}

// GitHub parses a squash commit message as plain text, so recorded evidence
// must not keep a closing phrase even inside code (issue #38). The raw body is
// scanned the same way; only the author narrative and --closes may close.
func TestPRStep_NeutralizesClosingPhrasesInRecordedEvidence(t *testing.T) {
	t.Parallel()
	dir, baseSHA, headSHA := setupGitRepo(t)

	const log = "Fixes #101\nCloses #102\nResolves owner/repo#103\nfixes `#104`\n```\nCloses #95\n```"
	const authorCode = "```\nCloses #7\n```"
	ag := &mockAgent{name: "test", runFn: func(context.Context, agent.RunOpts) (*agent.Result, error) {
		payload, err := json.Marshal(prContent{Title: "fix: widget", Body: "## What Changed\n\n- widget\n\n" + authorCode})
		return &agent.Result{Output: payload}, err
	}}
	sctx := newPRTestContext(t, ag, dir, baseSHA, headSHA, config.Commands{})
	sctx.ClosingIssueRefs = []string{"95"}
	insertCompletedStep(t, sctx, types.StepReview, findingsJSON(t, types.Findings{
		Items:         []types.Finding{{Severity: types.FindingSeverityWarning, Description: "log says\n" + log}},
		RiskLevel:     "low",
		RiskRationale: "log says Fixes #105",
	}), "")
	insertCompletedStep(t, sctx, types.StepTest, findingsJSON(t, types.Findings{
		TestingSummary: "Captured:\n" + log,
		Tested:         []string{log, "`echo Closes #106`"},
		Artifacts:      []types.TestArtifact{{Kind: "command-output", Label: "CLI log", Content: log}},
	}), "")

	content, err := (&PRStep{}).buildPRContent(sctx, "feature", "main", baseSHA, scm.ProviderGitHub, 0)
	if err != nil {
		t.Fatal(err)
	}
	appendix, err := (&PRStep{}).buildPRAppendix(sctx, scm.ProviderGitHub)
	if err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		body string
		want []string
	}{
		"ordinary body":  {content.Body, []string{"Closes #7", "Closes #95"}},
		"owned appendix": {appendix, nil},
	} {
		if got := closingReferenceInTextPattern.FindAllString(tc.body, -1); !slices.Equal(got, tc.want) {
			t.Errorf("%s: closing phrases = %q, want %q:\n%s", name, got, tc.want, tc.body)
		}
		for _, kept := range []string{"Refs #101", "Refs #102", "Refs owner/repo#103", "Refs #95", "Refs #106"} {
			if !strings.Contains(tc.body, kept) {
				t.Errorf("%s: evidence lost %q:\n%s", name, kept, tc.body)
			}
		}
	}
	if !strings.HasSuffix(content.Body, "## Issues\n\nCloses #95") {
		t.Errorf("--closes reference missing:\n%s", content.Body)
	}
}
