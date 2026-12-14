package pipeline

import (
	"fmt"

	"github.com/kunchenguid/no-mistakes/internal/types"
)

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
	return fmt.Sprintf("auto-fix round %d changed nothing: HEAD is still %s; parking for a decision instead of another automatic round", round, head)
}
