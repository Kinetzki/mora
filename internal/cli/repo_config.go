package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"mora/internal/pathkey"
	"mora/internal/state"
)

// repoConfigName is the file a team commits to the repository's root. The
// host's hub reads it when the session starts and decides for everyone, so
// clones on different commits don't follow different rules.
const repoConfigName = ".mora.json"

const (
	maxRepoConfigBytes = 64 << 10
	maxSharedPatterns  = 200
)

type repoConfig struct {
	// Shared adds to state.DefaultShared; "!pattern" takes files out again.
	Shared []string `json:"shared"`
}

// sharedFiles returns the patterns of files nobody can hold, and how many of
// them the repository's own file added.
func sharedFiles(root string) (patterns pathkey.Patterns, own int, err error) {
	cfg, err := readRepoConfig(filepath.Join(root, repoConfigName))
	if err != nil {
		return nil, 0, fmt.Errorf("%s: %w", repoConfigName, err)
	}
	if len(cfg.Shared) > maxSharedPatterns {
		return nil, 0, fmt.Errorf("%s: %d shared patterns, more than the %d allowed", repoConfigName, len(cfg.Shared), maxSharedPatterns)
	}
	patterns, err = pathkey.ParsePatterns(slices.Concat(state.DefaultShared, cfg.Shared)...)
	if err != nil {
		return nil, 0, fmt.Errorf("%s: %w", repoConfigName, err)
	}
	return patterns, len(cfg.Shared), nil
}

// readRepoConfig is strict: with a misspelt field ignored, files would lock
// that the team believes are shared.
func readRepoConfig(path string) (repoConfig, error) {
	var cfg repoConfig
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxRepoConfigBytes+1))
	if err != nil {
		return cfg, err
	}
	if len(data) > maxRepoConfigBytes {
		return cfg, fmt.Errorf("larger than %d KB", maxRepoConfigBytes>>10)
	}
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")))) // Windows PowerShell 5.1 writes a BOM
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("%w; it should look like {\"shared\": [\"docs/CHANGELOG.md\", \"generated/\"]}", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return cfg, errors.New("there is more text after the JSON object")
	}
	return cfg, nil
}
