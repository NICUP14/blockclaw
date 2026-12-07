// How a message to the owner carries a secret.

package loop

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/secrets"
)

// checkMessage checks the secrets a message to the owner would carry: the
// placeholders that stand on their own, the only ones the chat fills in.
// They go through the guard's gate for secrets, to the owner. It returns
// the names the message may have filled in, or the refusal: blocked, for
// the owner to be asked, when the classifier refused.
func (a *agent) checkMessage(ctx context.Context, text string) (fill []string, refused *contract.Result) {
	e := a.state.engine
	refs := secrets.StandaloneRefs(text)
	if len(refs) == 0 || e.Secrets == nil {
		return nil, nil
	}
	ctx = guard.WithOrigin(ctx, a.origin)
	var names []string
	seen := map[string]bool{}
	for _, ref := range refs {
		if !seen[ref.Name] {
			seen[ref.Name] = true
			names = append(names, ref.Name)
		}
	}
	args, _ := json.Marshal(map[string]string{"text": text})
	action := guard.Action{Tool: toolReport, Effect: guard.Read, Args: args}
	carried := guard.Carried{Store: e.Secrets, Refs: refs, To: secrets.Destination{Kind: secrets.TargetOwner}}
	verdict := e.Guard.DecideSecrets(ctx, action, carried)
	if !verdict.Allow {
		result := contract.BlockResult(fmt.Sprintf("I did not send you a message with the secret %s: %s.",
			strings.Join(names, ", "), verdict.Reason), e.Guard.Quote(action), verdict).Describing(toolReport, "")
		return nil, &result
	}
	e.Guard.RecordSecrets(ctx, action, carried, verdict)
	return names, nil
}
