package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"blockclaw/internal/chat"
)

const (
	testToken = "123456:TEST-secret_token"

	ownerID    = 1000
	strangerID = 666
	forumID    = -100500

	// The chats the tests talk in, as they appear inside an update.
	directChat = `"chat":{"id":1000,"type":"private"}`
	forumChat  = `"chat":{"id":-100500,"type":"supergroup","title":"Projects","is_forum":true}`

	testDate = 1764500000

	// patience is how long a test waits for something that should happen
	// at once. It only matters when a test is about to fail.
	patience = 10 * time.Second
)

// apiCall is one request the fake Bot API received. Arguments are kept as
// text whichever way they came: a string as it is, anything else as JSON.
// That is also how a multipart form carries them.
type apiCall struct {
	method string
	args   map[string]string
	// For a multipart upload: the form field, name and content of the file.
	fileField, fileName, fileContent string
}

// answer is what a test makes the fake API reply. The zero value means
// "answer as Telegram would for a call that works".
type answer struct {
	status int
	body   string
}

// refuse is Telegram's error answer.
func refuse(status int, description string) answer {
	return answer{status, fmt.Sprintf(`{"ok":false,"error_code":%d,"description":%q}`, status, description)}
}

// slowDown is Telegram's answer to a bot that sends too fast.
func slowDown(seconds int) answer {
	return answer{http.StatusTooManyRequests, fmt.Sprintf(
		`{"ok":false,"error_code":429,"description":"Too Many Requests: retry after %d","parameters":{"retry_after":%d}}`, seconds, seconds)}
}

// fakeBot is a stand-in for the Telegram Bot API. It records every call,
// hands out scripted updates and serves files.
type fakeBot struct {
	t      *testing.T
	server *httptest.Server

	mu       sync.Mutex
	calls    []apiCall
	scripted map[string]func(nth int, call apiCall) answer
	files    map[string]string // file_path -> content
	fileCode int               // status for downloads, 200 when zero
	lastID   int

	batches chan string   // results for getUpdates, each a JSON array
	changed chan struct{} // poked whenever a call is recorded
}

func newFakeBot(t *testing.T) *fakeBot {
	t.Helper()
	bot := &fakeBot{
		t:        t,
		scripted: map[string]func(int, apiCall) answer{},
		files:    map[string]string{},
		lastID:   500,
		batches:  make(chan string, 16),
		changed:  make(chan struct{}, 1),
	}
	bot.server = httptest.NewServer(http.HandlerFunc(bot.serve))
	t.Cleanup(bot.server.Close)
	return bot
}

// on scripts the answers to one method. nth counts that method's calls
// from 1.
func (bot *fakeBot) on(method string, reply func(nth int, call apiCall) answer) {
	bot.mu.Lock()
	defer bot.mu.Unlock()
	bot.scripted[method] = reply
}

// push queues updates as the result of one getUpdates call.
func (bot *fakeBot) push(updates ...string) {
	bot.batches <- "[" + strings.Join(updates, ",") + "]"
}

func (bot *fakeBot) serve(w http.ResponseWriter, r *http.Request) {
	if path, ok := strings.CutPrefix(r.URL.Path, "/file/bot"+testToken+"/"); ok {
		bot.serveFile(w, path)
		return
	}
	method, ok := strings.CutPrefix(r.URL.Path, "/bot"+testToken+"/")
	if !ok {
		writeAnswer(w, refuse(http.StatusUnauthorized, "Unauthorized"))
		return
	}
	call := bot.read(r, method)

	bot.mu.Lock()
	bot.calls = append(bot.calls, call)
	nth := 0
	for _, earlier := range bot.calls {
		if earlier.method == method {
			nth++
		}
	}
	reply := bot.scripted[method]
	bot.mu.Unlock()
	select {
	case bot.changed <- struct{}{}:
	default:
	}

	if reply != nil {
		if scripted := reply(nth, call); scripted.status != 0 {
			writeAnswer(w, scripted)
			return
		}
	}
	if method == "getUpdates" {
		// A long poll: answer when there is something, or with nothing
		// once its timeout is over. What is queued already always comes,
		// even when the timeout is 0.
		seconds, _ := strconv.Atoi(call.args["timeout"])
		select {
		case batch := <-bot.batches:
			writeAnswer(w, answer{http.StatusOK, `{"ok":true,"result":` + batch + `}`})
			return
		default:
		}
		select {
		case batch := <-bot.batches:
			writeAnswer(w, answer{http.StatusOK, `{"ok":true,"result":` + batch + `}`})
		case <-time.After(time.Duration(seconds) * time.Second):
			writeAnswer(w, answer{http.StatusOK, `{"ok":true,"result":[]}`})
		case <-r.Context().Done():
		}
		return
	}
	writeAnswer(w, answer{http.StatusOK, `{"ok":true,"result":` + bot.result(call) + `}`})
}

// result is what Telegram returns from a successful call.
func (bot *fakeBot) result(call apiCall) string {
	switch call.method {
	case "sendMessage", "sendDocument", "sendPhoto":
		bot.mu.Lock()
		defer bot.mu.Unlock()
		bot.lastID++
		return fmt.Sprintf(`{"message_id":%d,"chat":{"id":%s}}`, bot.lastID, call.args["chat_id"])
	case "createForumTopic":
		return fmt.Sprintf(`{"message_thread_id":77,"name":%q}`, call.args["name"])
	case "getFile":
		return fmt.Sprintf(`{"file_id":%q,"file_path":"documents/%s"}`, call.args["file_id"], call.args["file_id"])
	}
	return "true"
}

func (bot *fakeBot) serveFile(w http.ResponseWriter, path string) {
	bot.mu.Lock()
	content, found := bot.files[path]
	status := bot.fileCode
	bot.mu.Unlock()
	switch {
	case status != 0:
		w.WriteHeader(status)
	case !found:
		w.WriteHeader(http.StatusNotFound)
	default:
		io.WriteString(w, content)
	}
}

// read decodes a request the way Telegram accepts it: JSON or a form.
func (bot *fakeBot) read(r *http.Request, method string) apiCall {
	call := apiCall{method: method, args: map[string]string{}}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		if err := r.ParseMultipartForm(64 << 20); err != nil {
			bot.t.Errorf("%s: the form cannot be read: %v", method, err)
			return call
		}
		for name, values := range r.MultipartForm.Value {
			call.args[name] = values[0]
		}
		for field, headers := range r.MultipartForm.File {
			file, _ := headers[0].Open()
			content, _ := io.ReadAll(file)
			file.Close()
			call.fileField, call.fileName, call.fileContent = field, headers[0].Filename, string(content)
		}
		return call
	}

	var args map[string]json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&args); err != nil {
		bot.t.Errorf("%s: the body is not JSON: %v", method, err)
		return call
	}
	for name, raw := range args {
		var text string
		if json.Unmarshal(raw, &text) == nil {
			call.args[name] = text
			continue
		}
		var compact bytes.Buffer
		json.Compact(&compact, raw)
		call.args[name] = compact.String()
	}
	return call
}

func writeAnswer(w http.ResponseWriter, a answer) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(a.status)
	io.WriteString(w, a.body)
}

// callsTo returns the calls made to one method so far, in order.
func (bot *fakeBot) callsTo(method string) []apiCall {
	bot.mu.Lock()
	defer bot.mu.Unlock()
	var calls []apiCall
	for _, call := range bot.calls {
		if call.method == method {
			calls = append(calls, call)
		}
	}
	return calls
}

// checks counts the getUpdates calls that asked not to wait.
func (bot *fakeBot) checks() int {
	n := 0
	for _, call := range bot.callsTo("getUpdates") {
		if call.args["timeout"] == "0" {
			n++
		}
	}
	return n
}

// methods lists every call so far by method name, getUpdates left out.
func (bot *fakeBot) methods() []string {
	bot.mu.Lock()
	defer bot.mu.Unlock()
	var names []string
	for _, call := range bot.calls {
		if call.method != "getUpdates" {
			names = append(names, call.method)
		}
	}
	return names
}

// await blocks until a method has been called n times and returns that call.
func (bot *fakeBot) await(method string, n int) apiCall {
	bot.t.Helper()
	deadline := time.After(patience)
	for {
		if calls := bot.callsTo(method); len(calls) >= n {
			return calls[n-1]
		}
		select {
		case <-bot.changed:
		case <-deadline:
			bot.t.Fatalf("%s was not called %d times", method, n)
		}
	}
}

// logBuffer collects log output from several goroutines.
type logBuffer struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

// waitLog records the waits the adapter asks for and never actually waits.
type waitLog struct {
	mu    sync.Mutex
	waits []time.Duration
}

func (w *waitLog) sleep(ctx context.Context, d time.Duration) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.waits = append(w.waits, d)
	return ctx.Err()
}

func (w *waitLog) all() []time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]time.Duration(nil), w.waits...)
}

// rig is an adapter wired to a fake Bot API.
type rig struct {
	bot     *fakeBot
	adapter *Adapter
	state   State
	inbox   string
	logs    *logBuffer
	waits   *waitLog
}

// newRig builds an adapter talking to a fresh fake API. A nil state gives
// the rig one of its own.
func newRig(t *testing.T, state State) *rig {
	t.Helper()
	if state == nil {
		state = newMemoryState()
	}
	r := &rig{bot: newFakeBot(t), state: state, inbox: t.TempDir(), logs: &logBuffer{}, waits: &waitLog{}}
	r.adapter = r.connect(t, r.bot.server.URL)
	return r
}

// connect makes an adapter for the rig's state that talks to baseURL.
func (r *rig) connect(t *testing.T, baseURL string) *Adapter {
	t.Helper()
	adapter, err := New(Options{
		Token:    testToken,
		OwnerIDs: []int64{ownerID},
		InboxDir: r.inbox,
		State:    r.state,
		BaseURL:  baseURL,
		Logger:   slog.New(slog.NewTextHandler(r.logs, nil)),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	adapter.sleep = r.waits.sleep
	return adapter
}

// session is an adapter's Run in progress.
type session struct {
	t        *testing.T
	events   chan chat.Event
	cancel   context.CancelFunc
	finished chan struct{} // closed when Run has returned
	err      error         // what Run returned
}

// run starts the adapter's Run. It is stopped when the test ends, if the
// test has not stopped it before.
func run(t *testing.T, adapter *Adapter) *session {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	s := &session{t: t, events: make(chan chat.Event, 16), cancel: cancel, finished: make(chan struct{})}
	go func() {
		s.err = adapter.Run(ctx, s.events)
		close(s.finished)
	}()
	t.Cleanup(func() { s.stop() })
	return s
}

// next returns the next event the adapter emits, and acknowledges it as
// the hub would once the kernel has taken it in.
func (s *session) next() chat.Event {
	s.t.Helper()
	select {
	case event := <-s.events:
		if event.Handled == nil {
			s.t.Fatal("the event carries no Handled, so the adapter could not know when to move on")
		}
		event.Handled()
		event.Handled = nil
		return event
	case <-time.After(patience):
		s.t.Fatal("no event arrived")
		return chat.Event{}
	}
}

// stop cancels Run and returns what it returned.
func (s *session) stop() error {
	s.cancel()
	return s.wait()
}

// wait returns what Run returned, without cancelling it.
func (s *session) wait() error {
	s.t.Helper()
	select {
	case <-s.finished:
		return s.err
	case <-time.After(patience):
		s.t.Fatal("Run did not return")
		return nil
	}
}

// messageUpdate builds a message update. fields are further members of the
// message, as raw JSON.
func messageUpdate(updateID int, sender int64, chat string, messageID int, fields string) string {
	if fields != "" {
		fields = "," + fields
	}
	return fmt.Sprintf(`{"update_id":%d,"message":{"message_id":%d,"from":{"id":%d},%s,"date":%d%s}}`,
		updateID, messageID, sender, chat, testDate, fields)
}

// textUpdate is a plain text message from the owner in a direct chat.
func textUpdate(updateID int, text string) string {
	return messageUpdate(updateID, ownerID, directChat, 100+updateID, fmt.Sprintf(`"text":%q`, text))
}
