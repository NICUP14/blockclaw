package memory

// The work the events leave for the module's thread (events.go) waits in a
// file in the module's private folder, one chore per line, oldest first.
// Nothing is kept only in memory and nothing is dropped, however much
// waits: a chore is only ever added, and the thread works the file off
// from the top.
//
//	[x] {"after_task":12,"ended":{…}}
//	[ ] {"idle":true}
//
// A line starts "[ ] " while its chore waits and "[x] " once it is done.
// The thread marks it by changing that one byte, after the work, so a
// chore that was being done when Claw stopped is done again at the next
// start. Done lines are the module's to clear: the file is emptied once
// nothing in it waits, and rewritten without them once they take more room
// than the waiting ones.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"blockclaw/internal/base/internal/atomicfile"
	"blockclaw/internal/contract"
	"blockclaw/internal/provider"
)

const (
	// choresFile is the file in the module's private folder.
	choresFile = "chores"
	// choresPerm keeps what the owner wrote, which some chores carry,
	// to the claw user.
	choresPerm  = 0o600
	waitingMark = "[ ] "
	doneMark    = 'x'
)

// chore is one piece of work for the module's thread, as its line holds it.
type chore struct {
	// AfterTask organises what the task of this id saved, and Ended, when
	// set, is how it ended, with what the owner wrote in it.
	AfterTask int64             `json:"after_task,omitempty"`
	Ended     *contract.TaskEnd `json:"ended,omitempty"`
	// Idle organises everything that waits, and tidies when it is due.
	Idle bool `json:"idle,omitempty"`
	// Compaction and Feedback, when set, are read for what to keep.
	Compaction *contract.Compaction `json:"compaction,omitempty"`
	Feedback   *contract.Feedback   `json:"feedback,omitempty"`
}

// queued is a waiting chore as the thread takes it: where its line starts
// in the file, and the chore, or why its line could not be read.
type queued struct {
	at     int
	chore  chore
	broken error
}

func (m *Memory) choresPath() string { return filepath.Join(m.host.Dir(), choresFile) }

// addChore appends a chore to the file. The caller holds mu.
func (m *Memory) addChore(c chore) error {
	encoded, err := json.Marshal(c)
	if err != nil {
		return err
	}
	line := append(append([]byte(waitingMark), encoded...), '\n')
	file, err := os.OpenFile(m.choresPath(), os.O_RDWR|os.O_CREATE|os.O_APPEND, choresPerm)
	if err != nil {
		return err
	}
	// A line a crash cut off ends here, so that this one stands on its own.
	if info, err := file.Stat(); err == nil && info.Size() > 0 {
		last := make([]byte, 1)
		if _, err := file.ReadAt(last, info.Size()-1); err == nil && last[0] != '\n' {
			line = append([]byte{'\n'}, line...)
		}
	}
	if _, err := file.Write(line); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}

// choreLine is one line of the file and where it starts.
type choreLine struct {
	at   int
	text []byte
}

// readChores reads the file's lines; a missing file has none.
func (m *Memory) readChores() ([]choreLine, error) {
	data, err := os.ReadFile(m.choresPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var lines []choreLine
	for at := 0; at < len(data); {
		end := bytes.IndexByte(data[at:], '\n')
		if end < 0 {
			end = len(data) - at
		}
		lines = append(lines, choreLine{at: at, text: data[at : at+end]})
		at += end + 1
	}
	return lines, nil
}

func (l choreLine) waiting() bool { return bytes.HasPrefix(l.text, []byte(waitingMark)) }

// nextChore returns the first chore that waits, if any. The caller holds
// mu.
func (m *Memory) nextChore() (queued, bool, error) {
	lines, err := m.readChores()
	if err != nil {
		return queued{}, false, err
	}
	for _, line := range lines {
		if !line.waiting() {
			continue
		}
		next := queued{at: line.at}
		if err := json.Unmarshal(line.text[len(waitingMark):], &next.chore); err != nil {
			next.broken = fmt.Errorf("line at byte %d of %s: %w", line.at, choresFile, err)
		}
		return next, true, nil
	}
	return queued{}, false, nil
}

// markDone marks a chore done, then clears the done lines when it is time.
// The caller holds mu.
func (m *Memory) markDone(done queued) error {
	file, err := os.OpenFile(m.choresPath(), os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	if _, err := file.WriteAt([]byte{doneMark}, int64(done.at)+1); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return m.clearDone()
}

// clearDone empties the file once nothing in it waits, and rewrites it
// with only the waiting lines once the done ones take more room. Each step
// leaves the file whole: a crash in between loses no waiting chore.
func (m *Memory) clearDone() error {
	lines, err := m.readChores()
	if err != nil {
		return err
	}
	var kept bytes.Buffer
	doneBytes := 0
	for _, line := range lines {
		if line.waiting() {
			kept.Write(line.text)
			kept.WriteByte('\n')
		} else {
			doneBytes += len(line.text) + 1
		}
	}
	switch {
	case kept.Len() == 0:
		return os.Truncate(m.choresPath(), 0)
	case doneBytes <= kept.Len():
		return nil
	}
	root, err := os.OpenRoot(m.host.Dir())
	if err != nil {
		return err
	}
	defer root.Close()
	return atomicfile.Write(root, choresFile, kept.Bytes(), choresPerm)
}

// unanswered reports whether err means that the model did not answer:
// Claw is stopping, no model is set, or none could be reached. The chore
// then waits for the next event. Any other failure is the chore's own,
// which asking again would only repeat.
func unanswered(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	var failure *provider.Error
	return ctx.Err() != nil || errors.Is(err, provider.ErrNoModel) ||
		(errors.As(err, &failure) && failure.Kind == provider.ErrTransient)
}
