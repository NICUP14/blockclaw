// Listing what an ability offers: its tools and resources are read once,
// put in the index, and read again only when the ability changes.

package abilities

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"time"

	"blockclaw/internal/contract"
	"blockclaw/internal/textutil"
)

// markStale notes that an ability's tools may have changed: its server
// announced it, or its box was just built.
func (s *Service) markStale(name string) {
	s.mu.Lock()
	s.stale[name] = true
	delete(s.retryAt, name) // listed at the next look, not after a pause
	s.mu.Unlock()
}

// indexPending lists and indexes every ability whose manifest changed
// since it was indexed, or whose server announced a change. An ability
// that cannot be reached yet is tried again later, with a pause in between.
// One in a box waits until the box is built from its current
// recipe: an instance still on the old one, or half-built, would describe
// tools it does not have yet (a program's --help answering "command not
// found"), and the catalog would show that until the next listing.
func (s *Service) indexPending(ctx context.Context) {
	s.mu.RLock()
	manifests := make([]*Manifest, 0, len(s.snapshot.Manifests))
	for _, manifest := range s.snapshot.Manifests {
		manifests = append(manifests, manifest)
	}
	s.mu.RUnlock()
	sort.Slice(manifests, func(i, j int) bool { return manifests[i].Name < manifests[j].Name })

	for _, manifest := range manifests {
		if ctx.Err() != nil {
			return
		}
		if !s.enabled(manifest.Name) || s.building(unitOf(manifest)) || !s.needsIndexing(manifest) {
			continue
		}
		err := s.builtFromItsRecipe(ctx, manifest)
		if err == nil {
			err = s.indexAbility(ctx, manifest)
		}
		if err != nil {
			s.logger.Debug("ability not indexed yet", "ability", manifest.Name, "error", err)
			s.mu.Lock()
			s.retryAt[manifest.Name] = time.Now().Add(indexRetryPause)
			s.mu.Unlock()
		}
	}
}

// builtFromItsRecipe reports, as an error, an ability whose box is
// not built from its current recipe. The build marks the box's
// abilities for listing when it ends.
func (s *Service) builtFromItsRecipe(ctx context.Context, manifest *Manifest) error {
	if manifest.Box == "" {
		return nil
	}
	box, ok := s.box(manifest.Box)
	if !ok {
		return fmt.Errorf("there is no box %q", manifest.Box)
	}
	built, err := s.isBuilt(ctx, box)
	if err != nil {
		return err
	}
	if !built {
		return fmt.Errorf("the %s box is not built from its current recipe yet", manifest.Box)
	}
	return nil
}

// indexRetryPause is how long to wait before listing an ability again
// after it could not be reached.
const indexRetryPause = 30 * time.Second

func (s *Service) needsIndexing(manifest *Manifest) bool {
	s.mu.RLock()
	stale, retryAt := s.stale[manifest.Name], s.retryAt[manifest.Name]
	s.mu.RUnlock()
	if time.Now().Before(retryAt) {
		return false
	}
	if stale {
		return true
	}
	indexed, err := s.index.Fingerprint(manifest.Name)
	return err == nil && indexed != fingerprint(manifest)
}

// indexAbility asks an ability what it offers and stores the answer.
func (s *Service) indexAbility(ctx context.Context, manifest *Manifest) error {
	ctx, cancel := context.WithTimeout(ctx, connectTimeout+listTimeout)
	defer cancel()

	tools, resources, err := s.describe(ctx, manifest)
	if err != nil {
		return err
	}
	tools = s.wellNamed(manifest.Name, tools)
	if err := s.index.Replace(manifest.Name, fingerprint(manifest), tools, resources); err != nil {
		return err
	}
	s.reportUnreadableSchemas(manifest.Name, tools)
	s.mu.Lock()
	delete(s.stale, manifest.Name)
	delete(s.retryAt, manifest.Name)
	s.mu.Unlock()
	s.logger.Info("ability indexed", "ability", manifest.Name, "tools", len(tools), "resources", len(resources))
	return nil
}

// describe lists the tools and resources of an ability.
func (s *Service) describe(ctx context.Context, manifest *Manifest) ([]contract.Tool, []contract.Resource, error) {
	if manifest.Transport.Kind == TransportCLI {
		return s.describeCLI(ctx, manifest), nil, nil
	}
	open, err := s.connected(ctx, manifest)
	if err != nil {
		return nil, nil, err
	}

	fallback := s.guard.DefaultEffect()
	var tools []contract.Tool
	for listed, err := range open.client.Tools(ctx, nil) {
		if err != nil {
			s.dropIfClosed(open, err)
			return nil, nil, fmt.Errorf("listing tools: %w", err)
		}
		if manifest.Excludes(listed.Name) {
			continue
		}
		schema, err := json.Marshal(listed.InputSchema)
		if err != nil || string(schema) == "null" {
			schema = []byte(emptyObjectSchema)
		}
		tools = append(tools, contract.Tool{
			Name:        listed.Name,
			Description: textutil.OneLine(listed.Description, 600),
			Schema:      schema,
			Effect:      manifest.Effects.For(listed.Name, fallback),
		})
	}

	var resources []contract.Resource
	if open.hasResources {
		for listed, err := range open.client.Resources(ctx, nil) {
			if err != nil {
				s.dropIfClosed(open, err)
				return nil, nil, fmt.Errorf("listing resources: %w", err)
			}
			resources = append(resources, contract.Resource{
				URI: listed.URI, Name: listed.Name, Description: textutil.OneLine(listed.Description, 300), MIMEType: listed.MIMEType,
			})
		}
	}
	return tools, resources, nil
}

// toolNamePattern is what a tool name may look like. A server chooses its
// tool names, and they end up in its box's catalog, in a task's
// conversation, so a name that could carry text of its own (spaces, line
// breaks, markup) is never let in.
var toolNamePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

// wellNamed drops the tools whose names do not fit toolNamePattern, and
// logs each one.
func (s *Service) wellNamed(ability string, tools []contract.Tool) []contract.Tool {
	kept := tools[:0]
	for _, tool := range tools {
		if !toolNamePattern.MatchString(tool.Name) {
			s.logger.Warn("a tool with an unusable name was left out", "ability", ability,
				"name", textutil.OneLine(s.redact(tool.Name), 80))
			continue
		}
		kept = append(kept, tool)
	}
	return kept
}

// reportUnreadableSchemas files a problem for each tool whose argument
// schema cannot be read. The tool stays: its calls are checked only for
// their argument names (checkNames), and the owner hears why.
func (s *Service) reportUnreadableSchemas(ability string, tools []contract.Tool) {
	for _, tool := range tools {
		_, err := readSchema(tool.Schema)
		if err == nil {
			continue
		}
		s.logger.Warn("a tool's argument schema cannot be read; its calls are checked only for their argument names",
			"ability", ability, "tool", tool.Name, "error", s.redact(err.Error()))
		s.report(contract.Problem{
			Kind:     "tool-failure",
			Where:    ability,
			Summary:  fmt.Sprintf("%s.%s: its argument schema cannot be read, so its calls are checked only for their argument names", ability, tool.Name),
			Evidence: s.redact(err.Error()),
		})
	}
}
