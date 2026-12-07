package memory

import (
	"context"
	"errors"
	"time"
)

// Settings are memory's limits, from /etc/claw/memory/config.yaml over
// these defaults (package settings). The file etc/memory/config.yaml lists
// them with what each does.
type Settings struct {
	// Shown bounds what every task is shown of memory.
	Shown struct {
		// IndexChars bounds the index of topics in every task's background.
		IndexChars int `yaml:"index_chars"`
		// ChatTopicChars bounds the chat's own topic in its background.
		ChatTopicChars int `yaml:"chat_topic_chars"`
		// RecallTopicChars bounds one recalled topic, and RecallChars all
		// of them together.
		RecallTopicChars int `yaml:"recall_topic_chars"`
		RecallChars      int `yaml:"recall_chars"`
		// RecallLeast is the room below which no further topic is
		// recalled: a topic cut to a few lines misleads more than it helps.
		RecallLeast int `yaml:"recall_least"`
	} `yaml:"shown"`
	// Owner bounds "The owner", at the top of every task, and what is
	// learned about them.
	Owner struct {
		ProfileChars     int `yaml:"profile_chars"`
		PreferencesChars int `yaml:"preferences_chars"`
		// Topics is how many of the topics that come up most it names.
		Topics int `yaml:"topics" min:"0"`
		// LearnedEntries bounds what one task teaches about the owner.
		LearnedEntries int `yaml:"learned_entries"`
		// MessagesKept and MessagesShown are the log of when the owner
		// writes: how much is kept, and how much the model is shown.
		MessagesKept  int `yaml:"messages_kept"`
		MessagesShown int `yaml:"messages_shown"`
		// MessageChars bounds one message as the model is shown it.
		MessageChars int `yaml:"message_chars"`
	} `yaml:"owner"`
	Search struct {
		Default int `yaml:"default"`
		Most    int `yaml:"most"`
		// RankedRows bounds the rows read to rank topics for a recall.
		RankedRows int `yaml:"ranked_rows"`
		// SomeWordsShare is how well, against the best, a topic holding
		// only some of the words must match to be recalled.
		SomeWordsShare float64 `yaml:"some_words_share" max:"1"`
		// TitleWeight is how much more a match on a topic's title or
		// description counts than one in its entries.
		TitleWeight float64 `yaml:"title_weight"`
	} `yaml:"search"`
	// Tools bounds what the agent's tools take and return.
	Tools struct {
		// FactChars keeps an entry a short fact: anything longer is a
		// document and belongs in a file or the library.
		FactChars int `yaml:"fact_chars"`
		// ForgetMost is how many entries one forget may delete: a request
		// that matches more is too vague to be carried out safely.
		ForgetMost int `yaml:"forget_most"`
		// ForgetShown bounds the list shown when a forget is too vague.
		ForgetShown int `yaml:"forget_shown"`
		// ReadChars caps what read returns, so a long topic cannot flood
		// the context.
		ReadChars int `yaml:"read_chars"`
		// TopicsListedChars bounds the topic names quoted in an error.
		TopicsListedChars int `yaml:"topics_listed_chars"`
	} `yaml:"tools"`
	Topics struct {
		// MostKB is far above what a topic of short entries reaches; a
		// larger file is not read as a topic.
		MostKB int `yaml:"most_kb"`
		// TitleChars and DescriptionChars bound how a topic is named when
		// it is organised, so the index shown to every task stays small.
		TitleChars       int `yaml:"title_chars"`
		DescriptionChars int `yaml:"description_chars"`
	} `yaml:"topics"`
	// Keep is what is filed from a task's turns before they are
	// summarised away, and from the owner's feedback.
	Keep struct {
		// LeastChars is the shortest stretch of turns worth a question.
		LeastChars int `yaml:"least_chars"`
		// Entries bounds what one stretch of turns adds.
		Entries int `yaml:"entries"`
		// IndexChars bounds the index of topics the question shows.
		IndexChars int `yaml:"index_chars"`
		// FeedbackShown is how much recent feedback of the same kind is
		// shown with the new one, and FeedbackKept how much is kept.
		FeedbackShown int `yaml:"feedback_shown" min:"0"`
		FeedbackKept  int `yaml:"feedback_kept"`
		NoteChars     int `yaml:"note_chars"`
		GoalChars     int `yaml:"goal_chars"`
	} `yaml:"keep"`
	// Organise is the pass that files what was saved into topics.
	Organise struct {
		// ShownChars bounds the entries one question shows; what does not
		// fit waits for a later pass.
		ShownChars int `yaml:"shown_chars"`
		// IndexChars bounds the index of other topics it shows.
		IndexChars int `yaml:"index_chars"`
		// AnswerTokens leaves room for a plan that names every entry.
		AnswerTokens int `yaml:"answer_tokens"`
		// AfterTask is how many questions the pass after a task may ask.
		AfterTask int `yaml:"after_task"`
		// Tidy bounds a pass over every topic.
		Tidy int `yaml:"tidy"`
		// TidyEvery is how often, at most, every topic is tidied, when
		// Claw is idle.
		TidyEvery time.Duration `yaml:"tidy_every" min:"1h"`
	} `yaml:"organise"`
	// Overview is /memory.
	Overview struct {
		Recent     int `yaml:"recent"`
		Topics     int `yaml:"topics"`
		RecentDays int `yaml:"recent_days"`
	} `yaml:"overview"`
}

// Check holds what depends on more than one value.
func (s Settings) Check() error {
	switch {
	case s.Search.Default > s.Search.Most:
		return errors.New("search.default is more than search.most")
	case s.Shown.RecallTopicChars > s.Shown.RecallChars:
		return errors.New("shown.recall_topic_chars is more than shown.recall_chars")
	case s.Owner.MessagesShown > s.Owner.MessagesKept:
		return errors.New("owner.messages_shown is more than owner.messages_kept")
	case s.Keep.FeedbackShown > s.Keep.FeedbackKept:
		return errors.New("keep.feedback_shown is more than keep.feedback_kept")
	}
	return nil
}

// Defaults are the settings without a file.
func Defaults() Settings {
	var s Settings
	s.Shown.IndexChars, s.Shown.ChatTopicChars = 4000, 6000
	s.Shown.RecallTopicChars, s.Shown.RecallChars, s.Shown.RecallLeast = 4000, 12000, 400
	s.Owner.ProfileChars, s.Owner.PreferencesChars, s.Owner.Topics = 1200, 2000, 6
	s.Owner.LearnedEntries, s.Owner.MessagesKept, s.Owner.MessagesShown, s.Owner.MessageChars = 4, 120, 40, 600
	s.Search.Default, s.Search.Most, s.Search.RankedRows = 8, 30, 500
	s.Search.SomeWordsShare, s.Search.TitleWeight = 0.4, 2
	s.Tools.FactChars, s.Tools.ForgetMost, s.Tools.ForgetShown = 1000, 5, 15
	s.Tools.ReadChars, s.Tools.TopicsListedChars = 8000, 600
	s.Topics.MostKB, s.Topics.TitleChars, s.Topics.DescriptionChars = 4096, 80, 240
	s.Keep.LeastChars, s.Keep.Entries, s.Keep.IndexChars = 400, 8, 4000
	s.Keep.FeedbackShown, s.Keep.FeedbackKept, s.Keep.NoteChars, s.Keep.GoalChars = 5, 30, 1500, 300
	s.Organise.ShownChars, s.Organise.IndexChars, s.Organise.AnswerTokens = 16000, 6000, 8000
	s.Organise.AfterTask, s.Organise.Tidy, s.Organise.TidyEvery = 1, 12, 7*24*time.Hour
	s.Overview.Recent, s.Overview.Topics, s.Overview.RecentDays = 12, 40, 30
	return s
}

// topicBytes is the largest file read as a topic.
func (s Settings) topicBytes() int64 { return int64(s.Topics.MostKB) << 10 }

// limits returns the settings in force.
func (m *Memory) limits() Settings {
	if m.config == nil {
		return Defaults()
	}
	return m.config.Get()
}

// Health implements contract.HealthReporter: a settings file that is not
// used.
func (m *Memory) Health(context.Context) []string {
	if m.config == nil {
		return nil
	}
	return m.config.Health()
}
