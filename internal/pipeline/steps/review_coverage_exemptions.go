package steps

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kunchenguid/no-mistakes/internal/git"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

// maxCoverageExemptionPromptLines bounds the moved/deleted listing in the
// review prompt: the exemption exists because a 1,120-file git-mv turned into
// tens of millions of review input tokens, so the listing that replaces those
// reads must not itself scale without limit.
const maxCoverageExemptionPromptLines = 200

// coverageExemption is a changed path whose head content needs no per-file
// read to be reviewed: a path absent at head (deleted outright, or the source
// side of a rename) or the destination of a pure rename (identical content and
// mode). The reviewer still sees these in the branch diff; they only leave the
// reviewed_paths checklist.
type coverageExemption struct {
	Path string
	// Partner is the other side of a rename (the source for a destination,
	// the destination for a source); empty for an outright deletion.
	Partner string
	// Deleted is true when Path does not exist at head.
	Deleted bool
}

// reviewCoverageExemptions lists the coverage exemptions in the same diff the
// changed-file set comes from. diffRange is the revision argument(s) the
// caller passes to `git diff` (a base..head range, or a base commit when the
// fixer's worktree is under review). Rename detection is explicit (-M) so the
// result does not depend on the user's diff.renames setting; exact renames are
// found before git's rename limit applies, so a huge pure move still pairs up.
func reviewCoverageExemptions(ctx context.Context, dir string, diffRange ...string) ([]coverageExemption, error) {
	args := append([]string{"diff", "--raw", "-z", "-M", "--no-abbrev", "--diff-filter=DR"}, diffRange...)
	out, err := git.RunRaw(ctx, dir, args...)
	if err != nil {
		return nil, err
	}
	return parseCoverageExemptions(ctx, dir, string(out))
}

// parseCoverageExemptions reads `git diff --raw -z` records:
// ":<old mode> <new mode> <old sha> <new sha> <status>\0<path>\0[<path>\0]".
func parseCoverageExemptions(ctx context.Context, dir, raw string) ([]coverageExemption, error) {
	fields := strings.Split(raw, "\x00")
	if n := len(fields); n > 0 && fields[n-1] == "" {
		fields = fields[:n-1]
	}
	var out []coverageExemption
	for i := 0; i < len(fields); {
		header := strings.Fields(strings.TrimPrefix(fields[i], ":"))
		if len(header) != 5 {
			return nil, fmt.Errorf("unexpected raw diff record %q", fields[i])
		}
		oldMode, newMode, status := header[0], header[1], header[4]
		switch {
		case status == "D":
			if i+1 >= len(fields) {
				return nil, fmt.Errorf("raw diff deletion without a path")
			}
			out = append(out, coverageExemption{Path: fields[i+1], Deleted: true})
			i += 2
		case strings.HasPrefix(status, "R"):
			if i+2 >= len(fields) {
				return nil, fmt.Errorf("raw diff rename without both paths")
			}
			from, to := fields[i+1], fields[i+2]
			out = append(out, coverageExemption{Path: from, Partner: to, Deleted: true})
			if status == "R100" && oldMode == newMode {
				oldBlob, newBlob := header[2], header[3]
				if strings.Trim(newBlob, "0") == "" {
					var hashErr error
					if newMode == "120000" {
						var target string
						target, hashErr = os.Readlink(filepath.Join(dir, to))
						if hashErr == nil {
							newBlob, hashErr = git.RunWithInput(ctx, dir, target, "hash-object", "--stdin")
						}
					} else {
						newBlob, hashErr = git.Run(ctx, dir, "hash-object", "--", to)
					}
					if hashErr != nil {
						newBlob = ""
					}
				}
				if oldBlob == newBlob {
					out = append(out, coverageExemption{Path: to, Partner: from})
				}
			}
			i += 3
		default:
			return nil, fmt.Errorf("unexpected raw diff status %q", status)
		}
	}
	return out, nil
}

// reviewCoverageExemptionSection lists, in the review prompt, the changed
// files the pipeline dropped from the reviewed_paths checklist. Empty when
// nothing was dropped, so an ordinary review's prompt is unchanged.
func reviewCoverageExemptionSection(dropped []coverageExemption) string {
	if len(dropped) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\nMoved or deleted files outside that checklist (the pipeline does not require them in reviewed_paths; they are still part of the branch diff, so judge their effect, such as references the move or deletion leaves dangling, wherever it shows up):\n")
	for i, e := range dropped {
		if i == maxCoverageExemptionPromptLines {
			fmt.Fprintf(&b, "- ... and %d more (list them with `git diff --name-status -M` over the review scope)\n", len(dropped)-i)
			break
		}
		switch {
		case !e.Deleted:
			fmt.Fprintf(&b, "- %s (pure rename of %s: identical content and mode)\n", coveragePathLine(e.Path), coveragePathLine(e.Partner))
		case e.Partner != "":
			fmt.Fprintf(&b, "- %s (renamed to %s)\n", coveragePathLine(e.Path), coveragePathLine(e.Partner))
		default:
			fmt.Fprintf(&b, "- %s (deleted)\n", coveragePathLine(e.Path))
		}
	}
	return b.String()
}

// withoutExemptedReviewedPaths removes exempted paths from a turn's
// self-reported coverage. The coverage check fails on any entry outside the
// checklist, and a reviewer that honestly lists a moved file it did read would
// otherwise park a clean round that no completion turn can cure.
func withoutExemptedReviewedPaths(reviewed []string, exempted []coverageExemption) []string {
	if len(exempted) == 0 || len(reviewed) == 0 {
		return reviewed
	}
	skip := make(map[string]bool, len(exempted))
	for _, e := range exempted {
		skip[normalizeReviewedPath(e.Path)] = true
	}
	kept := make([]string, 0, len(reviewed))
	for _, p := range reviewed {
		if n := normalizeReviewedPath(p); n == "" || !skip[n] {
			kept = append(kept, p)
		}
	}
	return kept
}

// withoutAnchoredExemptions keeps on the checklist every path a finding this
// round must verify is anchored to (the fix round's selection, or an answer
// round's carried set). Such a finding leaves the outstanding set only on a
// coverage record naming its file, so exempting that file - typically one the
// fixer deleted to remove an unrequired component - would strand it at the
// gate. A rename pair stays together, as for path instructions.
func withoutAnchoredExemptions(exemptions []coverageExemption, findingsJSON ...string) []coverageExemption {
	anchored := make(map[string]bool)
	for _, raw := range findingsJSON {
		if raw == "" {
			continue
		}
		parsed, err := types.ParseFindingsJSON(raw)
		if err != nil {
			continue
		}
		for _, item := range parsed.Items {
			if n := normalizeReviewedPath(item.File); n != "" {
				anchored[n] = true
			}
		}
	}
	if len(anchored) == 0 {
		return exemptions
	}
	kept := exemptions[:0:0]
	for _, e := range exemptions {
		if anchored[normalizeReviewedPath(e.Path)] || (e.Partner != "" && anchored[normalizeReviewedPath(e.Partner)]) {
			continue
		}
		kept = append(kept, e)
	}
	return kept
}
