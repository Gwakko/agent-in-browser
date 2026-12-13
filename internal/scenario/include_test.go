package scenario

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// writeFiles creates the files in a temporary directory and returns it.
func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func loadMain(t *testing.T, files map[string]string) *Scenario {
	t.Helper()
	sc, err := Load(filepath.Join(writeFiles(t, files), "main.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return sc
}

func loadError(t *testing.T, files map[string]string, want ...string) {
	t.Helper()
	_, err := Load(filepath.Join(writeFiles(t, files), "main.yaml"))
	if err == nil {
		t.Fatal("Load succeeded, want an error")
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("error %q does not contain %q", err, w)
		}
	}
}

func urls(sc *Scenario) []string {
	var out []string
	for _, st := range sc.Steps {
		u, _ := st.Args["url"].(string)
		out = append(out, u)
	}
	return out
}

func TestIncludeOrder(t *testing.T) {
	sc := loadMain(t, map[string]string{
		"main.yaml":  "steps:\n  - navigate: a\n  - include: outer.yaml\n  - navigate: e\n  - include: inner.yaml\n",
		"outer.yaml": "name: ignored\ntimeout: 1s\nsteps:\n  - navigate: b\n  - include: inner.yaml\n  - navigate: d\n",
		"inner.yaml": "steps:\n  - navigate: c\n",
	})
	want := []string{"a", "b", "c", "d", "e", "c"}
	if got := urls(sc); !reflect.DeepEqual(got, want) {
		t.Errorf("steps = %v, want %v", got, want)
	}
	if sc.Name != "main" || sc.Timeout != "" {
		t.Errorf("fields of an included file leaked: name %q, timeout %q", sc.Name, sc.Timeout)
	}
}

func TestIncludeRelativePaths(t *testing.T) {
	sc := loadMain(t, map[string]string{
		"main.yaml":       "steps:\n  - include: sub/first.yaml\n",
		"sub/first.yaml":  "steps:\n  - include: second.yaml\n",
		"sub/second.yaml": "steps:\n  - navigate: sibling\n",
		"second.yaml":     "steps:\n  - navigate: wrong\n",
	})
	if got, want := urls(sc), []string{"sibling"}; !reflect.DeepEqual(got, want) {
		t.Errorf("steps = %v, want %v", got, want)
	}

	abs := filepath.Join(writeFiles(t, map[string]string{"abs.yaml": "steps:\n  - navigate: absolute\n"}), "abs.yaml")
	sc = loadMain(t, map[string]string{"main.yaml": "steps:\n  - include: '" + abs + "'\n"})
	if got, want := urls(sc), []string{"absolute"}; !reflect.DeepEqual(got, want) {
		t.Errorf("steps = %v, want %v", got, want)
	}
}

func TestIncludeVars(t *testing.T) {
	sc := loadMain(t, map[string]string{
		"main.yaml":   "vars: {a: main}\nsteps:\n  - include: one.yaml\n  - include: two.yaml\n",
		"one.yaml":    "vars: {a: one, b: one, c: one, d: one}\nsteps:\n  - include: nested.yaml\n",
		"nested.yaml": "vars: {d: nested, e: nested}\nsteps:\n  - navigate: x\n",
		"two.yaml":    "vars: {a: two, b: two}\nsteps:\n  - navigate: y\n",
	})
	want := map[string]string{"a": "main", "b": "two", "c": "one", "d": "one", "e": "nested"}
	if !reflect.DeepEqual(sc.Vars, want) {
		t.Errorf("vars = %v, want %v", sc.Vars, want)
	}
}

func TestIncludeCycle(t *testing.T) {
	t.Run("two files", func(t *testing.T) {
		loadError(t, map[string]string{
			"main.yaml":  "steps:\n  - include: other.yaml\n",
			"other.yaml": "steps:\n  - include: main.yaml\n",
		}, "cycle", "main.yaml -> ", "other.yaml -> ")
	})
	t.Run("self", func(t *testing.T) {
		loadError(t, map[string]string{
			"main.yaml": "steps:\n  - include: main.yaml\n",
		}, "cycle", "main.yaml -> ")
	})
}

func TestIncludeMissingFile(t *testing.T) {
	main := "steps:\n  - include: shared.yaml\n"
	t.Run("missing", func(t *testing.T) {
		loadError(t, map[string]string{"main.yaml": main}, "shared.yaml")
	})
	t.Run("no steps", func(t *testing.T) {
		loadError(t, map[string]string{"main.yaml": main, "shared.yaml": "vars: {a: b}\n"}, "shared.yaml", "no steps")
	})
	t.Run("parse error", func(t *testing.T) {
		loadError(t, map[string]string{"main.yaml": main, "shared.yaml": "steps: [\n"}, "shared.yaml")
	})
}

func TestIncludeInvalidStep(t *testing.T) {
	for name, tc := range map[string]struct{ step, want string }{
		"name":         {"{include: a.yaml, name: login}", `"name"`},
		"optional":     {"{include: a.yaml, optional: true}", `"optional"`},
		"not a string": {"{include: 5}", "non-empty"},
		"mapping":      {"{include: {path: a.yaml}}", "non-empty"},
		"null":         {"{include: }", "non-empty"},
		"empty":        {`{include: ""}`, "non-empty"},
		"two actions":  {"{include: a.yaml, click: x}", "another action"},
	} {
		t.Run(name, func(t *testing.T) {
			loadError(t, map[string]string{
				"main.yaml": "steps:\n  - " + tc.step + "\n",
				"a.yaml":    "steps:\n  - navigate: x\n",
			}, "main.yaml", tc.want)
		})
	}
}
