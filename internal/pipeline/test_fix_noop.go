package pipeline

import (
	"fmt"
	"maps"

	"github.com/kunchenguid/no-mistakes/internal/types"
)

// sameActionableFindings reports whether current holds exactly the actionable
// findings an automatic fix round was dispatched against: the selected findings
// plus the ones deferred from that selection. It compares a multiset of
// finding identities (SameFinding), so the order findings are reported in, the
// IDs a round renumbers, and an action a round restates never count as a
// change, while any changed, added, or removed finding does - even when the
// count stays the same. An unreadable payload is never "the same", so a parse
// failure cannot stop the automatic loop on a guess.
func sameActionableFindings(selected, deferred, current string) bool {
	before, ok := actionableFindingIdentities(selected, deferred)
	if !ok || len(before) == 0 {
		return false
	}
	after, ok := actionableFindingIdentities(current)
	if !ok {
		return false
	}
	return maps.Equal(before, after)
}

func actionableFindingIdentities(raws ...string) (map[types.Finding]int, bool) {
	identities := map[types.Finding]int{}
	for _, raw := range raws {
		if raw == "" {
			continue
		}
		findings, err := types.ParseFindingsJSON(raw)
		if err != nil {
			return nil, false
		}
		for _, item := range findings.Items {
			if item.ActionOrDefault() == types.ActionNoOp {
				continue
			}
			identities[findingKey(item)]++
		}
	}
	return identities, true
}

// askUserFindingsJSON hands the automatic fix loop's findings to a human: every
// auto-fix finding becomes ask-user, so the gate parks with the same findings
// and only an explicit response - including a manual fix - acts on them.
func askUserFindingsJSON(raw string) (string, error) {
	findings, err := types.ParseFindingsJSON(raw)
	if err != nil {
		return "", err
	}
	for i := range findings.Items {
		if findings.Items[i].ActionOrDefault() == types.ActionAutoFix {
			findings.Items[i].Action = types.ActionAskUser
		}
	}
	return types.MarshalFindingsJSON(findings)
}

func testFixNoOpMessage(round int, head string) string {
	return fmt.Sprintf("auto-fix round %d changed nothing: HEAD is still %s and the findings are unchanged; parking for a decision instead of another automatic round", round, head)
}
