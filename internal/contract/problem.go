package contract

// Problem is something noticed going wrong, worth an issue. The
// kernel files it in the issue log.
type Problem struct {
	Kind     string // an issue kind such as "tool-failure" or "timeout"
	Where    string // the ability or box
	Summary  string
	Evidence string
	TaskID   int64
}
