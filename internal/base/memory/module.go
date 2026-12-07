package memory

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"blockclaw/internal/base/internal/toolcall"
	"blockclaw/internal/contract"
	"blockclaw/internal/settings"
	"blockclaw/internal/store"
)

// Name is the module's name in the catalog and in config.yaml.
const Name = "memory"

// Module plugs the memory module into the kernel.
var Module = contract.Module{Name: Name, Open: open, Commands: []string{Name}, Guide: guide, Prompts: prompts}

// open opens the topics in the module's folder of the workspace, where the
// agent and the owner can read them, with the keyword index in its private
// folder. The index is rebuilt from the topics when broken.
func open(host contract.Host) (contract.Builtin, error) {
	config := settings.Open(filepath.Join(host.EtcDir(), settings.FileName), Defaults(), host.Logger())
	m, err := store.OpenOrRebuild(host.Logger(), filepath.Join(host.Dir(), "index.db"), func(path string) (*Memory, error) {
		return openWith(host.Workspace(), path, config)
	})
	if err != nil {
		return nil, err
	}
	m.host = host
	m.loadUnfiled()
	return m, nil
}

// Background implements contract.Background: "The owner" (owner.go),
// the chat's own topic, and the index of every other topic. Every task
// and the pass over each message start from it. What is the same in every
// chat comes first, so the cached part of the context is shared.
func (m *Memory) Background(chat string) string {
	var parts []string
	if owner := m.ownerSection(); owner != "" {
		parts = append(parts, owner)
	}
	add := func(heading, text string) {
		if text = strings.TrimSpace(text); text != "" {
			parts = append(parts, heading+"\n"+text)
		}
	}
	chatTopic := ""
	if strings.TrimSpace(chat) != "" {
		chatTopic = Slug(chat)
		m.mu.Lock()
		t, err := m.loadTopic(chatTopic)
		m.mu.Unlock()
		if err == nil {
			body, cut := t.body("", m.limits().Shown.ChatTopicChars)
			if cut > 0 {
				body += fmt.Sprintf("\n(%s more)", toolcall.Plural(cut, "entry"))
			}
			if body == "" {
				body = "Nothing yet."
			}
			add("# Notes pinned to this chat (topic "+chatTopic+")", body)
		}
	}
	add("# Memory topics", m.index(chatTopic))
	return strings.Join(parts, "\n\n")
}

// index lists the topics for a task: name, title and what each covers,
// within shown.index_chars. The owner's topics and the chat's are shown whole
// already and are left out.
func (m *Memory) index(chatTopic string) string {
	m.mu.Lock()
	summaries, err := m.summaries()
	m.mu.Unlock()
	if err != nil {
		return ""
	}
	var lines []string
	size := 0
	most := m.limits().Shown.IndexChars
	for i, s := range summaries {
		if s.Name == ProfileTopic || s.Name == PreferencesTopic || s.Name == chatTopic || s.Entries == 0 {
			continue
		}
		line := "- " + s.Name + ": " + s.Title
		if s.Description != "" {
			line += " — " + s.Description
		}
		line += fmt.Sprintf(" (%s)", toolcall.Plural(s.Entries, "entry"))
		if size += len(line) + 1; size > most {
			lines = append(lines, fmt.Sprintf("- … and %d more topics", len(summaries)-i))
			break
		}
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		return ""
	}
	return "Everything remembered, one topic per line.\n" +
		strings.Join(lines, "\n")
}

// Recall implements contract.Recaller: the topics that match query, each
// whole as "[name] Title: what it covers" and its sections, the most
// relevant first. At most limit topics, each within shown.recall_topic_chars
// and all within shown.recall_chars; one that would not fit is left for
// memory.read.
func (m *Memory) Recall(query string, limit int) (contract.Recalled, error) {
	recalled, err := m.recall(query, limit)
	return contract.Recalled{Heading: RecallHeading, Items: recalled}, err
}

// RecallHeading heads what memory recalls in a task's context.
const RecallHeading = "From memory"

// recall returns the recalled topics, each one item.
func (m *Memory) recall(query string, limit int) ([]string, error) {
	limits := m.limits()
	if limit <= 0 {
		limit = limits.Search.Default
	}
	shown := limits.Shown
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.sync(); err != nil {
		return nil, err
	}
	names, err := m.rankTopics(query)
	if err != nil {
		return nil, err
	}
	var recalled []string
	used := 0
	for _, name := range names {
		room := min(shown.RecallTopicChars, shown.RecallChars-used)
		if len(recalled) == limit || room < shown.RecallLeast {
			break
		}
		t, err := m.loadTopic(name)
		if err != nil || t.count() == 0 {
			continue
		}
		head := "[" + t.name + "] " + t.displayTitle()
		if description := t.displayDescription(); description != "" {
			head += ": " + description
		}
		body, cut := t.body("  ", room-len(head))
		text := head + "\n" + body
		if cut > 0 {
			text += fmt.Sprintf("\n  (%s more)", toolcall.Plural(cut, "entry"))
		}
		recalled = append(recalled, text)
		used += len(text)
	}
	return recalled, nil
}

// Commands implements contract.Commander.
func (m *Memory) Commands() []contract.Command {
	return []contract.Command{{
		Name: "memory", Chat: true, Help: "what is remembered, by topic, and what was learned lately",
		Run: func(context.Context, contract.CommandRequest) (string, error) { return m.overview(m.now()), nil },
	}}
}
