package telegram

import (
	"encoding/json"
	"strconv"
	"sync"
)

// Keys under which the adapter keeps its state.
const (
	// keyOffset holds the id of the next update to ask for.
	keyOffset = "telegram.offset"
	// keyHome holds the home chat as JSON.
	keyHome = "telegram.home"
	// keyTopicPrefix is followed by a place id (formatPlace) and holds that topic's name.
	keyTopicPrefix = "telegram.topic."
)

// memoryState is the State used when the caller gives none.
type memoryState struct {
	mu     sync.Mutex
	values map[string]string
}

func newMemoryState() *memoryState { return &memoryState{values: map[string]string{}} }

func (m *memoryState) Get(key string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.values[key], nil
}

func (m *memoryState) Set(key, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.values[key] = value
	return nil
}

// --- update offset ------------------------------------------------------------

// loadOffset returns the id of the first update not yet handled. A state
// that cannot be read costs nothing worse than seeing the last few updates
// again, so it is logged and polling starts from whatever Telegram still
// holds.
func (a *Adapter) loadOffset() int64 {
	saved, err := a.state.Get(keyOffset)
	if err != nil {
		a.log.Error("telegram: cannot read the saved update offset", "error", err)
		return 0
	}
	offset, err := strconv.ParseInt(saved, 10, 64)
	if err != nil {
		return 0
	}
	return offset
}

func (a *Adapter) saveOffset(offset int64) {
	if err := a.state.Set(keyOffset, strconv.FormatInt(offset, 10)); err != nil {
		a.log.Error("telegram: cannot save the update offset", "error", err)
	}
}

// --- home chat ----------------------------------------------------------------

// homeChat is the chat new topics are created in: the one the owner wrote
// in most recently. The zero value means no chat is known yet.
type homeChat struct {
	ChatID int64 `json:"chat_id"`
	Forum  bool  `json:"forum"`
}

func (a *Adapter) loadHome() (homeChat, error) {
	saved, err := a.state.Get(keyHome)
	if err != nil || saved == "" {
		return homeChat{}, err
	}
	var home homeChat
	if err := json.Unmarshal([]byte(saved), &home); err != nil {
		// A value nobody can read is as good as none: the next message
		// from the owner sets it again.
		a.log.Warn("telegram: ignoring the saved home chat, it is not readable")
		return homeChat{}, nil
	}
	return home, nil
}

// currentHome returns the home chat.
func (a *Adapter) currentHome() homeChat {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.home
}

// rememberHome notes that the owner wrote in a chat. A forum, once seen,
// stays home when the owner later writes to the bot directly: topics can
// only be opened in a forum, and a quick direct message must not take that
// ability away.
func (a *Adapter) rememberHome(c chatInfo) {
	seen := homeChat{ChatID: c.ID, Forum: c.IsForum}

	a.mu.Lock()
	keep := a.home == seen || (a.home.Forum && !seen.Forum)
	if !keep {
		a.home = seen
	}
	a.mu.Unlock()
	if keep {
		return
	}

	encoded, _ := json.Marshal(seen)
	if err := a.state.Set(keyHome, string(encoded)); err != nil {
		a.log.Error("telegram: cannot save the home chat", "error", err)
	}
}

// --- topic names --------------------------------------------------------------

// topicName returns the remembered name of a forum topic, or "".
func (a *Adapter) topicName(topic place) string {
	name, err := a.state.Get(keyTopicPrefix + formatPlace(topic))
	if err != nil {
		a.log.Error("telegram: cannot read a topic name", "error", err)
		return ""
	}
	return name
}

// rememberTopic saves the name of a forum topic. Telegram sends the name
// only when a topic is created or renamed, never with ordinary messages.
func (a *Adapter) rememberTopic(topic place, name string) {
	if name == "" || topic.ThreadID == 0 {
		return
	}
	if err := a.state.Set(keyTopicPrefix+formatPlace(topic), name); err != nil {
		a.log.Error("telegram: cannot save a topic name", "error", err)
	}
}
