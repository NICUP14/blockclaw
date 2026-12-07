// How a tool call carries a secret: the placeholders in its arguments are
// filled in once the guard's gate allows them (guard.DecideSecrets).

package abilities

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"blockclaw/internal/config"
	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/secrets"
)

// secretsRefused is the result of a call refused with the secrets it
// carries: blocked, for the owner to be asked, when the classifier
// refused; a plain error when a target or the lead rule did, which no
// answer of the owner's changes. The guard recorded the refusal.
func (s *Service) secretsRefused(action guard.Action, refs []secrets.Ref, verdict guard.Verdict) contract.Result {
	return contract.BlockResult(fmt.Sprintf("Blocked: %s was not called with the secret %s: %s. Nothing was sent.",
		action.Tool, refNames(refs), verdict.Reason), s.guard.Quote(action), verdict)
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
