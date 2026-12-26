package rex

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/tenfyzhong/agenta/internal/paths"
)

func configuredRexExecutable() (string, error) {
	dir, err := paths.ConfigDir()
	if err != nil {
		return "", fmt.Errorf("locate the Agenta config directory: %w", err)
	}
	path := filepath.Join(dir, "config.json")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read Agenta config %q: %w", path, err)
	}
	bin, err := decodeRexExecutableConfig(data)
	if err != nil {
		return "", fmt.Errorf("parse Agenta config %q: %w", path, err)
	}
	return bin, nil
}

func decodeRexExecutableConfig(data []byte) (string, error) {
	if !utf8.Valid(data) {
		return "", errors.New("expected UTF-8")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	opening, err := decoder.Token()
	if err != nil {
		return "", err
	}
	if opening != json.Delim('{') {
		return "", errors.New("expected a JSON object")
	}
	var bin string
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return "", err
		}
		if key != "rex_bin" {
			return "", fmt.Errorf("unknown field %q", key)
		}
		if bin != "" {
			return "", errors.New("duplicate field rex_bin")
		}
		var path *string
		if err := decoder.Decode(&path); err != nil {
			return "", fmt.Errorf("decode rex_bin: %w", err)
		}
		if path == nil || !filepath.IsAbs(*path) || strings.ContainsRune(*path, 0) {
			return "", errors.New("rex_bin must be a string containing an absolute path without NUL bytes")
		}
		bin = *path
	}
	if _, err := decoder.Token(); err != nil {
		return "", err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return "", errors.New("expected exactly one JSON object")
	}
	return bin, nil
}
