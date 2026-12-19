package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The revert journal keeps the previous content of every file a local write replaced, on
// disk, so "undo that" still works after the pane closed. One file per write, newest last.

type revertRecord struct {
	DisplayPath string      `json:"display_path"`
	AbsPath     string      `json:"abs_path"`
	Existed     bool        `json:"existed"`
	PrevContent []byte      `json:"prev_content,omitempty"`
	PrevPerm    os.FileMode `json:"prev_perm"`
	At          time.Time   `json:"at"`
}

// journalDir is where the journal lives: the XDG state home, else ~/.local/state.
func journalDir() string {
	if override := strings.TrimSpace(os.Getenv("PANTHEON_REVERT_DIR")); override != "" {
		return override
	}
	base := strings.TrimSpace(os.Getenv("XDG_STATE_HOME"))
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return ""
		}
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, "pantheon", "revert")
}

// journalAppend writes one entry and returns the file that holds it.
func journalAppend(e LocalRevertEntry) string {
	dir := journalDir()
	if dir == "" {
		return ""
	}
	raw, err := json.Marshal(revertRecord{e.DisplayPath, e.AbsPath, e.Existed, e.PrevContent, e.PrevPerm, e.Timestamp})
	if err != nil || os.MkdirAll(dir, 0o700) != nil {
		return ""
	}
	path := filepath.Join(dir, strconv.FormatInt(time.Now().UnixNano(), 10)+".json")
	if os.WriteFile(path, raw, 0o600) != nil {
		return ""
	}
	journalTrim(dir)
	return path
}

// journalTrim keeps the newest localMaxRevertLen entries.
func journalTrim(dir string) {
	names := journalNames(dir)
	for len(names) > localMaxRevertLen {
		_ = os.Remove(filepath.Join(dir, names[0]))
		names = names[1:]
	}
}

func journalNames(dir string) []string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range ents {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names
}

// journalLoad reads the journal oldest first, with the file of each entry.
func journalLoad() (entries []LocalRevertEntry, files []string) {
	dir := journalDir()
	if dir == "" {
		return nil, nil
	}
	for _, name := range journalNames(dir) {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		var r revertRecord
		if err != nil || json.Unmarshal(raw, &r) != nil {
			continue
		}
		entries = append(entries, LocalRevertEntry{DisplayPath: r.DisplayPath, AbsPath: r.AbsPath, Existed: r.Existed, PrevContent: r.PrevContent, PrevPerm: r.PrevPerm, Timestamp: r.At})
		files = append(files, filepath.Join(dir, name))
	}
	return entries, files
}
