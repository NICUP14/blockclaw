package telegram

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"blockclaw/internal/chat"
)

// deadAddress returns the address of a server that is no longer there, so
// that every request to it fails on the way.
func deadAddress() string {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	return server.URL
}

func TestNetworkErrorsNeverContainTheToken(t *testing.T) {
	r := newRig(t, nil)
	r.state.Set(keyHome, `{"chat_id":-100500,"forum":true}`) // lets OpenChat reach the network
	address := deadAddress()
	adapter := r.connect(t, address)
	file := writeFile(t, "a.txt", "content")
	ctx := context.Background()

	// The premise of this test: net/http quotes the URL, token and all.
	_, raw := http.Post(adapter.methodURL("getMe"), "application/json", nil)
	if raw == nil || !strings.Contains(raw.Error(), testToken) {
		t.Fatalf("expected a raw network error that quotes the token, got %v", raw)
	}

	failures := map[string]error{}
	_, failures["Send"] = adapter.Send(ctx, chat.Out{Chat: "1000", Text: "hi"})
	_, failures["Send with a file"] = adapter.Send(ctx, chat.Out{Chat: "1000", Files: []string{file}})
	failures["Edit"] = adapter.Edit(ctx, "1000:42", chat.Out{Text: "hi"})
	_, failures["OpenChat"] = adapter.OpenChat(ctx, "Bridge")
	_, failures["download"] = adapter.download(ctx, "documents/doc1", io.Discard, 10)

	for what, err := range failures {
		if err == nil {
			t.Errorf("%s succeeded against a dead server", what)
			continue
		}
		for _, text := range []string{err.Error(), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err)} {
			if strings.Contains(text, testToken) || strings.Contains(text, "TEST-secret") {
				t.Errorf("%s: the error contains the token: %s", what, text)
			}
		}
		if !strings.HasPrefix(err.Error(), "telegram ") {
			t.Errorf("%s: the error does not say where it comes from: %v", what, err)
		}
	}

	// Run logs the same kind of failure instead of returning it.
	retrying := make(chan struct{}, 1)
	adapter.sleep = func(ctx context.Context, _ time.Duration) error {
		select {
		case retrying <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return ctx.Err()
	}
	s := run(t, adapter)
	select {
	case <-retrying:
	case <-time.After(patience):
		t.Fatal("Run did not get to its first retry")
	}
	if err := s.stop(); !errors.Is(err, context.Canceled) {
		t.Errorf("Run returned %v, want context.Canceled", err)
	}
	logs := r.logs.String()
	if !strings.Contains(logs, "polling failed") {
		t.Errorf("the failed poll was not logged:\n%s", logs)
	}
	if strings.Contains(logs, testToken) || strings.Contains(logs, "TEST-secret") {
		t.Errorf("the log contains the token:\n%s", logs)
	}
}

func TestACancelledCallIsStillRecognisable(t *testing.T) {
	r := newRig(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := r.adapter.Send(ctx, chat.Out{Chat: "1000", Text: "hi"})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Send returned %v, want an error that is context.Canceled", err)
	}
	if strings.Contains(err.Error(), testToken) {
		t.Errorf("the error contains the token: %v", err)
	}
}

func TestAPIErrorsCarryTelegramsDescription(t *testing.T) {
	cases := []struct {
		name   string
		answer answer
		want   string
	}{
		{"refusal", refuse(http.StatusBadRequest, "Bad Request: chat not found"), "telegram sendMessage: Bad Request: chat not found"},
		{"refusal without words", answer{http.StatusForbidden, `{"ok":false}`}, "telegram sendMessage: HTTP Forbidden"},
		{"answer from something else", answer{http.StatusBadGateway, "<html>502</html>"}, "telegram sendMessage: unexpected answer, HTTP Bad Gateway"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, nil)
			r.bot.on("sendMessage", func(int, apiCall) answer { return c.answer })
			_, err := r.adapter.Send(context.Background(), chat.Out{Chat: "1000", Text: "hi"})
			if err == nil || err.Error() != c.want {
				t.Errorf("Send returned %v, want %q", err, c.want)
			}
		})
	}
}

func TestRateLimitIsWaitedOutAndTheCallRepeatedOnce(t *testing.T) {
	cases := []struct {
		name      string
		limited   int // how many calls in a row Telegram turns away
		wantCalls int
		wantErr   string
	}{
		{name: "limited once", limited: 1, wantCalls: 2},
		{name: "limited twice", limited: 2, wantCalls: 2, wantErr: "Too Many Requests: retry after 7"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, nil)
			limit := func(nth int, _ apiCall) answer {
				if nth <= c.limited {
					return slowDown(7)
				}
				return answer{}
			}
			r.bot.on("sendMessage", limit)
			r.bot.on("sendDocument", limit)
			file := writeFile(t, "a.txt", "content")

			sends := map[string]chat.Out{
				"sendMessage":  {Chat: "1000", Text: "hi"},
				"sendDocument": {Chat: "1000", Files: []string{file}},
			}
			for method, out := range sends {
				_, err := r.adapter.Send(context.Background(), out)
				if (c.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.wantErr)) {
					t.Errorf("%s: Send returned %v, want %q", method, err, c.wantErr)
				}
				calls := r.bot.callsTo(method)
				if len(calls) != c.wantCalls {
					t.Fatalf("%s was called %d times, want %d", method, len(calls), c.wantCalls)
				}
				// The second attempt must be the whole request again, file included.
				if calls[1].fileContent != calls[0].fileContent || calls[1].args["chat_id"] != "1000" {
					t.Errorf("%s: the retry sent %+v, the first attempt %+v", method, calls[1], calls[0])
				}
			}
			if waits := r.waits.all(); !slices.Equal(waits, []time.Duration{7 * time.Second, 7 * time.Second}) {
				t.Errorf("the adapter waited %v, want 7s before each of the two retries", waits)
			}
		})
	}
}

func TestRateLimitWaitEndsWithTheContext(t *testing.T) {
	r := newRig(t, nil)
	r.bot.on("sendMessage", func(int, apiCall) answer { return slowDown(3600) })
	ctx, cancel := context.WithCancel(context.Background())
	r.adapter.sleep = func(ctx context.Context, d time.Duration) error {
		cancel() // the caller gives up during the hour Telegram asked for
		return sleep(ctx, d)
	}

	_, err := r.adapter.Send(ctx, chat.Out{Chat: "1000", Text: "hi"})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Send returned %v, want context.Canceled", err)
	}
	if got := len(r.bot.callsTo("sendMessage")); got != 1 {
		t.Errorf("sendMessage was called %d times, want no retry after the context ended", got)
	}
}

func TestSleep(t *testing.T) {
	if err := sleep(context.Background(), time.Millisecond); err != nil {
		t.Errorf("sleep returned %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sleep(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Errorf("sleep with a cancelled context returned %v", err)
	}
}
