package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
)

func TestLoadCatalogWithoutFiles(t *testing.T) {
	global, project, root := catalogDirs(t)
	for _, dir := range []string{global, project} {
		if err := os.Remove(dir); err != nil {
			t.Fatal(err)
		}
	}
	got, err := LoadCatalog(root)
	if err != nil || len(got.Workers) != 0 || len(got.Roles) != 0 {
		t.Fatalf("LoadCatalog() = %#v, %v, want empty templates", got, err)
	}
}

func TestExampleTeam(t *testing.T) {
	_, project, root := catalogDirs(t)
	if err := os.CopyFS(project, os.DirFS("../../examples/team")); err != nil {
		t.Fatal(err)
	}
	c, err := LoadCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	for name, provider := range map[string]string{
		"architect": "claude", "backend": "codex", "frontend": "agy", "reviewer": "claude", "tester": "codex", "researcher": "agy",
	} {
		role := c.Roles[name]
		if len(role.Workers) == 0 || c.Workers[role.Workers[0]].Agent != provider {
			t.Errorf("unexpected %s candidate list %v", name, role.Workers)
		}
		if text, err := role.ReadInstructions(); err != nil || text == "" {
			t.Errorf("missing %s instructions: %v", name, err)
		}
	}
}

func TestLoadCatalogDiscoversRolesWhenInstructionsAreMissing(t *testing.T) {
	global, project, root := catalogDirs(t)
	writeCatalogFile(t, global, "config.toml", "[workers.dev]\nagent = 'codex'\n[roles.backend]\nworkers = ['dev']\ninstructions = 'missing.md'")
	writeCatalogFile(t, project, "config.toml", "[roles.frontend]\nworkers = ['dev']\ninstructions = 'ui.md'")
	writeCatalogFile(t, project, "ui.md", "Verify the UI.")
	got, err := LoadCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	if got.Workers["dev"].Agent != "codex" || got.Roles["backend"].Instructions != "missing.md" || got.Roles["frontend"].Instructions != "ui.md" {
		t.Fatalf("LoadCatalog() = %#v, want metadata for both roles and the worker", got)
	}
	if _, err := got.Roles["backend"].ReadInstructions(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ReadInstructions() error = %v, want missing instructions", err)
	}
	if text, err := got.Roles["frontend"].ReadInstructions(); err != nil || text != "Verify the UI." {
		t.Fatalf("ReadInstructions() = %q, %v, want local frontend instructions", text, err)
	}
}

func TestLoadCatalogMergesProjectEntries(t *testing.T) {
	global, project, root := catalogDirs(t)
	writeCatalogFile(t, global, "config.toml", `
dashboard = false
rex_bin = "/Applications/Rex Terminal/rex"

[workers.codex-dev]
agent = "codex"
model = "example-model"
effort = "high"
description = "Default backend worker"

[workers.gemini-ui]
agent = "agy"

[roles.backend]
workers = ["codex-dev"]
instructions = "roles/backend.md"
mode = "write"

[roles.frontend]
workers = ["gemini-ui", "codex-dev"]
instructions = "roles/frontend.md"
`)
	writeCatalogFile(t, global, "roles/backend.md", "Run the backend tests.\n")
	writeCatalogFile(t, global, "roles/frontend.md", "Verify browser behavior.\n")
	writeCatalogFile(t, project, "config.toml", `
[workers.codex-dev]
agent = "codex"
effort = "medium"

[roles.frontend]
workers = ["gemini-ui"]
instructions = "roles/frontend.md"
mode = "read"
description = "Project frontend review"
`)
	writeCatalogFile(t, project, "roles/frontend.md", "Use the component fixtures.\n")

	got, err := LoadCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	wantWorkers := map[string]Worker{
		"codex-dev": {Agent: "codex", Effort: "medium"},
		"gemini-ui": {Agent: "agy"},
	}
	if !reflect.DeepEqual(got.Workers, wantWorkers) {
		t.Errorf("LoadCatalog(project) workers = %#v, want %#v", got.Workers, wantWorkers)
	}
	for _, tc := range []struct {
		name, mode, description, path, text string
		workers                             []string
	}{
		{name: "backend", mode: "write", path: "roles/backend.md", text: "Run the backend tests.\n", workers: []string{"codex-dev"}},
		{name: "frontend", mode: "read", description: "Project frontend review", path: "roles/frontend.md", text: "Use the component fixtures.\n", workers: []string{"gemini-ui"}},
	} {
		role := got.Roles[tc.name]
		if role.Mode != tc.mode || role.Description != tc.description || role.Instructions != tc.path || !reflect.DeepEqual(role.Workers, tc.workers) {
			t.Errorf("LoadCatalog(project) role %q = %#v, want %#v", tc.name, role, tc)
		}
		if text, err := role.ReadInstructions(); err != nil || text != tc.text {
			t.Errorf("%s.ReadInstructions() = %q, %v, want %q", tc.name, text, err, tc.text)
		}
	}
	for _, globalOnly := range []string{"", t.TempDir()} {
		got, err = LoadCatalog(globalOnly)
		if err != nil {
			t.Fatal(err)
		}
		worker := Worker{Agent: "codex", Model: "example-model", Effort: "high", Description: "Default backend worker"}
		if got.Workers["codex-dev"] != worker || got.Roles["frontend"].Instructions != "roles/frontend.md" {
			t.Errorf("LoadCatalog(%q) did not preserve the global entries: %#v", globalOnly, got)
		}
		if text, err := got.Roles["frontend"].ReadInstructions(); err != nil || text != "Verify browser behavior.\n" {
			t.Errorf("ReadInstructions() = %q, %v, want global frontend instructions", text, err)
		}
	}
	wantSettings := Settings{RexBin: "/Applications/Rex Terminal/rex", DisableDashboard: true}
	if got, err := Load(); err != nil || got != wantSettings {
		t.Errorf("Load() = %+v, %v, want %+v", got, err, wantSettings)
	}
}

func TestLoadCatalogRequiresValidDefinitions(t *testing.T) {
	const codex = "[workers.dev]\nagent = 'codex'\n"
	for _, tc := range []struct {
		name, global, project, want string
	}{
		{name: "unknown global field", global: "port = 3000", want: "port"},
		{name: "project service settings", project: "daemon = { idle_timeout = '2s' }", want: "daemon"},
		{name: "workers must be a table", global: "workers = []", want: "workers"},
		{name: "roles must be a table", project: "roles = ''", want: "roles"},
		{name: "worker has unknown field", global: codex + "Model = 'value'", want: "Model"},
		{name: "role has unknown field", global: codex + "[roles.backend]\nworkers = ['dev']\ncommand = 'codex'", want: "command"},
		{name: "empty instruction path", global: codex + "[roles.backend]\nworkers = ['dev']\ninstructions = ''", want: "instructions"},
		{name: "worker field must be a string", global: codex + "model = 7", want: "model"},
		{name: "worker needs agent", global: "[workers.dev]\nmodel = 'value'", want: "agent"},
		{name: "worker description too large", global: codex + "description = '" + strings.Repeat("x", 2049) + "'", want: "2048"},
		{name: "worker provider must be supported", global: "[workers.dev]\nagent = 'gemini'", want: "gemini"},
		{name: "effort must be supported", global: codex + "effort = 'very-big'", want: "effort"},
		{name: "project cannot select profile", project: codex + "profile = 'local-account'", want: "profile"},
		{name: "invalid worker name", global: "[workers.'odd/name']\nagent = 'codex'", want: "odd/name"},
		{name: "invalid role name", global: codex + "[roles.'odd name']\nworkers = ['dev']", want: "odd name"},
		{name: "missing workers", global: codex + "[roles.backend]\nmode = 'read'", want: "workers"},
		{name: "empty workers", global: codex + "[roles.backend]\nworkers = []", want: "workers"},
		{name: "nonstring worker", global: codex + "[roles.backend]\nworkers = [1]", want: "workers"},
		{name: "unknown referenced worker", global: codex + "[roles.backend]\nworkers = ['missing']", want: "missing"},
		{name: "duplicate candidate", global: codex + "[roles.backend]\nworkers = ['dev', 'dev']", want: "duplicate"},
		{name: "too many candidates", global: codex + "[roles.backend]\nworkers = [" + strings.Repeat("'dev',", 129) + "]", want: "128"},
		{name: "role description too large", global: codex + "[roles.backend]\nworkers = ['dev']\ndescription = '" + strings.Repeat("x", 2049) + "'", want: "2048"},
		{name: "unknown mode", global: codex + "[roles.backend]\nworkers = ['dev']\nmode = 'superuser'", want: "mode"},
		{name: "duplicate worker name", global: codex + codex, want: "dev"},
		{name: "project can complete global references", global: "[roles.backend]\nworkers = ['dev']", project: codex},
	} {
		t.Run(tc.name, func(t *testing.T) {
			global, project, root := catalogDirs(t)
			if tc.global != "" {
				writeCatalogFile(t, global, "config.toml", tc.global)
			}
			if tc.project != "" {
				writeCatalogFile(t, project, "config.toml", tc.project)
			}
			_, err := LoadCatalog(root)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadCatalog() error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestReadInstructionsRestrictsFiles(t *testing.T) {
	for _, tc := range []struct {
		name, instructions, content, want string
		link                              bool
	}{
		{name: "absolute path", instructions: "/tmp/escaped.md", want: "relative"},
		{name: "outside config directory", instructions: "../escaped.md", want: "relative"},
		{name: "path traversal within config directory", instructions: "roles/../role.md", want: "relative"},
		{name: "outside symlink target", instructions: "role.md", link: true, want: "role.md"},
		{name: "directory", instructions: "roles", want: "regular"},
		{name: "absent", instructions: "missing.md", want: "missing.md"},
		{name: "empty Markdown", instructions: "role.md", content: " \n\t", want: "empty"},
		{name: "too large", instructions: "role.md", content: strings.Repeat("x", (16<<10)+1), want: "16384"},
		{name: "invalid UTF-8", instructions: "role.md", content: "bad \xff", want: "UTF-8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, project, root := catalogDirs(t)
			writeCatalogFile(t, project, "config.toml", "[workers.dev]\nagent = 'codex'\n[roles.backend]\nworkers = ['dev']\ninstructions = '"+tc.instructions+"'")
			if err := os.Mkdir(filepath.Join(project, "roles"), 0o700); err != nil {
				t.Fatal(err)
			}
			if tc.content != "" {
				writeCatalogFile(t, project, tc.instructions, tc.content)
			}
			if tc.link {
				writeCatalogFile(t, root, "escaped.md", "out of bounds")
				if err := os.Symlink(filepath.Join(root, "escaped.md"), filepath.Join(project, tc.instructions)); err != nil {
					t.Fatal(err)
				}
			}
			catalog, err := LoadCatalog(root)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := catalog.Roles["backend"].ReadInstructions(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ReadInstructions() error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestReadInstructionsFollowsLocalSymlinkAndRejectsFIFO(t *testing.T) {
	_, project, root := catalogDirs(t)
	writeCatalogFile(t, project, "config.toml", "[workers.dev]\nagent = 'codex'\n[roles.backend]\nworkers = ['dev']\ninstructions = 'role.md'")
	writeCatalogFile(t, project, "roles/backend.md", "Test the API.")
	link := filepath.Join(project, "role.md")
	if err := os.Symlink("roles/backend.md", link); err != nil {
		t.Fatal(err)
	}
	got, err := LoadCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	role := got.Roles["backend"]
	if text, err := role.ReadInstructions(); err != nil || text != "Test the API." {
		t.Fatalf("ReadInstructions() = %q, %v, want local instructions", text, err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(link, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := role.ReadInstructions(); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("ReadInstructions() error = %v, want unsupported file type", err)
	}
}

func TestReadInstructionsRejectsEscapingProjectDirectoryAfterDiscovery(t *testing.T) {
	_, project, root := catalogDirs(t)
	writeCatalogFile(t, project, "config.toml", "[workers.dev]\nagent = 'codex'\n[roles.backend]\nworkers = ['dev']\ninstructions = 'role.md'")
	writeCatalogFile(t, project, "role.md", "Use the fixture.")
	got, err := LoadCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	writeCatalogFile(t, outside, "role.md", "Out of bounds.")
	if err := os.Rename(project, filepath.Join(root, "original")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, project); err != nil {
		t.Fatal(err)
	}
	if _, err := got.Roles["backend"].ReadInstructions(); err == nil || !strings.Contains(err.Error(), ".agenta") {
		t.Fatalf("ReadInstructions() error = %v, want escaping replacement to fail", err)
	}
}

func TestLoadCatalogRejectsEscapingProjectConfig(t *testing.T) {
	for _, name := range []string{".agenta", "config.toml"} {
		t.Run(name, func(t *testing.T) {
			_, project, root := catalogDirs(t)
			outside := t.TempDir()
			writeCatalogFile(t, outside, "config.toml", "[workers.dev]\nagent = 'codex'")
			var target, link string
			if name == ".agenta" {
				target, link = outside, project
				if err := os.Remove(project); err != nil {
					t.Fatal(err)
				}
			} else {
				target, link = filepath.Join(outside, name), filepath.Join(project, name)
			}
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadCatalog(root); err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("LoadCatalog() error = %v, want escaping %q to fail", err, name)
			}
		})
	}
}

func catalogDirs(t *testing.T) (global, project, root string) {
	t.Helper()
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	root = t.TempDir()
	global, project = filepath.Join(xdg, "agenta"), filepath.Join(root, ".agenta")
	for _, dir := range []string{global, project} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return global, project, root
}

func writeCatalogFile(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
