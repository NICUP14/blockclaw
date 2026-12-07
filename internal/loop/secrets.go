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
// Only the lead task may send one, each secret must have the owner's chat
// among its targets, and the guard's classifier must find the use in line
// with what the owner said. It returns the names the message may have
// filled in, or the refusal: blocked, for the owner to be asked, when the
// classifier refused.
func (a *agent) checkMessage(ctx context.Context, text string) (fill []string, refused *contract.Result) {
	e := a.state.engine
	refs := secrets.StandaloneRefs(text)
	if len(refs) == 0 || e.Secrets == nil {
		return nil, nil
	}
	ctx = guard.WithOrigin(ctx, a.origin)
	owner := secrets.Destination{Kind: secrets.TargetOwner}
	var names []string
	seen := map[string]bool{}
	for _, ref := range refs {
		if !seen[ref.Name] {
			seen[ref.Name] = true
			names = append(names, ref.Name)
		}
	}
	args, _ := json.Marshal(map[string]string{"text": text})
	action := guard.Action{Tool: toolReport, Effect: guard.Read, Args: args, Destination: owner.String()}
	record := func(allowed bool, by, reason string) {
		for _, ref := range refs {
			e.Secrets.Record(ctx, secrets.Use{Ref: ref, Kind: e.Secrets.Kind(ref), To: owner, Allowed: allowed, By: by, Reason: reason})
		}
	}
	refuse := func(verdict guard.Verdict) ([]string, *contract.Result) {
		record(false, verdict.By, verdict.Reason)
		result := contract.BlockResult(fmt.Sprintf("I did not send you a message with the secret %s: %s.",
			strings.Join(names, ", "), verdict.Reason), e.Guard.Quote(action), verdict).Describing(toolReport, "")
		return nil, &result
	}

	if a.worker != nil {
		return refuse(guard.Verdict{By: secrets.ByLead, Reason: "only the lead task may use a secret; a worker never does"})
	}
	for _, ref := range refs {
		if err := e.Secrets.Check(ref, owner); err != nil {
			return refuse(guard.Verdict{By: secrets.ByTarget, Reason: err.Error()})
		}
	}
	for _, name := range names {
		described, _ := e.Secrets.Describe(name)
		action.Secrets = append(action.Secrets, guard.DescribeSecret(described))
	}
	verdict := e.Guard.Decide(ctx, action)
	if !verdict.Allow {
		return refuse(verdict)
	}
	record(true, verdict.By, verdict.Reason)
	return names, nil
}
