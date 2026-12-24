package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"strings"
	"time"
)

type Index struct {
	Version int
	Updated int64
	Roots   []string
	Songs   map[string]Song
}

func indexFilePath(dataDir string) string {
	return path.Join(dataDir, "index.json")
}

func newIndex() Index {
	return Index{Version: 1, Updated: int64(time.Now().Unix()), Songs: map[string]Song{}, Roots: []string{}}
}

func loadIndex(dataDir string) (Index, error) {
	idx := newIndex()
	p := indexFilePath(dataDir)
	b, err := os.ReadFile(p)
	if err != nil {
		if isNotFound(err) {
			return idx, nil
		}
		return idx, err
	}
	var got Index
	err = json.Unmarshal(b, &got)
	if err != nil {
		return idx, err
	}
	if got.Version == 0 {
		got.Version = 1
	}
	if got.Songs == nil {
		got.Songs = map[string]Song{}
	}
	if got.Roots == nil {
		got.Roots = []string{}
	}
	return got, nil
}

func saveIndex(dataDir string, idx Index) error {
	// SQLite is the source of truth; legacy index.json writing is intentionally
	// disabled because serializing 19k+ songs with lyrics on every scan/edit is slow.
	return nil
}

func isNotFound(err error) bool {
	s := fmt.Sprintf("%v", err)
	return strings.Contains(s, "not found") || strings.Contains(s, "No such file") || strings.Contains(s, "file not found")
}
