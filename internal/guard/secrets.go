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

// DescribeSecret is what the classifier is shown of a secret: its name,
// kind, targets and the line about it.
func DescribeSecret(secret secrets.Secret) SecretUse {
	targets := make([]string, len(secret.Targets))
	for i, target := range secret.Targets {
		targets[i] = target.String()
	}
	return SecretUse{Name: secret.Name, Kind: string(secret.Kind), Targets: targets, About: secret.About}
}
