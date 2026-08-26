package lock

import (
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

// Save writes a lock file. Comments from a hand-edited file are not preserved,
// so callers should only use this for files the review UI owns.
func Save(path string, f *File) error {
	if f.Version == 0 {
		f.Version = 1
	}
	body, err := yaml.Marshal(f)
	if err != nil {
		return fmt.Errorf("encode %s: %w", path, err)
	}

	header := "# scribe.lock - reviewed corrections\n" +
		"# Written by \"scribe review\". Human input outranks every other source.\n"
	if err := os.WriteFile(path, append([]byte(header), body...), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
