package telegram

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"blockclaw/internal/chat"
)

// Arguments that recur in the expectations below, as the fake API records
// them.
const (
	noPreview    = `{"is_disabled":true}`
	replyTo42    = `{"allow_sending_without_reply":true,"message_id":42}`
	twoButtons   = `{"inline_keyboard":[[{"callback_data":"t1:open","text":"Open"}],[{"callback_data":"t1:stop","text":"Stop"}]]}`
	firstSentRef = chat.Ref("-100500:501") // the fake numbers messages from 501
)

var buttons = []chat.Reply{{ID: "t1:open", Label: "Open"}, {ID: "t1:stop", Label: "Stop"}}

// writeFile creates a file of the given content in a fresh folder.
func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// writeSparseFile creates a file of the given size without writing it out.
func writeSparseFile(t *testing.T, name string, size int64) string {
	t.Helper()
	path := writeFile(t, name, "")
	if err := os.Truncate(path, size); err != nil {
		t.Fatal(err)
	}
	return path
}

func checkArgs(t *testing.T, call apiCall, want map[string]string) {
	t.Helper()
	if !maps.Equal(call.args, want) {
		t.Errorf("%s arguments\n got %v\nwant %v", call.method, call.args, want)
	}
}

func checkMethods(t *testing.T, bot *fakeBot, want ...string) {
	t.Helper()
	if got := bot.methods(); !slices.Equal(got, want) {
		t.Fatalf("the adapter called %v, want %v", got, want)
	}
}

func TestSendText(t *testing.T) {
	cases := []struct {
		name string
		out  chat.Out
		want map[string]string
	}{
		{
			name: "rendered as HTML, without link previews",
			out:  chat.Out{Chat: "1000", Text: "**done** in <2s, see [log](https://example.com/log)"},
			want: map[string]string{
				"chat_id":              "1000",
				"text":                 `<b>done</b> in &lt;2s, see <a href="https://example.com/log">log</a>`,
				"parse_mode":           "HTML",
				"link_preview_options": noPreview,
			},
		},
		{
			name: "into a forum topic",
			out:  chat.Out{Chat: "-100500:7", Text: "hi"},
			want: map[string]string{"chat_id": "-100500", "message_thread_id": "7", "text": "hi", "parse_mode": "HTML", "link_preview_options": noPreview},
		},
		{
			name: "silently",
			out:  chat.Out{Chat: "1000", Text: "hi", Silent: true},
			want: map[string]string{"chat_id": "1000", "disable_notification": "true", "text": "hi", "parse_mode": "HTML", "link_preview_options": noPreview},
		},
		{
			name: "as a reply",
			out:  chat.Out{Chat: "1000", Text: "hi", ReplyTo: "1000:42"},
			want: map[string]string{"chat_id": "1000", "reply_parameters": replyTo42, "text": "hi", "parse_mode": "HTML", "link_preview_options": noPreview},
		},
		{
			name: "as a reply to a message in another chat",
			out:  chat.Out{Chat: "1000", Text: "hi", ReplyTo: "-100500:42"},
			want: map[string]string{
				"chat_id":          "1000",
				"reply_parameters": `{"allow_sending_without_reply":true,"chat_id":-100500,"message_id":42}`,
				"text":             "hi", "parse_mode": "HTML", "link_preview_options": noPreview,
			},
		},
		{
			name: "with buttons, one per row",
			out:  chat.Out{Chat: "1000", Text: "hi", Replies: buttons},
			want: map[string]string{"chat_id": "1000", "reply_markup": twoButtons, "text": "hi", "parse_mode": "HTML", "link_preview_options": noPreview},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, nil)
			ref, err := r.adapter.Send(context.Background(), c.out)
			if err != nil {
				t.Fatalf("Send: %v", err)
			}
			if want := chat.Ref(c.want["chat_id"] + ":501"); ref != want {
				t.Errorf("ref = %q, want %q", ref, want)
			}
			checkMethods(t, r.bot, "sendMessage")
			checkArgs(t, r.bot.callsTo("sendMessage")[0], c.want)
		})
	}
}

func TestSendOneFileWithItsTextAsCaption(t *testing.T) {
	r := newRig(t, nil)
	report := writeFile(t, "report.pdf", "PDF BYTES")

	ref, err := r.adapter.Send(context.Background(), chat.Out{
		Chat: "-100500:7", Text: "Here is the *report*", Files: []string{report},
		Replies: buttons, ReplyTo: "-100500:42", Silent: true,
	})
	if err != nil || ref != firstSentRef {
		t.Fatalf("Send = %q, %v; want %q", ref, err, firstSentRef)
	}
	checkMethods(t, r.bot, "sendDocument")
	call := r.bot.callsTo("sendDocument")[0]
	checkArgs(t, call, map[string]string{
		"chat_id":              "-100500",
		"message_thread_id":    "7",
		"caption":              "Here is the <i>report</i>",
		"parse_mode":           "HTML",
		"disable_notification": "true",
		"reply_parameters":     replyTo42,
		"reply_markup":         twoButtons,
	})
	if call.fileField != "document" || call.fileName != "report.pdf" || call.fileContent != "PDF BYTES" {
		t.Errorf("uploaded %q as %q with content %q", call.fileName, call.fileField, call.fileContent)
	}
}

func TestSendShowsSmallImagesAsPhotos(t *testing.T) {
	cases := []struct {
		file       string
		size       int64
		wantMethod string
		wantField  string
	}{
		{"shot.png", 100, "sendPhoto", "photo"},
		{"shot.JPG", 100, "sendPhoto", "photo"},
		{"shot.jpeg", 100, "sendPhoto", "photo"},
		{"shot.webp", 100, "sendPhoto", "photo"},
		{"exactly-at-the-limit.png", 10_000_000, "sendPhoto", "photo"},
		{"over-the-limit.png", 10_000_001, "sendDocument", "document"},
		{"loop.gif", 100, "sendDocument", "document"},
		{"drawing.svg", 100, "sendDocument", "document"},
		{"notes.md", 100, "sendDocument", "document"},
		{"png", 100, "sendDocument", "document"},
	}
	for _, c := range cases {
		t.Run(c.file, func(t *testing.T) {
			r := newRig(t, nil)
			path := writeSparseFile(t, c.file, c.size)
			if _, err := r.adapter.Send(context.Background(), chat.Out{Chat: "1000", Files: []string{path}}); err != nil {
				t.Fatalf("Send: %v", err)
			}
			checkMethods(t, r.bot, c.wantMethod)
			call := r.bot.callsTo(c.wantMethod)[0]
			if call.fileField != c.wantField || call.fileName != c.file || int64(len(call.fileContent)) != c.size {
				t.Errorf("uploaded %q as %q, %d bytes; want %q, %d bytes", call.fileName, call.fileField, len(call.fileContent), c.wantField, c.size)
			}
			checkArgs(t, call, map[string]string{"chat_id": "1000"})
		})
	}
}

func TestSendFallsBackToADocumentWhenAPhotoIsRefused(t *testing.T) {
	r := newRig(t, nil)
	r.bot.on("sendPhoto", func(int, apiCall) answer {
		return refuse(http.StatusBadRequest, "Bad Request: PHOTO_INVALID_DIMENSIONS")
	})
	screenshot := writeFile(t, "tall.png", "PNG BYTES")

	ref, err := r.adapter.Send(context.Background(), chat.Out{Chat: "1000", Text: "the page", Files: []string{screenshot}})
	if err != nil || ref != "1000:501" {
		t.Fatalf("Send = %q, %v; want the document's ref", ref, err)
	}
	checkMethods(t, r.bot, "sendPhoto", "sendDocument")
	call := r.bot.callsTo("sendDocument")[0]
	if call.fileContent != "PNG BYTES" || call.args["caption"] != "the page" {
		t.Errorf("the document went out as %+v", call)
	}
}

func TestSendTextFirstWhenItCannotBeACaption(t *testing.T) {
	report := writeFile(t, "report.pdf", "PDF BYTES")
	chart := writeFile(t, "chart.png", "PNG BYTES")
	cases := []struct {
		name        string
		text        string
		files       []string
		wantMethods []string
	}{
		{"caption of exactly the limit", strings.Repeat("x", 1024), []string{report}, []string{"sendDocument"}},
		{"text over the caption limit", strings.Repeat("x", 1025), []string{report}, []string{"sendMessage", "sendDocument"}},
		// Telegram counts an emoji as two characters.
		{"emoji over the caption limit", strings.Repeat("🙂", 513), []string{report}, []string{"sendMessage", "sendDocument"}},
		{"several files", "two files", []string{report, chart}, []string{"sendMessage", "sendDocument", "sendPhoto"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, nil)
			ref, err := r.adapter.Send(context.Background(), chat.Out{
				Chat: "-100500:7", Text: c.text, Files: c.files, Replies: buttons, ReplyTo: "-100500:42",
			})
			if err != nil || ref != firstSentRef {
				t.Fatalf("Send = %q, %v; want the ref of the first message, %q", ref, err, firstSentRef)
			}
			checkMethods(t, r.bot, c.wantMethods...)
			if len(c.wantMethods) == 1 {
				return
			}

			// The text carries everything; the files only follow, quietly.
			checkArgs(t, r.bot.callsTo("sendMessage")[0], map[string]string{
				"chat_id": "-100500", "message_thread_id": "7", "text": c.text, "parse_mode": "HTML",
				"link_preview_options": noPreview, "reply_parameters": replyTo42, "reply_markup": twoButtons,
			})
			for _, method := range c.wantMethods[1:] {
				checkArgs(t, r.bot.callsTo(method)[0], map[string]string{
					"chat_id": "-100500", "message_thread_id": "7", "disable_notification": "true",
				})
			}
		})
	}
}

func TestSendFilesWithoutText(t *testing.T) {
	r := newRig(t, nil)
	first, second := writeFile(t, "a.txt", "A"), writeFile(t, "b.txt", "B")

	ref, err := r.adapter.Send(context.Background(), chat.Out{Chat: "-100500:7", Files: []string{first, second}, Replies: buttons})
	if err != nil || ref != firstSentRef {
		t.Fatalf("Send = %q, %v; want the ref of the first file, %q", ref, err, firstSentRef)
	}
	checkMethods(t, r.bot, "sendDocument", "sendDocument")
	calls := r.bot.callsTo("sendDocument")
	// The first file stands in for the text: it notifies and has the buttons.
	checkArgs(t, calls[0], map[string]string{"chat_id": "-100500", "message_thread_id": "7", "reply_markup": twoButtons})
	checkArgs(t, calls[1], map[string]string{"chat_id": "-100500", "message_thread_id": "7", "disable_notification": "true"})
	if calls[0].fileContent != "A" || calls[1].fileContent != "B" {
		t.Errorf("files went out as %q then %q", calls[0].fileContent, calls[1].fileContent)
	}
}

func TestSendRefusesWhatCannotBeSent(t *testing.T) {
	tooBig := writeSparseFile(t, "scan.las", 50_000_001)
	cases := []struct {
		name     string
		out      chat.Out
		wantText string
	}{
		{"neither text nor files", chat.Out{Chat: "1000"}, "neither text nor files"},
		{"no chat", chat.Out{Text: "hi"}, "not a chat or topic id"},
		{"a chat it did not make", chat.Out{Chat: "inbox", Text: "hi"}, "not a chat or topic id"},
		{"a reply ref it did not make", chat.Out{Chat: "1000", Text: "hi", ReplyTo: "msg-42"}, "not a message ref"},
		{"a missing file", chat.Out{Chat: "1000", Text: "hi", Files: []string{"/nonexistent/plan.pdf"}}, "cannot send plan.pdf"},
		{"a file over the limit", chat.Out{Chat: "1000", Text: "hi", Files: []string{tooBig}}, "file_too_large: scan.las, 50 MB, limit 50 MB"},
		{"a reply id over 64 bytes", chat.Out{Chat: "1000", Text: "hi", Replies: []chat.Reply{{ID: strings.Repeat("x", 65), Label: "Open"}}}, "1 to 64 bytes"},
		{"a reply without an id", chat.Out{Chat: "1000", Text: "hi", Replies: []chat.Reply{{Label: "Open"}}}, "1 to 64 bytes"},
		{"a reply without a label", chat.Out{Chat: "1000", Text: "hi", Replies: []chat.Reply{{ID: "open"}}}, "has no label"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, nil)
			ref, err := r.adapter.Send(context.Background(), c.out)
			if err == nil || !strings.Contains(err.Error(), c.wantText) || ref != "" {
				t.Errorf("Send = %q, %v; want an error containing %q", ref, err, c.wantText)
			}
			checkMethods(t, r.bot)
		})
	}

	t.Run("a file over the limit is a structured error", func(t *testing.T) {
		r := newRig(t, nil)
		_, err := r.adapter.Send(context.Background(), chat.Out{Chat: "1000", Files: []string{tooBig}})
		var tooLarge *chat.FileTooLargeError
		if !errors.As(err, &tooLarge) || tooLarge.Limit != 50_000_000 {
			t.Errorf("Send returned %v, want a FileTooLargeError with the 50 MB limit", err)
		}
	})
}

func TestSendSaysWhichFileFailedAfterTheText(t *testing.T) {
	r := newRig(t, nil)
	r.bot.on("sendDocument", func(int, apiCall) answer {
		return refuse(http.StatusForbidden, "Forbidden: bot was blocked by the user")
	})
	one, two := writeFile(t, "one.txt", "1"), writeFile(t, "two.txt", "2")

	ref, err := r.adapter.Send(context.Background(), chat.Out{Chat: "1000", Text: "two files", Files: []string{one, two}})
	if ref != "1000:501" {
		t.Errorf("ref = %q, want the ref of the text that did go out", ref)
	}
	if err == nil || !strings.Contains(err.Error(), "one.txt") || !strings.Contains(err.Error(), "bot was blocked by the user") {
		t.Errorf("error = %v, want the file's name and Telegram's reason", err)
	}
	checkMethods(t, r.bot, "sendMessage", "sendDocument")
}

func TestEdit(t *testing.T) {
	const notModified = "Bad Request: message is not modified: specified new message content and reply markup are exactly the same as a current content and reply markup of the message"
	base := map[string]string{
		"chat_id": "-100500", "message_id": "42", "text": "step <b>2</b> of 3",
		"parse_mode": "HTML", "link_preview_options": noPreview,
	}
	withButtons := maps.Clone(base)
	withButtons["reply_markup"] = twoButtons

	cases := []struct {
		name     string
		out      chat.Out
		answer   answer
		wantArgs map[string]string
		wantErr  string
	}{
		{name: "text", out: chat.Out{Text: "step **2** of 3"}, wantArgs: base},
		{name: "text and buttons", out: chat.Out{Text: "step **2** of 3", Replies: buttons}, wantArgs: withButtons},
		{
			// Chat and files of the Out play no part in an edit.
			name:     "other fields are ignored",
			out:      chat.Out{Chat: "1000", Text: "step **2** of 3", Files: []string{"/nonexistent"}, Silent: true},
			wantArgs: base,
		},
		{
			name:     "nothing changed",
			out:      chat.Out{Text: "step **2** of 3"},
			answer:   refuse(http.StatusBadRequest, notModified),
			wantArgs: base,
		},
		{
			name:     "refused",
			out:      chat.Out{Text: "step **2** of 3"},
			answer:   refuse(http.StatusBadRequest, "Bad Request: message to edit not found"),
			wantArgs: base,
			wantErr:  "telegram editMessageText: Bad Request: message to edit not found",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, nil)
			r.bot.on("editMessageText", func(int, apiCall) answer { return c.answer })

			err := r.adapter.Edit(context.Background(), "-100500:42", c.out)
			if (c.wantErr == "" && err != nil) || (c.wantErr != "" && (err == nil || err.Error() != c.wantErr)) {
				t.Errorf("Edit returned %v, want %q", err, c.wantErr)
			}
			checkMethods(t, r.bot, "editMessageText")
			checkArgs(t, r.bot.callsTo("editMessageText")[0], c.wantArgs)
		})
	}
}

func TestEditOfAFileChangesItsCaption(t *testing.T) {
	r := newRig(t, nil)
	r.bot.on("editMessageText", func(int, apiCall) answer {
		return refuse(http.StatusBadRequest, "Bad Request: there is no text in the message to edit")
	})

	if err := r.adapter.Edit(context.Background(), "-100500:42", chat.Out{Text: "the *final* report", Replies: buttons}); err != nil {
		t.Fatalf("Edit: %v", err)
	}
	checkMethods(t, r.bot, "editMessageText", "editMessageCaption")
	checkArgs(t, r.bot.callsTo("editMessageCaption")[0], map[string]string{
		"chat_id": "-100500", "message_id": "42", "caption": "the <i>final</i> report",
		"parse_mode": "HTML", "reply_markup": twoButtons,
	})
}

func TestEditRefusesWhatCannotBeEdited(t *testing.T) {
	cases := []struct {
		name     string
		ref      chat.Ref
		out      chat.Out
		wantText string
	}{
		{"a ref it did not make", "msg-42", chat.Out{Text: "hi"}, "not a message ref"},
		{"no text", "1000:42", chat.Out{}, "no text"},
		{"a bad reply", "1000:42", chat.Out{Text: "hi", Replies: []chat.Reply{{ID: "open"}}}, "has no label"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, nil)
			err := r.adapter.Edit(context.Background(), c.ref, c.out)
			if err == nil || !strings.Contains(err.Error(), c.wantText) {
				t.Errorf("Edit returned %v, want an error containing %q", err, c.wantText)
			}
			checkMethods(t, r.bot)
		})
	}
}

func TestOpenChat(t *testing.T) {
	forumMessage := func(updateID int) string {
		return messageUpdate(updateID, ownerID, forumChat, 100+updateID, `"text":"in the forum"`)
	}
	otherForumMessage := func(updateID int) string {
		return messageUpdate(updateID, ownerID, `"chat":{"id":-100900,"type":"supergroup","title":"Other","is_forum":true}`, 100+updateID, `"text":"in the other forum"`)
	}
	cases := []struct {
		name      string
		updates   []string // what the owner wrote before, in order
		wantErr   error
		wantPlace string
	}{
		{name: "nothing from the owner yet", wantErr: ErrNoHomeChat},
		{name: "the owner only wrote directly", updates: []string{textUpdate(1, "hi")}, wantErr: ErrHomeNotForum},
		{name: "the owner wrote in a forum", updates: []string{forumMessage(1)}, wantPlace: "-100500:77"},
		{name: "a direct message after the forum", updates: []string{forumMessage(1), textUpdate(2, "hi")}, wantPlace: "-100500:77"},
		{name: "a forum after a direct message", updates: []string{textUpdate(1, "hi"), forumMessage(2)}, wantPlace: "-100500:77"},
		{name: "the most recent of two forums", updates: []string{forumMessage(1), otherForumMessage(2)}, wantPlace: "-100900:77"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, nil)
			s := run(t, r.adapter)
			for _, update := range c.updates {
				r.bot.push(update)
				s.next()
			}
			s.stop()

			// OpenChat must work the same before and after a restart.
			adapters := map[string]*Adapter{"same adapter": r.adapter, "after a restart": r.connect(t, r.bot.server.URL)}
			for which, adapter := range adapters {
				topic, err := adapter.OpenChat(context.Background(), "Bridge")
				if topic != c.wantPlace || !errors.Is(err, c.wantErr) {
					t.Errorf("%s: OpenChat = %q, %v; want %q, %v", which, topic, err, c.wantPlace, c.wantErr)
				}
			}
			calls := r.bot.callsTo("createForumTopic")
			if c.wantErr != nil {
				if len(calls) != 0 {
					t.Errorf("createForumTopic was called without a forum to call it in: %+v", calls)
				}
				return
			}
			chatID, _, _ := strings.Cut(c.wantPlace, ":")
			checkArgs(t, calls[0], map[string]string{"chat_id": chatID, "name": "Bridge"})
		})
	}
}

func TestOpenChatErrorsSayWhatIsMissing(t *testing.T) {
	for err, want := range map[error]string{
		ErrNoHomeChat:   "the home chat is not known yet",
		ErrHomeNotForum: "the home chat is not a forum",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q does not say %q", err, want)
		}
	}
}

func TestOpenChatRemembersTheNameItGave(t *testing.T) {
	r := newRig(t, nil)
	s := run(t, r.adapter)
	r.bot.push(messageUpdate(1, ownerID, forumChat, 101, `"text":"hello"`))
	s.next()

	topic, err := r.adapter.OpenChat(context.Background(), "Bridge")
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	// Telegram does not tell the bot about a topic the bot itself made.
	r.bot.push(messageUpdate(2, ownerID, forumChat, 102, `"message_thread_id":77,"is_topic_message":true,"text":"in the new topic"`))
	if event := s.next(); event.Chat != topic || event.ChatName != "Bridge" {
		t.Errorf("the message arrived in %q named %q, want %q named Bridge", event.Chat, event.ChatName, topic)
	}
}

func TestOpenChatReportsTelegramsRefusal(t *testing.T) {
	r := newRig(t, nil)
	r.state.Set(keyHome, `{"chat_id":-100500,"forum":true}`)
	adapter := r.connect(t, r.bot.server.URL)
	r.bot.on("createForumTopic", func(int, apiCall) answer {
		return refuse(http.StatusBadRequest, "Bad Request: not enough rights to create a topic")
	})

	topic, err := adapter.OpenChat(context.Background(), "Bridge")
	if topic != "" || err == nil || !strings.Contains(err.Error(), "not enough rights to create a topic") {
		t.Errorf("OpenChat = %q, %v; want Telegram's reason", topic, err)
	}
}

func TestCaps(t *testing.T) {
	r := newRig(t, nil)
	want := chat.Caps{Replies: true, MaxText: 4096, MaxSendFile: 50_000_000, MaxReceiveFile: 20_000_000}
	got := r.adapter.Caps()
	// Telegram counts text in UTF-16 units: an emoji weighs two.
	if length := got.Length("a😀é"); length != 4 {
		t.Errorf("Caps().Length counts %d units in a😀é, want 4", length)
	}
	got.TextUnits = nil
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Caps = %+v, want %+v", got, want)
	}
	if r.adapter.Name() != "telegram" {
		t.Errorf("Name = %q", r.adapter.Name())
	}
	if every := r.adapter.EditInterval(); every != 3*time.Second {
		t.Errorf("EditInterval = %s, want Telegram's 3s", every)
	}
}

// The owner's config.yaml keeps its owner_ids under channels.telegram; the
// adapter reads them, and refuses keys it does not have.
func TestParseSettingsReadsTheOwnerIDsOfConfigYAML(t *testing.T) {
	settings, err := ParseSettings(map[string]any{"owner_ids": []any{42, 43}})
	if err != nil || !reflect.DeepEqual(settings.OwnerIDs, []int64{42, 43}) {
		t.Errorf("ParseSettings = %+v, %v; want owners 42 and 43", settings, err)
	}
	for _, c := range []struct {
		name string
		raw  map[string]any
		want string
	}{
		{"no owners", nil, "no owner ids"},
		{"owner id zero", map[string]any{"owner_ids": []any{0}}, "owner id 0"},
		{"not numbers", map[string]any{"owner_ids": "me"}, "owner_ids"},
		{"an unknown key", map[string]any{"owner_ids": []any{42}, "primary": true}, "primary"},
	} {
		if _, err := ParseSettings(c.raw); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: ParseSettings = %v, want an error naming %q", c.name, err, c.want)
		}
	}
}

func TestNewChecksItsOptions(t *testing.T) {
	valid := func() Options {
		return Options{Token: testToken, OwnerIDs: []int64{ownerID}, InboxDir: t.TempDir()}
	}
	cases := []struct {
		name     string
		change   func(*Options)
		wantText string
	}{
		{"valid", func(*Options) {}, ""},
		{"no token", func(o *Options) { o.Token = "" }, "token is missing or malformed"},
		{"token that would change the URL", func(o *Options) { o.Token = "123:abc/../x" }, "token is missing or malformed"},
		{"token with a line break", func(o *Options) { o.Token = testToken + "\n" }, "token is missing or malformed"},
		{"no owners", func(o *Options) { o.OwnerIDs = nil }, "no owner ids"},
		{"owner id zero", func(o *Options) { o.OwnerIDs = []int64{ownerID, 0} }, "owner id 0"},
		{"no inbox", func(o *Options) { o.InboxDir = "" }, "no inbox directory"},
		{"bad address", func(o *Options) { o.BaseURL = "not a url" }, "not a usable API address"},
		{"address with a trailing slash", func(o *Options) { o.BaseURL = "https://example.com/" }, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			opts := valid()
			c.change(&opts)
			adapter, err := New(opts)
			switch {
			case c.wantText == "" && (err != nil || adapter == nil):
				t.Errorf("New failed: %v", err)
			case c.wantText != "" && (err == nil || !strings.Contains(err.Error(), c.wantText)):
				t.Errorf("New returned %v, want an error containing %q", err, c.wantText)
			}
			if err != nil && opts.Token != "" && strings.Contains(err.Error(), opts.Token) {
				t.Errorf("the error contains the token: %v", err)
			}
		})
	}
}

func TestSendSaysWhenTheTopicWasDeletedOrClosed(t *testing.T) {
	r := newRig(t, nil)
	r.bot.on("sendMessage", func(int, apiCall) answer {
		return refuse(http.StatusBadRequest, "Bad Request: message thread not found")
	})
	if _, err := r.adapter.Send(context.Background(), chat.Out{Chat: "-100500:7", Text: "the digest"}); !errors.Is(err, chat.ErrChatGone) {
		t.Errorf("Send to a deleted topic = %v, want chat.ErrChatGone", err)
	}
	// A closed topic, or one the bot lacks the right to post in, is still
	// there: the hub posts elsewhere and keeps it.
	for _, refusal := range []string{"Bad Request: TOPIC_CLOSED", "Bad Request: not enough rights to send text messages to the chat"} {
		r.bot.on("sendMessage", func(int, apiCall) answer { return refuse(http.StatusBadRequest, refusal) })
		if _, err := r.adapter.Send(context.Background(), chat.Out{Chat: "-100500:7", Text: "the digest"}); !errors.Is(err, chat.ErrChatClosed) {
			t.Errorf("Send refused with %q = %v, want chat.ErrChatClosed", refusal, err)
		}
	}
	// Any other refusal is not taken for a deleted topic.
	r.bot.on("sendMessage", func(int, apiCall) answer {
		return refuse(http.StatusBadRequest, "Bad Request: chat not found")
	})
	if _, err := r.adapter.Send(context.Background(), chat.Out{Chat: "-100500:7", Text: "the digest"}); err == nil || errors.Is(err, chat.ErrChatGone) {
		t.Errorf("Send refused for another reason = %v", err)
	}
}
