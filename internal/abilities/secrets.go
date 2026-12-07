// How a tool call carries a secret: the placeholders in its arguments are
// filled in for the lead task alone, where the secrets' targets allow and
// the guard's classifier agrees.

package abilities

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"blockclaw/internal/config"
	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/secrets"
)

// carrying is a call that carries secrets, while it is being made.
type carrying struct {
	refs []secrets.Ref
	dest secrets.Destination
}

// prepareSecrets checks a call that carries secrets before the guard
// judges it: the lead task alone, and each secret's targets. It fills in
// what the guard's classifier is shown. A non-nil result is the refusal.
func (s *Service) prepareSecrets(ctx context.Context, action *guard.Action, refs []secrets.Ref) (*carrying, *contract.Result) {
	c := &carrying{refs: refs, dest: secrets.Destination{Kind: secrets.TargetTool, Name: action.Tool}}
	if guard.OriginFrom(ctx).WorkerID != 0 {
		return nil, s.refuseSecrets(ctx, c, *action, guard.Verdict{By: secrets.ByLead, Reason: "only the lead task may use a secret; a worker never does"})
	}
	for _, ref := range refs {
		if err := s.secrets.Check(ref, c.dest); err != nil {
			return nil, s.refuseSecrets(ctx, c, *action, guard.Verdict{By: secrets.ByTarget, Reason: err.Error()})
		}
	}
	seen := map[string]bool{}
	for _, ref := range refs {
		if !seen[ref.Name] {
			seen[ref.Name] = true
			described, _ := s.secrets.Describe(ref.Name)
			action.Secrets = append(action.Secrets, guard.DescribeSecret(described))
		}
	}
	action.Destination = c.dest.String()
	return c, nil
}

// refuseSecrets records a refusal, for the call and for each secret, and
// returns its result: blocked, for the owner to be asked, when the
// classifier refused; a plain error when a target or the lead rule did,
// which no answer of the owner's changes.
func (s *Service) refuseSecrets(ctx context.Context, c *carrying, action guard.Action, verdict guard.Verdict) *contract.Result {
	s.recordSecrets(ctx, c, false, verdict.By, verdict.Reason)
	s.guard.Record(ctx, action, verdict, guard.Outcome{})
	result := contract.BlockResult(fmt.Sprintf("Blocked: %s was not called with the secret %s: %s. Nothing was sent.",
		action.Tool, refNames(c.refs), verdict.Reason), s.guard.Quote(action), verdict)
	return &result
}

func (s *Service) recordSecrets(ctx context.Context, c *carrying, allowed bool, by, reason string) {
	for _, ref := range c.refs {
		s.secrets.Record(ctx, secrets.Use{Ref: ref, Kind: s.secrets.Kind(ref), To: c.dest, Allowed: allowed, By: by, Reason: reason})
	}
}

func refNames(refs []secrets.Ref) string {
	var names []string
	seen := map[string]bool{}
	for _, ref := range refs {
		if !seen[ref.String()] {
			seen[ref.String()] = true
			names = append(names, ref.String())
		}
	}
	return strings.Join(names, ", ")
}

// secretsSection is the overview's list of the secrets that are switched
// on: name, kind, targets and the line about each, never a value. It
// changes only when root changes a secret.
func secretsSection(listed []secrets.Secret) string {
	if len(listed) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n# Secrets\n")
	for _, secret := range listed {
		fmt.Fprintf(&b, "- %s (%s): %s", secret.Name, secret.Kind, secret.TargetList())
		if secret.About != "" {
			b.WriteString(". " + secret.About)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// SecretUses says where each secret is used today, from config.yaml (the
// model connection and the chat channels' tokens) and the protected
// manifests in dir (their starts): the targets a hint to set a missing
// secret names, and those a bare value is given (secrets.Load).
func SecretUses(cfg config.Config, protectedDir string) secrets.Uses {
	uses := secrets.Uses{}
	for _, provider := range cfg.Providers {
		uses.Add(provider.Key, secrets.Target{Kind: secrets.TargetGateway})
	}
	for name, channel := range cfg.Channels {
		uses.Add(channel.Token, secrets.Target{Kind: secrets.TargetChannel, Name: name})
	}
	files, _ := filepath.Glob(filepath.Join(protectedDir, "*.yaml"))
	sort.Strings(files)
	for _, path := range files {
		manifest, err := LoadManifest(path, ZoneProtected, "")
		if err != nil {
			continue
		}
		for _, name := range manifest.Secrets {
			uses.Add(name, secrets.Target{Kind: secrets.TargetStart, Name: manifest.Name})
		}
	}
	return uses
}
