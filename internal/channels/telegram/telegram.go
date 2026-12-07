// Package telegram is the Telegram adapter of the chat layer.
//
// It talks to the Telegram Bot API over plain HTTPS: updates arrive by long
// polling, and every message the kernel sends is one or more API calls. A
// Claw chat is a forum topic, so a supergroup with topics enabled gives
// the owner one chat per project; a direct chat with the bot is a single
// Claw chat without topics.
//
// Only the owner is heard, by Telegram user id, in any chat the bot is in.
// An update from any other Telegram user is dropped and logged with the
// sender's and the chat's id, never with what was written.
//
// The bot token is part of every request URL. Errors and log lines from this
// package never contain it.
package telegram

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"blockclaw/internal/chat"

	"gopkg.in/yaml.v3"
)

// Limits of the Bot API. Telegram states them in megabytes without saying
// which kind; they are read here as 1000-based, the smaller of the two
// readings, which is also how chat.FormatSize prints them.
const (
	megabyte = 1000 * 1000

	maxText        = 4096          // UTF-16 units in one message
	maxCaption     = 1024          // UTF-16 units under a photo or document
	maxSendFile    = 50 * megabyte // multipart upload by a bot
	maxSendPhoto   = 10 * megabyte // above this an image must go as a document
	maxReceiveFile = 20 * megabyte // download through getFile
	maxActionID    = 64            // bytes of callback_data on a button
)

const (
	defaultBaseURL = "https://api.telegram.org"

	// pollTimeout is how long Telegram holds a getUpdates call open when
	// nothing happens. pollSlack is how much longer the adapter waits for
	// the answer before it gives the connection up as dead.
	pollTimeout = 50 * time.Second
	pollSlack   = 15 * time.Second

	// callTimeout bounds every ordinary API call. transferTimeout bounds an
	// upload or a download, which moves up to 50 MB and may sit on a slow
	// line.
	callTimeout     = 60 * time.Second
	transferTimeout = 10 * time.Minute

	// Polling is retried after a failure with a delay that doubles from
	// backoffMin up to backoffMax.
	backoffMin = time.Second
	backoffMax = time.Minute

	// editInterval is the shortest time between two edits of a message.
	// Telegram limits how often a message may change.
	editInterval = 3 * time.Second
)

// Settings are the adapter's own keys under channels.telegram in
// config.yaml.
type Settings struct {
	// OwnerIDs are the owner's Telegram user ids. Updates from anyone else
	// are dropped.
	OwnerIDs []int64 `yaml:"owner_ids"`
}

// ParseSettings reads and checks the adapter's keys, as config.yaml holds
// them (config.Channel.Settings).
func ParseSettings(raw map[string]any) (Settings, error) {
	var settings Settings
	encoded, err := yaml.Marshal(raw)
	if err != nil {
		return Settings{}, fmt.Errorf("telegram: %w", err)
	}
	decoder := yaml.NewDecoder(bytes.NewReader(encoded))
	decoder.KnownFields(true)
	if err := decoder.Decode(&settings); err != nil && !errors.Is(err, io.EOF) {
		// The line numbers are of the copy decoded here, not of config.yaml.
		message := yamlNoise.ReplaceAllString(err.Error(), "")
		return Settings{}, fmt.Errorf("telegram: %s; its keys are token and owner_ids, a list of Telegram user ids", strings.ReplaceAll(message, "\n", "; "))
	}
	return settings, checkOwners(settings.OwnerIDs)
}

// yamlNoise is what a decoding error says that would mislead here.
var yamlNoise = regexp.MustCompile(`yaml: unmarshal errors:\n\s*|yaml: |line \d+: | in type telegram\.Settings`)

// checkOwners refuses owner ids that let nobody in.
func checkOwners(ids []int64) error {
	if len(ids) == 0 {
		return errors.New("telegram: no owner ids are set, so nobody could talk to the bot; put your Telegram user id under owner_ids")
	}
	for _, id := range ids {
		if id <= 0 {
			return fmt.Errorf("telegram: owner id %d is not a Telegram user id", id)
		}
	}
	return nil
}

// Options configures the adapter.
type Options struct {
	// Token is the bot token from BotFather.
	Token string
	// OwnerIDs are the owner's Telegram user ids. Updates from anyone else
	// are dropped.
	OwnerIDs []int64
	// InboxDir is where received files are saved. It lies inside the
	// workspace, so that every tool sees a file under the same path.
	InboxDir string
	// State keeps the little the adapter must remember across restarts.
	// With nil it is kept in memory and lost on exit.
	State State
	// BaseURL is the API root, "https://api.telegram.org" by default. Tests
	// point it at a fake.
	BaseURL string
	// Client makes the HTTP requests. It must not carry a Timeout shorter
	// than a long poll (about a minute); the adapter sets its own deadline
	// on every call.
	Client *http.Client
	// Logger receives the adapter's log lines; slog.Default() when nil.
	Logger *slog.Logger
}

// State persists the update offset and the home chat across restarts.
// *store.Core satisfies it. Get returns "" for a key that was never set.
type State interface {
	Get(key string) (string, error)
	Set(key, value string) error
}

// Adapter is a chat.Channel on Telegram. Its methods are safe to call from
// several goroutines; Run is meant to be running in exactly one.
type Adapter struct {
	token    string
	owners   map[int64]bool
	inboxDir string
	state    State
	baseURL  string
	client   *http.Client
	log      *slog.Logger

	// Timing. These are fields rather than constants only so that tests can
	// run without waiting.
	pollTimeout time.Duration
	backoffMin  time.Duration
	backoffMax  time.Duration
	sleep       func(ctx context.Context, d time.Duration) error

	// held is what is being gathered (gather.go). Only Run touches it.
	held *held

	// home is the chat OpenChat creates topics in. It is written by Run
	// and read by OpenChat, hence the lock.
	mu   sync.Mutex
	home homeChat
}

var (
	_ chat.Channel    = (*Adapter)(nil)
	_ chat.Editor     = (*Adapter)(nil)
	_ chat.ChatOpener = (*Adapter)(nil)
)

// validToken is the shape of a bot token: the bot's numeric id, a colon and
// a secret. The token becomes part of a URL path, so nothing else may pass.
var validToken = regexp.MustCompile(`^[0-9]+:[A-Za-z0-9_-]+$`)

// New checks the options and returns an adapter. It makes no network call:
// a wrong token shows when Run starts polling.
func New(opts Options) (*Adapter, error) {
	if !validToken.MatchString(opts.Token) {
		return nil, errors.New("telegram: the bot token is missing or malformed (expected <digits>:<letters>)")
	}
	if err := checkOwners(opts.OwnerIDs); err != nil {
		return nil, err
	}
	owners := map[int64]bool{}
	for _, id := range opts.OwnerIDs {
		owners[id] = true
	}
	if opts.InboxDir == "" {
		return nil, errors.New("telegram: no inbox directory is set for received files")
	}
	baseURL := strings.TrimRight(opts.BaseURL, "/")
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	if parsed, err := url.Parse(baseURL); err != nil || parsed.Host == "" {
		return nil, fmt.Errorf("telegram: %q is not a usable API address", opts.BaseURL)
	}

	a := &Adapter{
		token:       opts.Token,
		owners:      owners,
		inboxDir:    opts.InboxDir,
		state:       opts.State,
		baseURL:     baseURL,
		client:      opts.Client,
		log:         opts.Logger,
		pollTimeout: pollTimeout,
		backoffMin:  backoffMin,
		backoffMax:  backoffMax,
		sleep:       sleep,
	}
	if a.state == nil {
		a.state = newMemoryState()
	}
	if a.client == nil {
		a.client = &http.Client{}
	}
	if a.log == nil {
		a.log = slog.Default()
	}
	home, err := a.loadHome()
	if err != nil {
		return nil, fmt.Errorf("telegram: reading saved state: %w", err)
	}
	a.home = home
	return a, nil
}

// Name returns "telegram", the adapter's name in config.yaml.
func (a *Adapter) Name() string { return "telegram" }

// Caps describes what Telegram can do.
func (a *Adapter) Caps() chat.Caps {
	return chat.Caps{
		Replies:        true,
		MaxText:        maxText,
		MaxSendFile:    maxSendFile,
		MaxReceiveFile: maxReceiveFile,
		// Telegram counts text in UTF-16 units: an emoji weighs two.
		TextUnits: utf16.RuneLen,
	}
}

// EditInterval implements chat.Editor.
func (a *Adapter) EditInterval() time.Duration { return editInterval }
