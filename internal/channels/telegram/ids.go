package telegram

import (
	"fmt"
	"strconv"
	"strings"

	"blockclaw/internal/chat"
)

// The kernel only ever stores and hands back the strings built here. A
// chat (place) is "<chat_id>" or "<chat_id>:<message_thread_id>", and a ref is
// "<chat_id>:<message_id>". Chat ids of groups are negative; thread and
// message ids are always positive.

// place is where a message goes: a chat and, in a forum, one of its topics.
type place struct {
	ChatID int64
	// ThreadID is the forum topic, or 0 for a chat without topics and for
	// a forum's General topic.
	ThreadID int64
}

// formatPlace encodes a chat and an optional topic as a place id.
func formatPlace(p place) string {
	if p.ThreadID == 0 {
		return strconv.FormatInt(p.ChatID, 10)
	}
	return strconv.FormatInt(p.ChatID, 10) + ":" + strconv.FormatInt(p.ThreadID, 10)
}

// parsePlace decodes a place id made by formatPlace.
func parsePlace(id string) (place, error) {
	chatPart, threadPart, hasThread := strings.Cut(id, ":")
	chatID, err := strconv.ParseInt(chatPart, 10, 64)
	if err != nil || chatID == 0 {
		return place{}, fmt.Errorf("telegram: %q is not a chat or topic id", id)
	}
	if !hasThread {
		return place{ChatID: chatID}, nil
	}
	threadID, err := strconv.ParseInt(threadPart, 10, 64)
	if err != nil || threadID <= 0 {
		return place{}, fmt.Errorf("telegram: %q is not a chat or topic id", id)
	}
	return place{ChatID: chatID, ThreadID: threadID}, nil
}

// formatRef encodes one message of a chat as a ref.
func formatRef(chatID, messageID int64) chat.Ref {
	return chat.Ref(strconv.FormatInt(chatID, 10) + ":" + strconv.FormatInt(messageID, 10))
}

// parseRef decodes a ref made by formatRef.
func parseRef(ref chat.Ref) (chatID, messageID int64, err error) {
	chatPart, messagePart, found := strings.Cut(string(ref), ":")
	chatID, chatErr := strconv.ParseInt(chatPart, 10, 64)
	messageID, messageErr := strconv.ParseInt(messagePart, 10, 64)
	if !found || chatErr != nil || messageErr != nil || chatID == 0 || messageID <= 0 {
		return 0, 0, fmt.Errorf("telegram: %q is not a message ref", ref)
	}
	return chatID, messageID, nil
}
