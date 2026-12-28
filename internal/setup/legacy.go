package setup

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func legacyRootEntry(host string) string {
	return "import { attachRoot } from './native.mjs';\n\nexport default function agentaRoot(api) {\n    attachRoot(api, '" + host + "');\n}\n"
}

func oldRootEntry(home, host string) (string, fileEdit, error) {
	base := os.Getenv("PI_CODING_AGENT_DIR")
	if host == "omp" {
		config := os.Getenv("PI_CONFIG_DIR")
		if config == "" {
			config = ".omp"
		}
		if !filepath.IsAbs(config) {
			config = filepath.Join(home, config)
		}
		profile, found := os.LookupEnv("OMP_PROFILE")
		if !found {
			profile = os.Getenv("PI_PROFILE")
		}
		if profile != "" && profile != "default" {
			if strings.ContainsAny(profile, "/"+string(rune(92))) || profile == "." || profile == ".." {
				return "", fileEdit{}, fmt.Errorf("invalid OMP profile %q", profile)
			}
			base = filepath.Join(config, "profiles", profile, "agent")
		} else if base == "" {
			base = filepath.Join(config, "agent")
		}
	}
	if base == "" {
		base = filepath.Join(home, ".pi", "agent")
	}
	if !filepath.IsAbs(base) {
		return "", fileEdit{}, fmt.Errorf("%s agent directory must be absolute", host)
	}
	path := filepath.Join(base, "extensions", "agenta", "index.ts")
	before, info, err := readConfig(path)
	if err != nil {
		return "", fileEdit{}, err
	}
	if info != nil && !bytes.Equal(before, []byte(legacyRootEntry(host))) {
		return "", fileEdit{}, fmt.Errorf("remove or rename the customized %s before installing the Agenta plugin", path)
	}
	return path, fileEdit{before: before, info: info}, nil
}

func removeOldRootEntry(path string, edit fileEdit) error {
	if edit.info == nil {
		return nil
	}
	current, info, err := readConfig(path)
	if err != nil || info == nil {
		return err
	}
	if !os.SameFile(info, edit.info) || !bytes.Equal(current, edit.before) {
		return fmt.Errorf("%s changed during setup. Retry with the client closed", path)
	}
	return os.Remove(path)
}
