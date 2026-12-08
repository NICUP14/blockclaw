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
	Tasks   TaskSettings    `yaml:"tasks"`
	Chats   ChatSettings    `yaml:"chats"`
	Catalog CatalogSettings `yaml:"catalog"`
}

// CatalogSettings are how a box's catalog and the list of skills show
// what they list.
type CatalogSettings struct {
	// DescriptionChars is the most of each description shown: a skill's,
	// an ability's, a tool's and its arguments', a resource's. Past it the
	// description is cut at a word.
	DescriptionChars int `yaml:"description_chars"`
}

// TaskSettings are how a task runs and ends.
type TaskSettings struct {
	// CutOffs is how many answers in a row may reach the model's output
	// limit before the task, or a worker, gives up.
	CutOffs int `yaml:"cut_offs"`
	// ShortSteps is how many steps a task may take and still be summed up
	// from its own goal and answer, without asking the model.
	ShortSteps int `yaml:"short_steps"`
	// WorkFolderDays is how long a task's work folder in a box is kept
	// after nothing in it changed.
	WorkFolderDays int `yaml:"work_folder_days"`
}

// ChatSettings are how a chat's rolling summary is kept.
type ChatSettings struct {
	// CompactAboveChars is the size of a chat's summary above which it is
	// rewritten more compactly when Claw is idle.
	CompactAboveChars int `yaml:"compact_above_chars"`
}

// KernelDefaults are the kernel's settings without a file.
func KernelDefaults() KernelSettings {
	return KernelSettings{
		Tasks:   TaskSettings{CutOffs: 3, ShortSteps: 2, WorkFolderDays: 14},
		Chats:   ChatSettings{CompactAboveChars: 2400},
		Catalog: CatalogSettings{DescriptionChars: 300},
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
