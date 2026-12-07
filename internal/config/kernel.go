package config

// KernelSettings are the kernel's own limits: /etc/claw/kernel/config.yaml
// over KernelDefaults, read by package settings like a module's settings
// file, and read again whenever it changes. They are not in config.yaml,
// which stays small. The file etc/kernel/config.yaml lists every key with
// what it does.
//
// The packages that use them take a func returning them (Settings in their
// options); a nil func means the defaults (KernelSettingsOf).
type KernelSettings struct {
	Guard GuardSettings `yaml:"guard"`
	Tools ToolSettings  `yaml:"tools"`
	Tasks TaskSettings  `yaml:"tasks"`
}

// GuardSettings are what the classifier is shown.
type GuardSettings struct {
	// RecentCalls is how many of the task's earlier allowed calls to the
	// same ability the classifier sees for a call that carries secrets.
	RecentCalls int `yaml:"recent_calls"`
	// RecentCallBytes is how much of the arguments of each earlier call
	// it sees, those and the calls blocked in the task. The audit log
	// keeps 2000 bytes of a call's arguments, so more shows nothing more.
	RecentCallBytes int `yaml:"recent_call_bytes" max:"2000"`
	// QuestionBytes bounds the question, as JSON, the classifier is given
	// whole; a call over it is blocked unread, not asked about, and the
	// agent told to make it smaller.
	QuestionBytes int `yaml:"question_bytes"`
}

// ToolSettings are what one tool result may hold.
type ToolSettings struct {
	// ListItems caps a JSON list in a result, and Images the images kept
	// from one result.
	ListItems int `yaml:"list_items"`
	Images    int `yaml:"images"`
	// ReadLines is how many lines files.read returns when the call names
	// no number, ReadKB the most text, in KiB, it returns at once, and
	// ListEntries the entries files.list shows.
	ReadLines   int `yaml:"read_lines"`
	ReadKB      int `yaml:"read_kb"`
	ListEntries int `yaml:"list_entries"`
}

// TaskSettings are how a task runs and ends.
type TaskSettings struct {
	// CutOffs is how many answers in a row may reach the model's output
	// limit before the task, or a worker, gives up.
	CutOffs int `yaml:"cut_offs"`
	// ResultCalls is how many of a task's calls, newest first, are read
	// for the account under its result and for the result check.
	ResultCalls int `yaml:"result_calls"`
	// ResultCheckChars is how much of a result the result check reads; it
	// reads a third of that of the request.
	ResultCheckChars int `yaml:"result_check_chars"`
	// CompactionMemoryChars is how much of the turns about to be
	// summarised away the modules are handed (memory files facts from
	// them); past it the oldest are left out.
	CompactionMemoryChars int `yaml:"compaction_memory_chars"`
	// WorkFolderDays is how long a task's work folder in a box is kept
	// after nothing in it changed.
	WorkFolderDays int `yaml:"work_folder_days"`
}

// KernelDefaults are the kernel's settings without a file.
func KernelDefaults() KernelSettings {
	return KernelSettings{
		Guard: GuardSettings{RecentCalls: 5, RecentCallBytes: 500, QuestionBytes: 300_000},
		Tools: ToolSettings{ListItems: 50, Images: 4, ReadLines: 400, ReadKB: 256, ListEntries: 200},
		Tasks: TaskSettings{CutOffs: 3, ResultCalls: 500, ResultCheckChars: 6000, CompactionMemoryChars: 24000,
			WorkFolderDays: 14},
	}
}

// KernelSettingsOf returns what get returns, or the defaults when get is
// nil: how a package reads the settings it was given.
func KernelSettingsOf(get func() KernelSettings) KernelSettings {
	if get == nil {
		return KernelDefaults()
	}
	return get()
}
