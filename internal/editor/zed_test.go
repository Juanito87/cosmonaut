package editor

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tailscale/hujson"
)

func writeSettings(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func parseSettings(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	std, err := hujson.Standardize(data)
	if err != nil {
		t.Fatalf("settings are not valid JSONC after edit: %v\n%s", err, data)
	}
	var v map[string]any
	if err := json.Unmarshal(std, &v); err != nil {
		t.Fatalf("settings do not parse after edit: %v\n%s", err, data)
	}
	return v
}

func TestResolveZedCommandPrefersNativeZed(t *testing.T) {
	restore := stubZedCommandEnv(t, map[string]string{
		"zed":     "/usr/local/bin/zed",
		"flatpak": "/usr/bin/flatpak",
	}, nil, true, false)
	defer restore()

	cmd, err := resolveZedCommand()
	if err != nil {
		t.Fatal(err)
	}
	if cmd.Binary != "/usr/local/bin/zed" {
		t.Fatalf("binary = %q, want native zed", cmd.Binary)
	}
	if cmd.Flatpak {
		t.Fatal("native zed should not be marked as flatpak")
	}
}

func TestResolveZedCommandTreatsPathShimAsFlatpak(t *testing.T) {
	restore := stubZedCommandEnv(t, map[string]string{
		"zed": "/home/me/.local/bin/zed",
	}, map[string]string{
		"/home/me/.local/bin/zed": "#!/bin/sh\nexec /var/lib/flatpak/exports/bin/dev.zed.Zed \"$@\"\n",
	}, false, false)
	defer restore()

	cmd, err := resolveZedCommand()
	if err != nil {
		t.Fatal(err)
	}
	if cmd.Binary != "/home/me/.local/bin/zed" {
		t.Fatalf("binary = %q, want zed shim", cmd.Binary)
	}
	if !cmd.Flatpak {
		t.Fatal("zed shim should be marked as flatpak")
	}
}

func TestResolveZedCommandFallsBackToFlatpakRun(t *testing.T) {
	restore := stubZedCommandEnv(t, map[string]string{
		"flatpak": "/usr/bin/flatpak",
	}, nil, true, false)
	defer restore()

	cmd, err := resolveZedCommand()
	if err != nil {
		t.Fatal(err)
	}
	if cmd.Binary != "/usr/bin/flatpak" {
		t.Fatalf("binary = %q, want flatpak", cmd.Binary)
	}
	if got := strings.Join(cmd.Args, " "); got != "run dev.zed.Zed" {
		t.Fatalf("args = %q, want flatpak run args", got)
	}
	if !cmd.Flatpak {
		t.Fatal("flatpak command should be marked as flatpak")
	}
}

func TestResolveZedCommandFallsBackToExportedFlatpakLauncher(t *testing.T) {
	restore := stubZedCommandEnv(t, nil, nil, false, true)
	defer restore()

	cmd, err := resolveZedCommand()
	if err != nil {
		t.Fatal(err)
	}
	if cmd.Binary != flatpakZedExportedLauncher {
		t.Fatalf("binary = %q, want exported flatpak launcher", cmd.Binary)
	}
	if !cmd.Flatpak {
		t.Fatal("exported flatpak launcher should be marked as flatpak")
	}
}

func TestResolveZedCommandReportsMissingZed(t *testing.T) {
	restore := stubZedCommandEnv(t, nil, nil, false, false)
	defer restore()

	_, err := resolveZedCommand()
	if err == nil {
		t.Fatal("expected missing Zed error")
	}
	if !strings.Contains(err.Error(), "dev.zed.Zed") {
		t.Fatalf("error should mention flatpak app id: %v", err)
	}
}

func TestBuildSSHRemoteURLPreservesAbsolutePaths(t *testing.T) {
	tests := []struct {
		name          string
		workspacePath string
		want          string
	}{
		{
			name:          "absolute",
			workspacePath: "/workspaces",
			want:          "ssh://agosto.coder//workspaces",
		},
		{
			name:          "relative",
			workspacePath: "workspaces",
			want:          "ssh://agosto.coder/workspaces",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildSSHRemoteURL("agosto.coder", tt.workspacePath)
			if got != tt.want {
				t.Fatalf("remote URL = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestResolveSettingsPathUsesNativeZedConfig(t *testing.T) {
	home := t.TempDir()
	got := resolveSettingsPathForHome(home, zedCommand{})
	want := filepath.Join(home, ".config", "zed", "settings.json")
	if got != want {
		t.Fatalf("settings path = %q, want %q", got, want)
	}
}

func TestResolveSettingsPathUsesFlatpakZedConfig(t *testing.T) {
	home := t.TempDir()
	got := resolveSettingsPathForHome(home, zedCommand{Flatpak: true})
	want := filepath.Join(home, ".var", "app", flatpakZedAppID, "config", "zed", "settings.json")
	if got != want {
		t.Fatalf("settings path = %q, want %q", got, want)
	}
}

func stubZedCommandEnv(t *testing.T, paths map[string]string, files map[string]string, flatpakInstalled, exportedLauncherExists bool) func() {
	t.Helper()
	oldLookPath := lookPath
	oldReadFile := readFile
	oldStatPath := statPath
	oldRunCommand := runCommand
	oldPathExists := pathExists

	lookPath = func(name string) (string, error) {
		if p, ok := paths[name]; ok {
			return p, nil
		}
		return "", errors.New("not found")
	}
	statPath = func(path string) (os.FileInfo, error) {
		if content, ok := files[path]; ok {
			return fakeFileInfo{name: filepath.Base(path), size: int64(len(content))}, nil
		}
		if path == flatpakZedExportedLauncher && exportedLauncherExists {
			return fakeFileInfo{name: filepath.Base(path)}, nil
		}
		return nil, errors.New("not found")
	}
	readFile = func(path string) ([]byte, error) {
		if content, ok := files[path]; ok {
			return []byte(content), nil
		}
		return nil, errors.New("not found")
	}
	runCommand = func(name string, args ...string) error {
		if name == "/usr/bin/flatpak" && len(args) == 2 && args[0] == "info" && args[1] == flatpakZedAppID && flatpakInstalled {
			return nil
		}
		return errors.New("command failed")
	}
	pathExists = func(path string) bool {
		return path == flatpakZedExportedLauncher && exportedLauncherExists
	}

	return func() {
		lookPath = oldLookPath
		readFile = oldReadFile
		statPath = oldStatPath
		runCommand = oldRunCommand
		pathExists = oldPathExists
	}
}

type fakeFileInfo struct {
	name string
	size int64
}

func (f fakeFileInfo) Name() string       { return f.name }
func (f fakeFileInfo) Size() int64        { return f.size }
func (f fakeFileInfo) Mode() os.FileMode  { return 0o755 }
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) IsDir() bool        { return false }
func (f fakeFileInfo) Sys() any           { return nil }

func TestUpsertConnectionInFilePreservesComments(t *testing.T) {
	// Zed's default settings template is commented JSONC — an edit must
	// not destroy those comments (the old implementation re-marshalled
	// the whole file and lost everything).
	path := writeSettings(t, `// Zed settings
//
// For information on how to configure Zed, see the Zed
// documentation: https://zed.dev/docs/configuring-zed
{
  "theme": "One Dark", // user's theme choice
  "vim_mode": true
}
`)
	err := upsertConnectionInFile(path, buildConnection("cs.demo.github.dev", "/workspaces/demo", "demo", nil))
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	for _, want := range []string{"// Zed settings", "https://zed.dev/docs/configuring-zed", "// user's theme choice", `"vim_mode": true`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("comment/content destroyed by edit: missing %q\n%s", want, data)
		}
	}
	v := parseSettings(t, path)
	conns := v["ssh_connections"].([]any)
	if len(conns) != 1 {
		t.Fatalf("ssh_connections = %v", conns)
	}
	if h := conns[0].(map[string]any)["host"]; h != "cs.demo.github.dev" {
		t.Errorf("host = %v", h)
	}
}

func TestUpsertConnectionInFileStringContentsSafe(t *testing.T) {
	// Regression: values containing comment markers or ", }" sequences
	// were corrupted by the old regex stripper.
	path := writeSettings(t, `{
  "terminal": {"shell": {"program": "sh", "args": ["-c", "echo /* keep me */ , }"]}},
  "file_types": {"Dockerfile": ["Dockerfile*"]}
}
`)
	if err := upsertConnectionInFile(path, buildConnection("h", "/w", "", nil)); err != nil {
		t.Fatal(err)
	}
	v := parseSettings(t, path)
	args := v["terminal"].(map[string]any)["shell"].(map[string]any)["args"].([]any)
	if args[1] != "echo /* keep me */ , }" {
		t.Errorf("string value corrupted: %q", args[1])
	}
}

func TestUpsertConnectionUpdatesExistingAndPreservesProjects(t *testing.T) {
	path := writeSettings(t, `{
  "ssh_connections": [
    {
      "host": "cs.demo.github.dev",
      "projects": [{"paths": ["/workspaces/demo"]}, {"paths": ["/workspaces/other"]}]
    }
  ]
}
`)
	up := true
	err := upsertConnectionInFile(path, buildConnection("cs.demo.github.dev", "/workspaces/demo", "nick", &up))
	if err != nil {
		t.Fatal(err)
	}
	v := parseSettings(t, path)
	conns := v["ssh_connections"].([]any)
	if len(conns) != 1 {
		t.Fatalf("expected 1 connection, got %d", len(conns))
	}
	conn := conns[0].(map[string]any)
	if conn["nickname"] != "nick" {
		t.Errorf("nickname = %v", conn["nickname"])
	}
	if conn["upload_binary_over_ssh"] != true {
		t.Errorf("upload_binary_over_ssh = %v", conn["upload_binary_over_ssh"])
	}
	projects := conn["projects"].([]any)
	if len(projects) != 2 {
		t.Fatalf("user-added project lost: projects = %v", projects)
	}
}

func TestUpsertConnectionInFileCreatesMissingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "zed", "settings.json")
	if err := upsertConnectionInFile(path, buildConnection("h", "/w", "", nil)); err != nil {
		t.Fatal(err)
	}
	v := parseSettings(t, path)
	if _, ok := v["ssh_connections"]; !ok {
		t.Error("ssh_connections missing in freshly created settings")
	}
}

func TestUpsertConnectionInFileRefusesUnparseable(t *testing.T) {
	garbage := "{ this is not json at all ]]"
	path := writeSettings(t, garbage)
	err := upsertConnectionInFile(path, buildConnection("h", "/w", "", nil))
	if err == nil {
		t.Fatal("expected an error for unparseable settings")
	}
	data, _ := os.ReadFile(path)
	if string(data) != garbage {
		t.Error("file was modified despite parse failure")
	}
}
