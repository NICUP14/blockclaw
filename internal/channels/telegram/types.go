package telegram

// The types in this file mirror the parts of Bot API objects the adapter
// reads (https://core.telegram.org/bots/api). Fields it does not use are
// left out; a field Telegram omits decodes to its zero value.

// update is one entry of getUpdates. Exactly one of the pointers is set.
type update struct {
	UpdateID        int64           `json:"update_id"`
	Message         *message        `json:"message"`
	CallbackQuery   *callbackQuery  `json:"callback_query"`
	MessageReaction *reactionUpdate `json:"message_reaction"`
}

// user is a Telegram account. The id is what the owner allowlist is checked
// against; the names only say who a forwarded message came from.
type user struct {
	ID        int64  `json:"id"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Username  string `json:"username"`
}

// messageOrigin says where a forwarded message first came from. Type is
// "user", "hidden_user", "chat" or "channel", and decides which of the
// other fields is set.
type messageOrigin struct {
	Type            string    `json:"type"`
	SenderUser      *user     `json:"sender_user"`      // user
	SenderUserName  string    `json:"sender_user_name"` // hidden_user
	SenderChat      *chatInfo `json:"sender_chat"`      // chat
	Chat            *chatInfo `json:"chat"`             // channel
	AuthorSignature string    `json:"author_signature"` // chat, channel
}

// chatInfo is a chat: a direct conversation, a group or a forum.
type chatInfo struct {
	ID int64 `json:"id"`
	// Title is empty for a direct chat.
	Title string `json:"title"`
	// IsForum is set for a supergroup with topics enabled.
	IsForum bool `json:"is_forum"`
}

// message is a message or, when one of the forum fields is set, a service
// message that only announces a change.
type message struct {
	MessageID int64 `json:"message_id"`
	// MessageThreadID names a forum topic only when IsTopicMessage is set.
	// An ordinary supergroup uses the same field for reply chains.
	MessageThreadID int64    `json:"message_thread_id"`
	IsTopicMessage  bool     `json:"is_topic_message"`
	From            *user    `json:"from"`
	Chat            chatInfo `json:"chat"`
	Date            int64    `json:"date"`
	Text            string   `json:"text"`
	Caption         string   `json:"caption"`
	ReplyToMessage  *message `json:"reply_to_message"`
	// ForwardOrigin is set when the message was forwarded: its words are
	// someone else's.
	ForwardOrigin *messageOrigin `json:"forward_origin"`

	ForumTopicCreated *forumTopic `json:"forum_topic_created"`
	ForumTopicEdited  *forumTopic `json:"forum_topic_edited"`

	Document  *attachment  `json:"document"`
	Photo     []attachment `json:"photo"` // the same picture in several sizes
	Audio     *attachment  `json:"audio"`
	Video     *attachment  `json:"video"`
	Voice     *attachment  `json:"voice"`
	Animation *attachment  `json:"animation"`
}

// forumTopic carries a topic's name: in the service messages about its
// creation and renaming, and in the result of createForumTopic.
type forumTopic struct {
	MessageThreadID int64  `json:"message_thread_id"`
	Name            string `json:"name"`
}

// attachment is a file inside a message. Document, PhotoSize, Audio, Video,
// Voice and Animation all share these fields as far as the adapter cares.
type attachment struct {
	FileID   string `json:"file_id"`
	FileName string `json:"file_name"`
	FileSize int64  `json:"file_size"`
	Width    int64  `json:"width"`
	Height   int64  `json:"height"`
}

// remoteFile is the result of getFile: where the content can be fetched.
type remoteFile struct {
	FileSize int64  `json:"file_size"`
	FilePath string `json:"file_path"`
}

// callbackQuery is a press on an inline button.
type callbackQuery struct {
	ID   string `json:"id"`
	From *user  `json:"from"`
	// Message is the message the button sits under.
	Message *message `json:"message"`
	// Data is the callback_data the button was sent with.
	Data string `json:"data"`
}

// reactionUpdate is a change of the reactions one user put on a message.
type reactionUpdate struct {
	Chat      chatInfo `json:"chat"`
	MessageID int64    `json:"message_id"`
	// User is missing when the reaction was made anonymously.
	User        *user      `json:"user"`
	Date        int64      `json:"date"`
	OldReaction []reaction `json:"old_reaction"`
	NewReaction []reaction `json:"new_reaction"`
}

// reaction is one reaction on a message. Emoji is set for the ordinary
// kind and empty for custom and paid ones.
type reaction struct {
	Type  string `json:"type"`
	Emoji string `json:"emoji"`
}
