// Package skill holds the canonical content of the no-mistakes agent skill.
//
// It is the single source of truth for the skill's identity (name and
// trigger description) and its SKILL.md body. The genskill tool renders
// Markdown() to the public skills/no-mistakes/SKILL.md (verified fresh in
// CI), and the init command installs the same rendering into the user-level
// agent skill directories under the user's home.
// The CLI's axi home view reuses Description so the two never drift.
package skill

import (
	"strings"

	"github.com/kunchenguid/no-mistakes/internal/gateguidance"
	"github.com/kunchenguid/no-mistakes/internal/testguidance"
)

// Name is the skill directory name and frontmatter name. It must match the
// installed directory so the agent exposes it as the /no-mistakes command.
const Name = "no-mistakes"

// Description is the trigger-shaped frontmatter description: what the skill
// does and when to use it. It is the single most important field for the
// agent's decision to load the skill, so it leads with outcomes and keywords.
const Description = "Validate your code changes through the no-mistakes pipeline - automated code review, tests, lint, docs, push, PR, and CI - before they reach the configured push target. Use when the user asks to run no-mistakes, gate or ship or validate their changes, push safely, asks you to do a task and then validate it, or invokes /no-mistakes."

// Markdown returns the complete SKILL.md document (YAML frontmatter plus body).
// The output is deterministic so it can be regenerated and diff-checked. It is
// the single rendering: the canonical public skill (surfaced by discovery
// tools, e.g. `npx skills add kunchenguid/no-mistakes`) and the copy init
// installs at user level are identical. Older versions vendored a variant with
// `metadata.internal: true` into each target repo to keep the vendored copy
// out of repo skill listings; the user-level install is a genuine user
// installation that should stay discoverable, so no internal marker exists
// anymore.
func Markdown() string {
	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString("name: " + Name + "\n")
	b.WriteString("description: " + Description + "\n")
	b.WriteString("user-invocable: true\n")
	b.WriteString("---\n")
	b.WriteString(body)
	return b.String()
}

// body is the Markdown instructions an agent reads when the skill activates.
// Keep it focused: the operating loop, the command vocabulary, and how to read
// the TOON output. Do not embed live state here - the skill is static.
const body = `
# no-mistakes

` + "`no-mistakes`" + ` is a local gate that validates your code changes through a pipeline
(intent, rebase, review, test, document, lint, push, PR, CI) before they reach
the configured push target. You drive it through the ` + "`no-mistakes axi`" + ` command family, which prints
machine-readable [TOON](https://toonformat.dev) to stdout and progress to stderr.

` + gateguidance.SkillBoundary + `

When the user invokes ` + "`/no-mistakes`" + `, report the outcome at the end. If the user
asks for something specific, translate that request into the matching ` + "`axi run`" + `
flags yourself - for example, "skip the lint step" becomes ` + "`--skip=lint`" + `. Run
` + "`no-mistakes axi run --help`" + ` to see the available flags.

## Two ways to invoke

` + "`/no-mistakes`" + ` works in two modes, depending on whether the user hands you a
task along with the command:

- **Validate-only** - bare ` + "`/no-mistakes`" + ` (optionally with flag-style requests
  like "skip the lint step"). The user's code changes are already committed;
  validate them and report the outcome.
- **Task-first** - ` + "`/no-mistakes <task>`" + `, e.g.
  ` + "`/no-mistakes add a --json flag to the status command`" + `. First carry out the
  task yourself, then validate the result through the pipeline:
  1. **Check scope.** Inspect ` + "`git status`" + ` before you change or commit anything.
     Preserve unrelated pre-existing uncommitted changes, and when you commit,
     commit only the changes that belong to the user's task.
  2. **Do the work.** Make the changes the task describes, then **commit them on
     a feature branch**. If the user is on the repository's default branch,
     create a feature branch first - the gate validates committed history on a
     non-default branch, so the work must land there before you run.
  3. **Then validate**, passing the user's task as explicit intent. The task
     text is exactly what the user set out to accomplish, in their own words, so
     it *is* the intent - preserve requirements stated directly by the user,
     including constraints, exclusions, acceptance criteria, and later decisions;
     do not condense them into a diff summary or drop them while adding
     implementation context. Enrich it with the decisions and tradeoffs you
     made while doing the work (see
     [Intent is required](#intent-is-required)).

` + testguidance.Rule + `

Everything below - preconditions, intent, the validate-and-decide loop - applies
the same way once the work is committed on a feature branch.

## Before you start

- The work you want validated must be **committed** on a branch. The gate
  validates committed history, not your uncommitted working tree.
- You must be on a **feature branch**, not the repository's default branch.
- The repository must already be initialized with ` + "`no-mistakes init`" + `.
- The daemon must have a runnable configured pipeline agent: a supported native
  agent binary, the ` + "`agent: cursor`" + ` or ` + "`agent: devin`" + ` ACP alias, or an explicit
  ` + "`acp:<target>`" + ` through ` + "`acpx`" + `. You are the AXI driver, not an
  implicit pipeline-agent backend. If none is available, the run fails
  before its first step; ` + "`no-mistakes doctor`" + ` reports the configuration problem.

If any of these is not met, ` + "`axi run`" + ` returns an ` + "`error:`" + ` with the exact command
to fix it - read it and act on it (commit your work, or create a branch). If the
repository is not initialized, run ` + "`no-mistakes init`" + ` first; if the ` + "`no-mistakes`" + `
command itself is missing or misbehaving, ` + "`no-mistakes doctor`" + ` reports what is
wrong.
Before starting, run ` + "`no-mistakes axi`" + ` (home view).
If it shows an active run on your current branch, inspect it with ` + "`no-mistakes axi status`" + `.
If it is parked at a gate, drive it with ` + "`no-mistakes axi respond`" + `.
Reattach an in-flight run by re-running ` + "`no-mistakes axi run`" + ` when it still matches your current ` + "`HEAD`" + ` - either as the submitted head or as the current pipeline head.
Only ` + "`no-mistakes axi abort`" + ` it when you mean to discard that run before starting over; aborting is a between-runs action, never a way to take over or bypass a gate while a run is still going (see [Validate and decide](#validate-and-decide)).
If it shows an active run on another branch, leave that run alone and start validation for your current branch with ` + "`no-mistakes axi run --intent \"...\"`" + `.

## Intent is required

When you start a new run you must supply explicit intent through exactly one of
` + "`--intent TEXT`" + `, ` + "`--intent-file PATH`" + `, or ` + "`--intent -`" + ` (stdin until EOF):
**what the user set out to
accomplish** - the goal or request behind this work, in their terms. This is not
a description of the diff or the files you changed; it is the objective the
change is meant to achieve. You know it from the conversation, so pass it
directly - no-mistakes uses the supplied intent instead of inferring it from local
agent transcripts. Empty or whitespace-only input is rejected, never inferred.
For input handling, whitespace preservation, and reattachment semantics, see the
[CLI intent input reference](https://kunchenguid.github.io/no-mistakes/reference/cli/#intent-input).

Err on the side of completeness, not brevity. The review step uses explicit intent
to tell a deliberate decision apart from a mistake, so a thin one-line summary
makes it flag things the user already chose. Capture the nuance: the user's
goal, the specific decisions and tradeoffs they made along the way, any
constraints or approaches they ruled in or out, and anything they explicitly
asked for that might otherwise look surprising in the diff. A few sentences to a
short paragraph is normal - write down what you learned from the conversation
that a reviewer reading only the diff would not know.

## Validate and decide

Run the pipeline and decide on its findings as they come up:

1. Start the run. It blocks until the first decision point or the end:
   ` + "```sh" + `
   no-mistakes axi run --intent "<what the user set out to accomplish>"
   ` + "```" + `
   ` + "`axi run`" + ` and every ` + "`axi respond`" + ` block synchronously - the review, test,
   and CI steps can each take **several minutes**, so a single call may not
   return for a while. That is normal; do not cancel or re-issue the command
   because it seems slow. Both commands default to ` + "`--wait 8m`" + ` so a harness
   with a 10-minute tool cap gets a structured return instead of an unbounded
   hang. If the command returns because that wait elapsed, it is not a failed
   run and does not mean the daemon is dead: re-run ` + "`no-mistakes axi run`" + ` to reattach,
   also after an ` + "`axi respond`" + ` whose wait elapsed.
   Keep the blocking ` + "`no-mistakes axi run`" + ` / ` + "`no-mistakes axi respond`" + ` call
   open, or background that same call if your harness needs to, and collect its
   return. When backgrounding, pass a long ` + "`--wait`" + `, for example ` + "`--wait 6h`" + `:
   a backgrounded task notifies its harness when it exits, so a short hold
   causes repeated wake-ups. Do not poll progress with separate ` + "`no-mistakes axi status`" + ` calls
   or sleep loops. Use ` + "`axi status`" + ` to inspect a run after a wait expiry,
   a refusal, or during recovery, not as a progress-polling loop.
   A slow live daemon is retried after a health probe rather than treated as
   I/O failure. A long-running call is working, not stalled, but the run
   **never advances past a gate on its own**. Read every
   return; on a ` + "`gate:`" + `, respond; loop until an ` + "`outcome:`" + `. Never idle-wait
   for the run to move forward by itself.
2. If the output contains a ` + "`gate:`" + ` object, the pipeline is waiting on you.
   Read its ` + "`findings`" + ` table. Each finding has an ` + "`id`" + `, ` + "`severity`" + `,
   ` + "`file`" + `, ` + "`description`" + `, and an ` + "`action`" + ` that tells you how the
   pipeline classified it:
   - ` + "`auto-fix`" + ` - mechanical and low-risk; you can authorize the fix on
     your own judgment by responding with ` + "`--action fix`" + `.
   - ` + "`no-op`" + ` - informational only; nothing to do.
   - ` + "`ask-user`" + ` - the finding challenges the user's deliberate intent or
     touches product behavior. This is a call only the user can make - see
     [Escalate ` + "`ask-user`" + ` findings](#escalate-ask-user-findings) below.

   **Review auto-fix is disabled by default** (` + "`auto_fix.review: 0`" + `; a repo
   or global ` + "`auto_fix.review > 0`" + ` override re-enables it), so blocking and
   ask-user review findings park for your decision rather than being silently
   self-fixed. (Other steps such as test and lint may auto-fix within the
   pipeline and re-run before they ever gate.)

   Choose one response:
   ` + "```sh" + `
   # accept the step as-is and continue
   no-mistakes axi respond --action approve

   # have the pipeline fix specific findings, then continue
   no-mistakes axi respond --action fix --findings <id1,id2> --instructions "<optional guidance>"

   # fix some findings and explicitly decline the rest
   no-mistakes axi respond --action fix --findings <id1,id2> --ignore <id3>

   # skip this step
   no-mistakes axi respond --action skip

   # continue static review when coverage is incomplete and findings are empty
   no-mistakes axi respond --step review --action complete-coverage

   # reject this gate (only when the user has decided it must fail)
   no-mistakes axi respond --action abort --reason "<why the gate is rejected>"
   ` + "`complete-coverage`" + ` runs a fresh reviewer over only the missing paths; it never
   approves incomplete coverage, fixes code, or answers a question.
   It refuses outstanding findings, finding overrides, and ` + "`--yes`" + `.
   With ` + "`--action fix`" + `, declines are explicit: every finding the gate shows
   must be listed in ` + "`--findings`" + ` or ` + "`--ignore`" + `, and a response that
   leaves one out is refused with the missing ids named while the gate stays
   parked. A finding an earlier round of this step already decided may be
   omitted to keep that decision - omitting it does **not** decline it - and a
   finding that round chose to fix cannot be declined by a later response at
   all: reverting an applied fix is out of scope for a gate response, so list
   it in ` + "`--findings`" + ` to fix it again or leave it out to keep it. Every
   successful ` + "`fix`" + ` response echoes what it recorded in a ` + "`recorded:`" + ` object
   (` + "`fixed`" + `, ` + "`ignored`" + `, ` + "`kept`" + `), so read it to confirm the decision
   you actually made.
   While a run is active, never fix findings by editing the code yourself -
   the pipeline owns both the findings and the fixes. Your job at a gate is to
   decide and respond; ` + "`--action fix`" + ` has the pipeline apply the fix and
   re-review the result. For the same reason, while a run is active do **not**
   ` + "`abort`" + ` or ` + "`rerun`" + ` to go fix a finding yourself - even a real bug in
   your own code - because that discards the pipeline's in-flight work and
   forces a full re-validation. ` + "`abort`" + ` and ` + "`rerun`" + ` are for *between*
   runs (after a ` + "`failed`" + ` or ` + "`cancelled`" + ` outcome), never to circumvent a
   gate.

    Each ` + "`respond`" + ` blocks until the next ` + "`gate:`" + `, ` + "`checks-passed`" + ` decision point, or final outcome, subject to the same default ` + "`--wait 8m`" + ` hold.

    A review gate whose findings are ` + "`question-<id>`" + ` rows is waiting on answers to its reviewer's questions, not on a verdict: answer each with ` + "`no-mistakes axi answer --question <id> --answer \"<one of its options>\"`" + ` instead of approving or fixing. The answer that closes the last open question blocks exactly like ` + "`respond`" + ` and returns the next ` + "`gate:`" + ` or outcome; any other answer returns at once.

    Extra flags on ` + "`respond`" + `:
    - ` + "`--wait`" + ` bounds the hold (default 8m).
    - ` + "`--reason \"the operator's explanation\"`" + ` records an explicitly authorized Test exception with ` + "`--step test --action approve`" + `.
      It records a reason only; it does not grant authority to approve ` + "`ask-user`" + ` findings.
      Without a reason, Test approval remains effective; an approval past a failing command, ` + "`no-go`" + `, or ` + "`inconclusive`" + ` verdict is reported as an exception with no operator reason supplied.
    - ` + "`--action abort --reason \"<why>\"`" + ` records the user's decision that the parked gate fails. The reason is required.
      The round is recorded as declined, no fix round starts, nothing is approved, pushed or merged, and the run ends ` + "`failed`" + ` with the reason in the step and run errors. Saved commits, findings and evidence stay available, but the run's worktree is removed, so uncommitted edits in it are lost.
      Follow the output's ` + "`branch_sync.next_action`" + ` to get the branch back. It is the user's call, never yours: do not send it to get past a finding, and it is not ` + "`axi abort`" + `, which cancels the run instead.
    - Prefer ` + "`--instructions-file PATH`" + ` and ` + "`--add-finding-file PATH`" + ` for text containing backticks, quotes, or newlines. Write the exact text to a file and pass its path, without shell substitution. Alternatively ` + "`--instructions -`" + ` or ` + "`--add-finding -`" + ` reads stdin until EOF, cancellation, or ` + "`--wait`" + ` expiry (only one stdin input per response). Each file flag is exclusive with its inline flag; empty or whitespace-only file/stdin input is rejected.
    - ` + "`--add-finding '<json>'`" + ` (with ` + "`--action fix`" + `) folds a finding you
      spotted yourself - one the pipeline did not surface - into the fix round,
      as a JSON finding object. Use it for a problem you noticed that is not in
      the gate's own ` + "`findings`" + ` table.
    - ` + "`--ignore <id1,id2>`" + ` (with ` + "`--action fix`" + `) declines the named findings, under the decline rules above.
    - ` + "`--step <name>`" + ` responds to a specific step instead of the one currently
      awaiting approval. You rarely need this; omit it to answer the active gate.
3. Repeat step 2 until the output has an ` + "`outcome:`" + ` instead of a ` + "`gate:`" + `. The
   outcomes are:
   - ` + "`checks-passed`" + ` - the change is validated and CI is green (or the
     trusted default-branch config declares ` + "`no_ci: true`" + ` and no checks are
     registered - the help line names that declaration when it applies), but
     the PR is not merged yet. **You are done driving the pipeline.** Do not
     wait for the merge: tell the user the PR is ready and ask them to review
     and merge it (the PR link is in the ` + "`help`" + ` line). A generic empty forge
     check list without that declaration is not ready. no-mistakes keeps
     monitoring the PR in the background while the monitor is active; use
     ` + "`no-mistakes axi handoff`" + ` to end green monitoring after handing
     the open PR to human reviewers, or let the configured idle timeout elapse.
     Under the opt-in ` + "`ci.release_after_checks_pass`" + ` the run instead finishes at
     the verdict: ` + "`run.status`" + ` is ` + "`checks_passed`" + `, the run released its worktree,
     and nothing is left watching the PR.
     An update it needs later is a fresh ` + "`no-mistakes axi run`" + ` on the updated head;
     this run will not rebase or re-push it.
   - ` + "`passed`" + ` - the pipeline completed under the requested steps, including any
     explicit per-run skips. This alone is not evidence that a PR was merged.
   - ` + "`passed-with-override`" + ` - the pipeline completed with an explicitly approved Test exception or CI failure.
     Report the exception, not a clean pass.
     Test evidence is in ` + "`run.test_override_reason`" + `, including when CI readiness returns ` + "`checks-passed`" + `; do not omit it from the summary.
   - ` + "`passed-with-skips`" + ` - publication or CI verification automatically skipped.
     Report the missing evidence and its cause from ` + "`run.automatic_skips`" + `,
     bound to the full ` + "`run.head_sha`" + `. This is neither CI readiness nor a
     failing code verdict.
   - ` + "`failed`" + ` or ` + "`cancelled`" + ` - they did not; read the output and address it.
     Follow the custody guidance below before fixing whatever the output
     points at (a failing test, a lint error, a finding you skipped). Commit the
     fix on the same feature branch, then submit it with
     ` + "`no-mistakes axi run --intent \"...\"`" + `. A fresh run or ` + "`rerun`" + ` is a
     *between-runs* action, correct only after a terminal outcome like this -
     never mid-run to circumvent a gate. Do not leave the user at a ` + "`failed`" + `
     outcome without either retrying or explaining what blocks it.

` + "`no-mistakes rerun`" + ` validates the gate head, or a terminal run's preserved head
while custody is outstanding. If your clean ` + "`HEAD`" + ` differs from it, rerun refuses
and reports both SHAs; inspect ` + "`no-mistakes axi status`" + ` and follow the custody
guidance below.

When a ` + "`failed`" + ` outcome came from the agent invocation itself (provider error,
quota limit, transport failure, agent exit) in Test or earlier, and the run never
pushed, ` + "`no-mistakes axi retry --run <id>`" + ` continues from the failed step instead
of repeating the run. First adopt the preserved head with the reported
` + "`no-mistakes axi sync --recover`" + `. Retry refuses without changing anything when
continuing is not provably safe and names why; then use ` + "`rerun`" + ` or address the
failure. Like ` + "`respond`" + `, it blocks until the next ` + "`gate:`" + ` or outcome. A run that
pushed and then failed in PR or CI can be retried the same way (PR and CI only) if
the remote branch still has exactly the run's pushed head.

Before any post-pipeline local commit or fresh run, read the ` + "`branch_sync`" + ` object
returned by AXI home, status, or a drive result. When it has a ` + "`next_action`" + `, run its
exact ` + "`next_action.command`" + ` - do not reconstruct it, and never substitute plain
` + "`--recover`" + ` or ` + "`rerun`" + ` for a reported ` + "`--keep-local`" + ` action. ` + "`continue_active_run`" + `
means the pipeline still owns the branch: keep driving that run and make no local
commits. A ` + "`user_owned`" + ` state means the branch and head are yours; no sync is needed.
If synchronization is blocked, act on the structured state instead of improvising
reset, stash, merge, rebase, force, or branch replacement; a recovery that cannot prove
your local work is preserved refuses and leaves that decision to you. After
synchronization, commit the follow-up on top and re-run
` + "`no-mistakes axi run --intent \"...\"`" + ` with the original user intent, so every prior
gate-fix commit stays on the branch.

After ` + "`checks-passed`" + ` the CI monitor keeps watching the PR by default (unless
` + "`ci.release_after_checks_pass`" + ` is set). Never poll or re-run waiting for the merge,
and never treat "no CI checks reported" alone as green. If the PR later conflicts
with its base, the monitor rebases, revalidates from Review, and re-pushes on its
own - never hand-rebase. A PR that is merely behind its base needs nothing unless
the repository opts into ` + "`ci.rebase_behind`" + `. Only when the monitor is no longer
running (PR closed; run aborted, superseded, handed off, idle-timed-out, or out of
auto-fix attempts) recover with ` + "`no-mistakes rerun`" + `. Do not use ` + "`axi run`" + ` to refresh
a still-monitored PR: it reattaches without rebasing.

On a successful outcome (` + "`checks-passed`" + `, ` + "`passed`" + `, or ` + "`handed-off`" + `), close the loop with the
user: summarize what happened during the pipeline in a concise, easily readable
format - what was validated and what was found. If the output includes a
` + "`fixes`" + ` table, the pipeline fixed findings your original change missed:
acknowledge those misses and explicitly list each fix so the user can easily
review them.

## Escalate ` + "`ask-user`" + ` findings

You may decide ` + "`auto-fix`" + ` and ` + "`no-op`" + ` findings yourself. An ` + "`ask-user`" + ` finding is the
user's decision, because it challenges their intent or changes product behavior: do not
approve, fix, or skip it yourself. Show them each one's ` + "`id`" + `, ` + "`file`" + `, and ` + "`description`" + `
verbatim, ask how to proceed, and send their decision as ` + "`--action fix --instructions`" + `,
` + "`--action approve`" + `, or ` + "`--action skip`" + `. This holds unless the user's standing instructions delegate
those decisions to you; then decide each one (fix, skip, or approve), record the reason
in ` + "`--instructions`" + `, and report each decision.

Pass ` + "`--yes`" + ` only when the user asked you to drive the whole run without checking back;
it selects every actionable finding for one fix round, accepts the fix review, and
approves ` + "`no-op`" + `-only gates. It stands aside, leaving the gate for a human response, at:

- ` + "`protected-path-refusal`" + ` - relay its path and rule; approval is rejected; once the
  operator resolves the edit, ` + "`--action fix`" + ` retries the step. The
  [protected-path reference](https://kunchenguid.github.io/no-mistakes/reference/repo-config/#protected_paths)
  owns the staging guard's scope.
- open ` + "`question-<id>`" + ` rows, or an unreadable question history - settled by ` + "`axi answer`" + `.
- ` + "`test-agent-unvalidated-work`" + ` - approval is rejected; do not skip Test (that publishes
  unvalidated work); the operator chooses ` + "`--action fix`" + ` or ` + "`no-mistakes axi abort`" + `.

## Inspecting state

` + "```sh" + `
no-mistakes axi               # home view: current branch, active runs, next steps
no-mistakes axi status        # full detail plus cached branch_sync when relevant
no-mistakes axi sync --check  # freshly verify an offered synchronization plan
no-mistakes axi sync          # apply only an offered guarded synchronization
no-mistakes axi sync --recover  # return custody after a terminal run left unpublished pipeline commits
no-mistakes axi sync --adopt-published  # adopt an exactly published rebased head into its stale gate lane
no-mistakes axi logs --step <name> --full   # one step's recorded findings, complete summary, and full log
no-mistakes axi handoff       # end green CI monitoring for human review (handed_off, PR stays open)
no-mistakes axi abort         # cancel the current-branch active run
no-mistakes axi abort --run <id>   # cancel a specific run by id (works outside its worktree)
no-mistakes axi respond --run <id> --action approve   # answer a specific run's parked gate by id (works outside its worktree)
` + "```" + `

## Reading the output

- Output is TOON: ` + "`key: value`" + ` pairs, ` + "`name[N]{cols}:`" + ` tables, and ` + "`help[N]:`" + ` hints.
- ` + "`axi status`" + ` is scoped to your current branch when ` + "`--run`" + ` is omitted: with a known current branch, an implicitly resolved ` + "`run:`" + ` is this branch's. A run under ` + "`other_branch_run:`" + ` is one you named with ` + "`--run <id>`" + ` that belongs to another branch - never read its status or outcome as your own work. An explicit ` + "`--run <id>`" + ` rendered under ` + "`run:`" + ` while the current branch is unknown (detached ` + "`HEAD`" + ` or a branch-lookup failure) encodes no branch relationship. In a successful status response, no run object at all means this branch has no run yet, whatever the recent-runs table lists; an ` + "`error:`" + ` response proves nothing about run ownership, so act on the error instead of concluding the branch is idle.
- A non-terminal run object may include ` + "`awaiting_agent: parked <duration>`" + ` immediately after ` + "`status`" + `; that means the run is parked at a gate. Only an implicitly resolved current-branch gate offers bare ` + "`axi respond`" + `; an explicit ` + "`--run <id>`" + ` status is inspection-only even when its branch matches, because the branch may have a newer active run, and names ` + "`axi respond --run <id>`" + ` as its response command. Follow the response's ` + "`help`" + `.
- A run object with a ` + "`running`" + ` or ` + "`fixing`" + ` step may include an ` + "`active_steps`" + ` table (` + "`active_for`" + ` for the step, ` + "`round_active_for`" + ` for the current round). A ` + "`last_activity`" + ` prefixed ` + "`quiet`" + ` is a liveness clue, not permission to cancel, rerun, or edit the worktree yourself.
- The ` + "`help`" + ` list at the bottom of most responses tells you the next commands to run.
- With ` + "`--branch <name>`" + `, ` + "`axi status`" + ` drops that current-branch scope and reads the exact named branch's newest-run publication snapshot and complete run inventory, read-only.
- Errors are printed as ` + "`error: ...`" + ` on stdout with a ` + "`help`" + ` list; act on the suggestion.
- Exit codes: ` + "`0`" + ` success, no-op, or normal decision gates, ` + "`1`" + ` failed or cancelled final outcomes, ` + "`2`" + ` bad usage.

A ` + "`gate:`" + ` waiting on you looks roughly like this - a ` + "`gate:`" + ` line naming the step, optional step-specific fields such as ` + "`note`" + `, a ` + "`findings[N]{...}:`" + ` table with one row per finding, and a ` + "`help[N]:`" + ` list of next commands:

` + "```" + `
gate: review
note: Review auto-fix is disabled by default (auto_fix.review: 0; a repo or global auto_fix.review > 0 override re-enables it), so blocking and ask-user review findings park for your decision rather than being silently self-fixed.
findings[2]{id,severity,file,line,action,description}:
  r1,warning,internal/pipeline/executor.go,,auto-fix,Error from os.Remove is ignored
  r2,error,cmd/no-mistakes/main.go,,ask-user,New --force flag bypasses the confirm prompt
help[6]:
  Run ` + "`no-mistakes axi respond --action approve`" + ` to accept this step and continue
  Run ` + "`no-mistakes axi respond --action fix --findings <ids> [--ignore <ids>]`" + ` to have the pipeline fix the selected findings (do not edit files yourself); list every finding below in ` + "`--findings`" + ` or ` + "`--ignore`" + `, unless an earlier round of this step already decided it, and a finding that round chose to fix cannot be declined by a later response
  Run ` + "`no-mistakes axi respond --action skip`" + ` to skip this step
  Run ` + "`no-mistakes axi logs --step review --full`" + ` to read the complete step summary and log
  A long-running call is working, not stalled - background it if your harness needs to, but the run never advances past a gate on its own. Read every return; on a ` + "`gate:`" + `, respond; loop until an ` + "`outcome:`" + `.
  Commit post-pipeline follow-up work on top of the existing branch so every pipeline fix commit remains present. Never abort-and-restart, reset, or replace the branch in a way that drops prior gate-fix commits.
` + "```" + `

Read the ` + "`action`" + ` column per row: decide ` + "`r1`" + ` (auto-fix) on your own
judgment - ` + "`respond --action fix --findings r1`" + ` hands it to the pipeline to
fix - but stop and escalate ` + "`r2`" + ` (ask-user) to the user before responding. A
final state
instead shows ` + "`outcome: <checks-passed|passed|passed-with-override|passed-with-skips|handed-off|failed|cancelled>`" + ` with no
` + "`findings`" + ` table. Field names and exact columns can vary by step and version,
so read the actual ` + "`findings`" + ` header rather than assuming this layout.
`
