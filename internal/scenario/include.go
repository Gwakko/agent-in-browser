package scenario

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

const includeAction = "include"

func (s *Step) unmarshalInclude(line int, value any, raw map[string]any) error {
	for _, k := range []string{"name", "optional"} {
		if _, ok := raw[k]; ok {
			return fmt.Errorf("line %d: include does not support %q", line, k)
		}
	}
	if len(raw) != 1 {
		return fmt.Errorf("line %d: include cannot be combined with another action", line)
	}
	path, ok := value.(string)
	if !ok || path == "" {
		return fmt.Errorf("line %d: include needs a non-empty file path", line)
	}
	s.Action = includeAction
	s.Args = map[string]any{"path": path}
	return nil
}

// includer flattens the include steps of one scenario.
type includer struct {
	chain []string          // files being expanded, the main scenario first
	infos []os.FileInfo     // identity of each file in chain
	vars  map[string]string // vars of included files, later files win
}

// expandIncludes replaces the include steps of sc, loaded from path, with the
// steps of the referenced files and merges their vars under those of sc.
func expandIncludes(sc *Scenario, path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	inc := &includer{chain: []string{path}, infos: []os.FileInfo{info}, vars: map[string]string{}}
	steps, err := inc.expand(sc.Steps, path)
	if err != nil {
		return err
	}
	sc.Steps = steps
	for k, v := range sc.Vars {
		inc.vars[k] = v
	}
	sc.Vars = inc.vars
	return nil
}

// expand flattens the steps of the file at from.
func (inc *includer) expand(steps []Step, from string) ([]Step, error) {
	var out []Step
	for _, st := range steps {
		if st.Action != includeAction {
			out = append(out, st)
			continue
		}
		path, _ := st.Args["path"].(string)
		if !filepath.IsAbs(path) {
			path = filepath.Join(filepath.Dir(from), path)
		}
		included, err := inc.load(path)
		if err != nil {
			return nil, err
		}
		out = append(out, included...)
	}
	return out, nil
}

// load reads an included file and returns its flattened steps.
func (inc *includer) load(path string) ([]Step, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("include: %w", err)
	}
	// SameFile also catches a cycle through a symlink or another spelling.
	for _, seen := range inc.infos {
		if os.SameFile(seen, info) {
			chain := append(append([]string{}, inc.chain...), path)
			return nil, fmt.Errorf("include cycle: %s", strings.Join(chain, " -> "))
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("include: %w", err)
	}
	var file struct {
		Vars  map[string]string `yaml:"vars"`
		Steps []Step            `yaml:"steps"`
	}
	if err := yaml.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(file.Steps) == 0 {
		return nil, fmt.Errorf("%s: no steps", path)
	}
	inc.chain = append(inc.chain, path)
	inc.infos = append(inc.infos, info)
	defer func() {
		inc.chain = inc.chain[:len(inc.chain)-1]
		inc.infos = inc.infos[:len(inc.infos)-1]
	}()
	steps, err := inc.expand(file.Steps, path)
	if err != nil {
		return nil, err
	}
	// Merge after descending, so that a file wins over those it includes.
	for k, v := range file.Vars {
		inc.vars[k] = v
	}
	return steps, nil
}
