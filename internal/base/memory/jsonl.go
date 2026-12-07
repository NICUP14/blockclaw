package memory

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"
)

// readLines reads a file of one JSON value per line, oldest first. A line
// that cannot be read is skipped, and a missing file holds none.
func readLines[T any](path string) []T {
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	var all []T
	scanner := bufio.NewScanner(file)
	scanner.Buffer(nil, 1<<20)
	for scanner.Scan() {
		var value T
		if json.Unmarshal(scanner.Bytes(), &value) == nil {
			all = append(all, value)
		}
	}
	return all
}

// keepLines writes the latest kept values to path, one JSON value per
// line, replacing the file whole.
func keepLines[T any](path string, all []T, kept int) error {
	all = all[max(0, len(all)-kept):]
	var out strings.Builder
	for _, value := range all {
		line, _ := json.Marshal(value)
		out.Write(append(line, '\n'))
	}
	temporary := path + ".tmp"
	err := os.WriteFile(temporary, []byte(out.String()), 0o600)
	if err == nil {
		err = os.Rename(temporary, path)
	}
	return err
}
