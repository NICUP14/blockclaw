package memory

// An entry the tidy drops as stale is archived, not deleted: it moves to
// its topic's archive, a topic file of the same name in the folder
// archive/, under its section with the day it was archived.
//
//	# Contacts
//
//	## People (archived 2026-12-05)
//	- Ana's phone is 555 0101 <!-- person; 2026-09-30; task 3 -->
//
// An archive is no topic: no task is shown it, it is not in the index of
// topics, not recalled, not organised. memory.search finds its entries,
// under archive/<topic>, so that one the tidy should have kept can be
// saved again; memory.forget deletes them; /memory counts them.

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"

	"blockclaw/internal/textutil"
)

// archiveDir is the archives' folder in the topics folder.
const archiveDir = "archive"

// archiveOf names a topic's archive as a path in the topics folder, the
// way the index and the tools name it.
func archiveOf(name string) string { return archiveDir + "/" + name }

// isArchive reports whether a name is an archive's.
func isArchive(name string) bool { return strings.HasPrefix(name, archiveDir+"/") }

// validName accepts a topic's name or its archive's.
func validName(name string) bool {
	if rest, ok := strings.CutPrefix(name, archiveDir+"/"); ok {
		return validTopicName(rest)
	}
	return validTopicName(name)
}

// archiveHeading is the heading of a section's entries archived on day.
// The section's own heading is cut so that the day always fits.
func archiveHeading(section, day string) string {
	suffix := "(archived " + day + ")"
	if section == "" {
		return suffix
	}
	return textutil.Clip(section, maxHeadingChars-len(suffix)-1) + " " + suffix
}

// archiveStamps lists the archives on disk, by archiveOf name, as
// topicStamps lists the topics. Without the folder there are none.
func archiveStamps(root *os.Root) (map[string]stamp, error) {
	info, err := root.Lstat(archiveDir)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && !info.IsDir()) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	archive, err := root.OpenRoot(archiveDir)
	if err != nil {
		return nil, err
	}
	defer archive.Close()
	found, err := topicStamps(archive)
	if err != nil {
		return nil, err
	}
	stamps := make(map[string]stamp, len(found))
	for name, s := range found {
		stamps[archiveOf(name)] = s
	}
	return stamps, nil
}

// allStamps lists the topics and the archives on disk.
func allStamps(root *os.Root) (map[string]stamp, error) {
	stamps, err := topicStamps(root)
	if err != nil {
		return nil, err
	}
	archives, err := archiveStamps(root)
	for name, s := range archives {
		stamps[name] = s
	}
	return stamps, err
}

// allArchivesIn reads every archive, in name order.
func (m *Memory) allArchivesIn(root *os.Root) ([]*topic, error) {
	stamps, err := archiveStamps(root)
	if err != nil {
		return nil, err
	}
	var archives []*topic
	for _, name := range slices.Sorted(maps.Keys(stamps)) {
		t, err := m.loadTopicIn(root, name)
		if err != nil {
			if isProblem(err) {
				continue
			}
			return nil, err
		}
		archives = append(archives, t)
	}
	return archives, nil
}

// archive adds entries dropped from their topic to its archive, under
// their section and today. An entry archived before is moved to today.
func archive(into *topic, from *topic, entries []ref, today string) {
	if into.title == "" {
		into.title = from.displayTitle()
	}
	for _, r := range entries {
		into.remove(r.entry)
		into.add(archiveHeading(r.section, today), r.entry)
	}
}
