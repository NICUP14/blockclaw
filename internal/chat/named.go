// Finding where to post: the home chat, a named chat by name
// for a kind of message (reminders, a job's reports), and notices that
// belong to no task.

package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"blockclaw/internal/store"
)

// homeChatKey is where the hub remembers the last chat the owner used on
// a channel, as the place for messages that belong to no chat.
func homeChatKey(channel string) string { return "home-space:" + channel }

// namedChatKey is where the hub remembers the id of a named chat. The
// key is made from the name the posts give, not from the chat's current
// name, so the owner renaming the chat keeps it.
func namedChatKey(channel, name string) string {
	return "thread:" + channel + ":" + strings.ToLower(strings.Join(strings.Fields(name), " "))
}

// chatNameKey remembers the name a named chat was opened under, so a
// post to a chat that no longer exists can open it again.
func chatNameKey(chatID int64) string { return fmt.Sprintf("thread-name:%d", chatID) }

// RememberHome records the chat the owner last wrote in.
func (h *Hub) RememberHome(chat store.Chat) {
	if err := h.core.Set(homeChatKey(chat.Channel), fmt.Sprint(chat.ID)); err != nil {
		h.logger.Error("could not remember the home chat", "error", err)
	}
}

// HomeChat returns the chat for messages that name no chat. It is the
// chat the owner last wrote in.
func (h *Hub) HomeChat() (store.Chat, error) {
	channel := h.config().OwnerChannel()
	if channel == "" {
		return store.Chat{}, errors.New("no chat channel is configured")
	}
	stored, err := h.core.Get(homeChatKey(channel))
	if err != nil {
		return store.Chat{}, err
	}
	var id int64
	if _, err := fmt.Sscan(stored, &id); err != nil {
		return store.Chat{}, fmt.Errorf("the owner has not written on %s yet, so there is nowhere to post", channel)
	}
	return h.core.Chat(id)
}

// ChatNamed returns the named chat with the given name on the owner's
// channel. The first time, it is a chat of that name the owner already
// has, or one the hub opens when the channel can (ChatOpener); after that,
// the same one, whatever it has been renamed to. An empty name means the
// home chat.
//
// own is false when the home chat stands in for the named chat: the
// channel cannot open chats, or opening failed. A post meant for it then
// carries its name as a heading (Heading); SendNamed does that.
func (h *Hub) ChatNamed(ctx context.Context, name string) (chat store.Chat, own bool, err error) {
	name = strings.TrimSpace(name)
	if name == "" {
		chat, err := h.HomeChat()
		return chat, true, err
	}
	owner := h.config().OwnerChannel()
	channel, ok := h.channels[owner]
	if !ok {
		return store.Chat{}, false, errors.New("no chat channel is configured")
	}
	h.namedChats.Lock()
	defer h.namedChats.Unlock()
	if chat, ok := h.remembered(owner, name); ok {
		return chat, true, nil
	}
	if chat, err := h.core.ChatByName(owner, name); err == nil {
		h.rememberChat(name, chat)
		return chat, true, nil
	}
	return h.openChat(ctx, channel, name)
}

// IsNamed reports whether a chat is the named chat of the given name. It
// never opens one: a chat not yet opened is no chat's.
func (h *Hub) IsNamed(chat store.Chat, name string) bool {
	h.namedChats.Lock()
	defer h.namedChats.Unlock()
	named, ok := h.remembered(chat.Channel, name)
	return ok && named.ID == chat.ID
}

// SendNamed posts in the named chat of the given name (ChatNamed),
// headed by the chat's name where the home chat stands in for it.
func (h *Hub) SendNamed(ctx context.Context, name string, post Post) (Ref, error) {
	chat, own, err := h.ChatNamed(ctx, name)
	if err != nil {
		return "", err
	}
	if !own {
		post.Text = Heading(name, post.Text)
	}
	return h.Send(ctx, chat, post)
}

// Heading puts a chat's name in bold on the first line of a post, for a
// post that goes to the home chat in place of its named chat.
func Heading(name, text string) string {
	heading := "**" + strings.Trim(strings.TrimSpace(name), "*") + "**"
	if strings.TrimSpace(text) == "" {
		return heading
	}
	return heading + "\n" + text
}

// remembered returns the chat remembered for a named chat.
func (h *Hub) remembered(channel, name string) (store.Chat, bool) {
	stored, err := h.core.Get(namedChatKey(channel, name))
	if err != nil || stored == "" {
		return store.Chat{}, false
	}
	var id int64
	if _, err := fmt.Sscan(stored, &id); err != nil {
		return store.Chat{}, false
	}
	chat, err := h.core.Chat(id)
	return chat, err == nil
}

// rememberChat records chat as the named chat of the given name.
func (h *Hub) rememberChat(name string, chat store.Chat) {
	if err := h.core.Set(namedChatKey(chat.Channel, name), fmt.Sprint(chat.ID)); err != nil {
		h.logger.Error("could not remember a chat", "name", name, "error", err)
	}
	if err := h.core.Set(chatNameKey(chat.ID), name); err != nil {
		h.logger.Error("could not remember a chat", "name", name, "error", err)
	}
}

// openChat opens a named chat on a channel that can, and remembers
// it. Otherwise the home chat stands in, and nothing is remembered: once
// the channel can open chats, the next post opens it.
func (h *Hub) openChat(ctx context.Context, channel Channel, name string) (store.Chat, bool, error) {
	if opener, ok := channel.(ChatOpener); ok {
		ref, err := opener.OpenChat(ctx, name)
		if err == nil {
			chat, err := h.core.EnsureChat(channel.Name(), ref, name)
			if err != nil {
				return store.Chat{}, false, err
			}
			h.rememberChat(name, chat)
			return chat, true, nil
		}
		h.logger.Info("could not open a chat; the home chat stands in", "name", name, "error", err)
	}
	home, err := h.HomeChat()
	return home, false, err
}

// reopened finds where a named chat is now, after posting in its
// chat failed because it no longer exists: the chat another post already
// opened it in again, or a new one opened now. heading is the chat's name
// when the home chat stands in for it. ok is false for a chat that is no
// named chat.
func (h *Hub) reopened(ctx context.Context, gone store.Chat) (chat store.Chat, heading string, ok bool) {
	name, err := h.core.Get(chatNameKey(gone.ID))
	if err != nil || name == "" {
		return store.Chat{}, "", false
	}
	channel, known := h.channels[gone.Channel]
	if !known {
		return store.Chat{}, "", false
	}
	h.namedChats.Lock()
	defer h.namedChats.Unlock()
	if current, found := h.remembered(gone.Channel, name); found && current.ID != gone.ID {
		return current, "", true
	}
	if err := h.core.Set(namedChatKey(gone.Channel, name), ""); err != nil {
		h.logger.Error("could not forget a deleted chat", "name", name, "error", err)
	}
	h.logger.Info("a chat no longer exists; it is opened again", "name", name)
	chat, own, err := h.openChat(ctx, channel, name)
	if err != nil {
		return store.Chat{}, "", false
	}
	if !own {
		heading = name
	}
	return chat, heading, true
}

// instead is where a post goes when its chat refuses it (ErrChatClosed):
// the home chat, with the chat's name as the heading. Not when the home
// chat is that chat itself.
func (h *Hub) instead(closed store.Chat) (home store.Chat, heading string, ok bool) {
	home, err := h.HomeChat()
	if err != nil || home.ID == closed.ID {
		return store.Chat{}, "", false
	}
	heading, _ = h.core.Get(chatNameKey(closed.ID))
	if heading == "" {
		heading = closed.Name
	}
	h.logger.Warn("Claw may not post in a chat; the post went to the home chat", "chat", heading)
	return home, heading, true
}

// Notify posts a message that belongs to no task to the home chat.
func (h *Hub) Notify(ctx context.Context, kind Kind, text string) {
	chat, err := h.HomeChat()
	if err != nil {
		h.logger.Warn("a notice could not be delivered", "error", err, "text", text)
		return
	}
	if _, err := h.Send(ctx, chat, Post{Kind: kind, Text: text}); err != nil {
		h.logger.Warn("a notice could not be delivered", "error", err)
	}
}
