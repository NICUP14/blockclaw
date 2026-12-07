package guard

import (
	"context"
	"log/slog"

	"blockclaw/internal/secrets"
	"blockclaw/internal/store"
)

// SecretRecorder returns what writes each fill of a secret, allowed or
// refused, to the audit log (secrets.Store.SetRecorder): one row per
// placeholder, with the secret's name and kind, where it went and on
// whose behalf. Never the value: a Use does not carry one.
//
// redact scrubs the reason, as every row of the audit log is scrubbed.
func SecretRecorder(audit *store.Audit, redact func(string) string, logger *slog.Logger) func(ctx context.Context, use secrets.Use) {
	if logger == nil {
		logger = slog.Default()
	}
	if redact == nil {
		redact = func(text string) string { return text }
	}
	return func(ctx context.Context, use secrets.Use) {
		if audit == nil {
			return
		}
		origin := OriginFrom(ctx)
		row := store.Call{
			TaskID: origin.TaskID, WorkerID: origin.WorkerID,
			Tool: "secret:" + use.Ref.String(), Effect: store.EffectSecret,
			Verdict: store.VerdictBlock, DecidedBy: use.By, Reason: redact(use.Reason),
			Args: redact(string(use.Kind) + " to " + use.To.String()), OK: use.Allowed,
		}
		if use.Allowed {
			row.Verdict = store.VerdictAllow
		}
		if err := audit.Append(row); err != nil {
			logger.Error("could not write a secret's use to the audit log", "secret", use.Ref.Name, "error", err)
		}
	}
}

// Carried is what an action would carry once its placeholders are filled
// in: the secrets they name, the store that holds them, and where they
// would go.
type Carried struct {
	Store *secrets.Store
	Refs  []secrets.Ref
	To    secrets.Destination
}

// DecideSecrets is the one gate every use of a secret by the agent
// passes, in a tool's arguments or in a message to the owner. Only the
// lead task may carry a secret; each must have the destination among its
// targets; then Decide judges the action, shown which secrets it carries
// and where they would go. A refusal is recorded at once (RecordSecrets).
// An allow is recorded by the caller with RecordSecrets once the
// placeholders are filled in, and the call itself once it ran (Record).
func (g *Guard) DecideSecrets(ctx context.Context, action Action, carried Carried) Verdict {
	verdict := g.decideCarried(ctx, action, carried)
	if !verdict.Allow {
		g.RecordSecrets(ctx, action, carried, verdict)
	}
	return verdict
}

func (g *Guard) decideCarried(ctx context.Context, action Action, carried Carried) Verdict {
	if OriginFrom(ctx).WorkerID != 0 {
		return Verdict{Decider: DeciderRefuse, By: store.DecidedByLead, Reason: "only the lead task may use a secret; a worker never does"}
	}
	for _, ref := range carried.Refs {
		if err := carried.Store.Check(ref, carried.To); err != nil {
			return Verdict{Decider: DeciderRefuse, By: secrets.ByTarget, Reason: err.Error()}
		}
	}
	seen := map[string]bool{}
	for _, ref := range carried.Refs {
		if !seen[ref.Name] {
			seen[ref.Name] = true
			described, _ := carried.Store.Describe(ref.Name)
			action.Secrets = append(action.Secrets, describeSecret(described))
		}
	}
	action.Destination = carried.To.String()
	return g.Decide(ctx, action)
}

// RecordSecrets writes a verdict on an action that carries secrets to the
// audit log: each secret's use, and for a refusal the call too, as every
// refused call is recorded.
func (g *Guard) RecordSecrets(ctx context.Context, action Action, carried Carried, verdict Verdict) {
	for _, ref := range carried.Refs {
		carried.Store.Record(ctx, secrets.Use{Ref: ref, Kind: carried.Store.Kind(ref), To: carried.To,
			Allowed: verdict.Allow, By: verdict.By, Reason: verdict.Reason})
	}
	if !verdict.Allow {
		g.Record(ctx, action, verdict, Outcome{})
	}
}

// describeSecret is what the classifier is shown of a secret: its name,
// kind, targets and the line about it.
func describeSecret(secret secrets.Secret) SecretUse {
	targets := make([]string, len(secret.Targets))
	for i, target := range secret.Targets {
		targets[i] = target.String()
	}
	return SecretUse{Name: secret.Name, Kind: string(secret.Kind), Targets: targets, About: secret.About}
}
