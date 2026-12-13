package setup

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mcp.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// assertRejected checks that mergeJSON fails, names the file and leaves it alone.
func assertRejected(t *testing.T, content string) {
	t.Helper()
	path := writeConfig(t, content)
	err := mergeJSON(path, "mcpServers", stdEntry("bin", []string{"mcp"}))
	if err == nil {
		t.Fatalf("mergeJSON(%s): expected an error", content)
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("error %q does not mention %s", err, path)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != content {
		t.Errorf("file changed: got %q, want %q", got, content)
	}
	if _, err := os.Stat(path + ".bak"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf(".bak must not exist (stat error: %v)", err)
	}
}

func TestMergeJSONNullFile(t *testing.T) {
	assertRejected(t, "null")
	assertRejected(t, " null\n")
}

func TestMergeJSONServersNotObject(t *testing.T) {
	for name, content := range map[string]string{
		"string": `{"mcpServers": "oops"}`,
		"array":  `{"mcpServers": ["oops"]}`,
	} {
		t.Run(name, func(t *testing.T) { assertRejected(t, content) })
	}
}

func TestMergeJSONKeepsOtherKeys(t *testing.T) {
	content := `{"theme": "dark", "mcpServers": {"other": {"command": "x"}}}`
	path := writeConfig(t, content)
	if err := mergeJSON(path, "mcpServers", stdEntry("bin", []string{"mcp"})); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got, want map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	wantJSON := `{"theme": "dark", "mcpServers": {"other": {"command": "x"}, "agent-in-browser": {"command": "bin", "args": ["mcp"]}}}`
	if err := json.Unmarshal([]byte(wantJSON), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %s, want %s", data, wantJSON)
	}
	backup, err := os.ReadFile(path + ".bak")
	if err != nil {
		t.Fatal(err)
	}
	if string(backup) != content {
		t.Errorf(".bak: got %q, want %q", backup, content)
	}
}

func TestMergeJSONCreatesServers(t *testing.T) {
	for name, content := range map[string]string{
		"null servers": `{"mcpServers": null}`,
		"no key":       `{}`,
		"empty file":   "",
	} {
		t.Run(name, func(t *testing.T) {
			path := writeConfig(t, content)
			if err := mergeJSON(path, "mcpServers", stdEntry("bin", nil)); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]map[string]any
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			if _, ok := got["mcpServers"][ServerName]; !ok {
				t.Errorf("server not added: %s", data)
			}
		})
	}
}
