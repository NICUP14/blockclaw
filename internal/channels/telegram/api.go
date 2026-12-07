package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// maxReplyBytes bounds how much of an API answer is read. The largest real
// one is a batch of a hundred updates, far below this.
const maxReplyBytes = 16 << 20

// params are the arguments of one Bot API call, by their API names.
type params map[string]any

// envelope is the wrapper Telegram puts around every answer.
type envelope struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	Description string          `json:"description"`
	Parameters  struct {
		RetryAfter int `json:"retry_after"`
	} `json:"parameters"`
}

// apiError is a call that reached Telegram and was refused.
type apiError struct {
	method      string
	status      int    // HTTP status, which Telegram also uses as its error code
	description string // Telegram's own words, such as "Bad Request: chat not found"
	retryAfter  time.Duration
}

func (e *apiError) Error() string { return "telegram " + e.method + ": " + e.description }

// refused reports whether err is Telegram refusing a call with one of the
// given HTTP statuses.
func refused(err error, statuses ...int) bool {
	var failed *apiError
	return errors.As(err, &failed) && slices.Contains(statuses, failed.status)
}

// refusedBecause reports whether err is Telegram refusing a call with a
// description that contains reason. Telegram has no finer error codes than
// the HTTP status, so its wording is the only way to tell two 400s apart.
func refusedBecause(err error, reason string) bool {
	var failed *apiError
	return errors.As(err, &failed) && strings.Contains(strings.ToLower(failed.description), reason)
}

// transportError is a call that failed on the way. Its text is safe to log:
// see redact.
type transportError struct {
	text  string
	cause error
}

func (e *transportError) Error() string { return e.text }
func (e *transportError) Unwrap() error { return e.cause }

// redact makes an error from net/http safe to return and to log. Such an
// error quotes the request URL, and the URL contains the bot token, so the
// URL is cut away and the token is replaced wherever else it might show.
// The cause stays reachable for errors.Is, which is how a cancelled context
// is still recognised.
func (a *Adapter) redact(method string, err error) error {
	var withURL *url.Error
	if errors.As(err, &withURL) {
		err = withURL.Err
	}
	text := strings.ReplaceAll(err.Error(), a.token, "[token]")
	return &transportError{text: "telegram " + method + ": " + text, cause: err}
}

func (a *Adapter) methodURL(method string) string {
	return a.baseURL + "/bot" + a.token + "/" + method
}

// fileURL is where the content of a received file is fetched, given the
// path that getFile returned for it.
func (a *Adapter) fileURL(filePath string) string {
	segments := strings.Split(filePath, "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	return a.baseURL + "/file/bot" + a.token + "/" + strings.Join(segments, "/")
}

// payload is the body of a request in a form that can be sent more than
// once: again after a rate limit, and again by net/http when a connection
// that sat idle turns out to be closed.
type payload struct {
	contentType string
	length      int64
	open        func() (io.ReadCloser, error)
}

// call runs one Bot API method with JSON arguments and decodes the result
// into result, which may be nil.
func (a *Adapter) call(ctx context.Context, method string, args params, result any) error {
	return a.callWithin(ctx, callTimeout, method, args, result)
}

func (a *Adapter) callWithin(ctx context.Context, timeout time.Duration, method string, args params, result any) error {
	encoded, err := json.Marshal(args)
	if err != nil {
		return fmt.Errorf("telegram %s: encoding the request: %w", method, err)
	}
	body := payload{
		contentType: "application/json",
		length:      int64(len(encoded)),
		open:        func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(encoded)), nil },
	}
	return a.perform(ctx, timeout, method, body, result)
}

// upload runs one Bot API method as a multipart form that carries a file
// from disk. The file is streamed, not read into memory.
func (a *Adapter) upload(ctx context.Context, method string, args params, fileField, path string, result any) error {
	fields, err := formFields(args)
	if err != nil {
		return fmt.Errorf("telegram %s: encoding the request: %w", method, err)
	}
	body, err := filePayload(fields, fileField, path)
	if err != nil {
		return err
	}
	return a.perform(ctx, transferTimeout, method, body, result)
}

// perform makes the request and, when Telegram answers that the bot is
// sending too fast, waits as long as it asks and tries once more.
func (a *Adapter) perform(ctx context.Context, timeout time.Duration, method string, body payload, result any) error {
	err := a.attempt(ctx, timeout, method, body, result)
	var limited *apiError
	if !errors.As(err, &limited) || limited.status != http.StatusTooManyRequests {
		return err
	}
	a.log.Warn("telegram: rate limited, waiting before one retry", "method", method, "wait", limited.retryAfter.String())
	if err := a.sleep(ctx, limited.retryAfter); err != nil {
		return err
	}
	return a.attempt(ctx, timeout, method, body, result)
}

func (a *Adapter) attempt(ctx context.Context, timeout time.Duration, method string, body payload, result any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	content, err := body.open()
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, a.methodURL(method), content)
	if err != nil {
		content.Close()
		return a.redact(method, err)
	}
	request.ContentLength = body.length
	request.GetBody = body.open
	request.Header.Set("Content-Type", body.contentType)

	response, err := a.client.Do(request)
	if err != nil {
		return a.redact(method, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxReplyBytes))
	if err != nil {
		return a.redact(method, err)
	}
	return decodeReply(method, response.StatusCode, raw, result)
}

// decodeReply turns Telegram's answer into the result or an apiError.
func decodeReply(method string, status int, raw []byte, result any) error {
	var reply envelope
	if err := json.Unmarshal(raw, &reply); err != nil {
		// Not Telegram's JSON: a proxy or a gateway answered instead.
		return &apiError{method: method, status: status, description: "unexpected answer, HTTP " + http.StatusText(status)}
	}
	if !reply.OK {
		failed := &apiError{method: method, status: status, description: reply.Description}
		if failed.description == "" {
			failed.description = "HTTP " + http.StatusText(status)
		}
		if status == http.StatusTooManyRequests {
			// Telegram always names the wait; a second is a safe guess
			// for a proxy that does not.
			failed.retryAfter = max(time.Duration(reply.Parameters.RetryAfter)*time.Second, time.Second)
		}
		return failed
	}
	if result == nil {
		return nil
	}
	if err := json.Unmarshal(reply.Result, result); err != nil {
		return fmt.Errorf("telegram %s: unexpected result: %w", method, err)
	}
	return nil
}

// errOverLimit means a download was larger than the caller allowed.
var errOverLimit = errors.New("the file is larger than the limit")

// download copies the content of a received file to w and returns how many
// bytes that was. It stops with errOverLimit once more than limit bytes
// have arrived.
func (a *Adapter) download(ctx context.Context, filePath string, w io.Writer, limit int64) (int64, error) {
	const what = "file download"
	ctx, cancel := context.WithTimeout(ctx, transferTimeout)
	defer cancel()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, a.fileURL(filePath), nil)
	if err != nil {
		return 0, a.redact(what, err)
	}
	response, err := a.client.Do(request)
	if err != nil {
		return 0, a.redact(what, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return 0, &apiError{method: what, status: response.StatusCode, description: "HTTP " + http.StatusText(response.StatusCode)}
	}
	copied, err := io.Copy(w, io.LimitReader(response.Body, limit+1))
	if err != nil {
		return copied, a.redact(what, err)
	}
	if copied > limit {
		return copied, errOverLimit
	}
	return copied, nil
}

// formField is one text field of a multipart form.
type formField struct{ name, value string }

// formFields converts call arguments to form fields. Telegram wants a
// nested value, such as a keyboard, as JSON text inside its field.
func formFields(args params) ([]formField, error) {
	names := make([]string, 0, len(args))
	for name := range args {
		names = append(names, name)
	}
	slices.Sort(names)

	fields := make([]formField, 0, len(names))
	for _, name := range names {
		if text, ok := args[name].(string); ok {
			fields = append(fields, formField{name, text})
			continue
		}
		encoded, err := json.Marshal(args[name])
		if err != nil {
			return nil, err
		}
		fields = append(fields, formField{name, string(encoded)})
	}
	return fields, nil
}

// openFile is a multipart form being read, together with the file inside
// it that has to be closed afterwards.
type openFile struct {
	io.Reader
	io.Closer
}

// filePayload builds a form of text fields followed by one file. Only the
// frame around the file is held in memory: the form is written once without
// the file's content and then cut at the place where the content belongs.
func filePayload(fields []formField, fileField, path string) (payload, error) {
	name := filepath.Base(path)
	info, err := os.Stat(path)
	if err != nil {
		return payload{}, fmt.Errorf("cannot send %s: %w", name, err)
	}

	// Writing a form into a buffer cannot fail, so the errors of the
	// multipart writer are not checked.
	var frame bytes.Buffer
	form := multipart.NewWriter(&frame)
	for _, field := range fields {
		form.WriteField(field.name, field.value)
	}
	form.CreateFormFile(fileField, name)
	contentStart := frame.Len()
	form.Close()
	before, after := frame.Bytes()[:contentStart], frame.Bytes()[contentStart:]

	open := func() (io.ReadCloser, error) {
		file, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("cannot send %s: %w", name, err)
		}
		// The length is announced up front, so the content is capped at
		// the size measured above in case the file grows meanwhile.
		content := io.LimitReader(file, info.Size())
		return openFile{io.MultiReader(bytes.NewReader(before), content, bytes.NewReader(after)), file}, nil
	}
	return payload{
		contentType: form.FormDataContentType(),
		length:      int64(len(before)) + info.Size() + int64(len(after)),
		open:        open,
	}, nil
}

// sleep waits for d, or less when ctx ends first.
func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
