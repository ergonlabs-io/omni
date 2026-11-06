package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/BurntSushi/toml"
)

// AppConfigName is the layer a client's choices are kept in, under the omni home.
// omni.conf is the person's, comments and all, and nothing writes to it, so what a
// client sets goes here and what a person wrote there always wins.
const AppConfigName = "settings.d/app.toml"

// modelNameRe is what a client may name as a model. It stops anything that isn't a
// name reaching a file that is read on every load.
var modelNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$`)

// AppSettings is everything a client can set. This layer holds a model, a declared
// backend's name, which agents were linked, and a day's spend cap, and nothing else:
// no URL, no key, and not native.allow_real_credentials, which stays in a file a
// person edited on purpose.
type AppSettings struct {
	Model   string
	Backend string
	Linked  []string // agents a person chose to use in omni, sorted
	// DayMaxDollars is budget.day_max_dollars, offered when a person adds their first
	// provider key. Zero is none. omni.conf's wins.
	DayMaxDollars float64
}

// rawApp is the file. Keys it doesn't have are ignored rather than reported: the
// only keys that can have any effect are these, whatever someone puts in the file.
type rawApp struct {
	Native struct {
		Model   string `toml:"model,omitempty"`
		Backend string `toml:"backend,omitempty"`
	} `toml:"native"`
	Agents struct {
		Linked []string `toml:"linked,omitempty"`
	} `toml:"agents"`
	Budget struct {
		DayMaxDollars float64 `toml:"day_max_dollars,omitempty"`
	} `toml:"budget"`
}

// AppConfigPath returns the path of the app layer under home.
func AppConfigPath(home string) string {
	return filepath.Join(home, filepath.FromSlash(AppConfigName))
}

// ValidModelName reports whether s can be a model's name in the app layer.
func ValidModelName(s string) bool {
	return modelNameRe.MatchString(s) && !looksLikeCredential(s)
}

// LoadApp reads the app layer. A missing file is empty settings.
func LoadApp(home string) (AppSettings, error) {
	var r rawApp
	if _, err := toml.DecodeFile(AppConfigPath(home), &r); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return AppSettings{}, nil
		}
		return AppSettings{}, err
	}
	linked := slices.Clone(r.Agents.Linked)
	slices.Sort(linked)
	return AppSettings{Model: r.Native.Model, Backend: r.Native.Backend, Linked: slices.Compact(linked), DayMaxDollars: r.Budget.DayMaxDollars}, nil
}

// SaveApp replaces the app layer in one step, and refuses a model no name could be.
func SaveApp(home string, s AppSettings) error {
	if s.Model != "" && !ValidModelName(s.Model) {
		return fmt.Errorf("config: %q can't be a model's name", s.Model)
	}
	if s.DayMaxDollars != 0 && !dollarsOK(s.DayMaxDollars) {
		return fmt.Errorf("config: %v can't be a day's spend cap", s.DayMaxDollars)
	}
	var r rawApp
	r.Native.Model, r.Native.Backend = s.Model, s.Backend
	r.Agents.Linked = s.Linked
	r.Budget.DayMaxDollars = s.DayMaxDollars
	var b bytes.Buffer
	b.WriteString("# Written by omni for its clients. What omni.conf sets wins over this file.\n")
	if err := toml.NewEncoder(&b).Encode(r); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	path := AppConfigPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".app-*")
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b.Bytes()); err != nil {
		tmp.Close()
		return fmt.Errorf("config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	return nil
}

// loadAppLayer lays a client's choices under omni.conf. A file that can't be read is
// reported and left out, because nothing a client wrote may stop omni loading.
func loadAppLayer(e *Effective, home string) {
	path := AppConfigPath(home)
	s, err := LoadApp(home)
	if err != nil {
		e.Issues = append(e.Issues, Issue{Message: fmt.Sprintf("ignored: %v", err), Source: path, Level: LevelWarning})
		return
	}
	if s.Model != "" {
		e.NativeModel = Value[string]{s.Model, path}
	}
	if s.Backend != "" {
		e.NativeBackend = Value[string]{s.Backend, path}
	}
	// SaveApp writes only a cap that can be one. A file edited by hand to hold
	// anything else is a cap nobody can read, so it's kept, and Budget reports it,
	// as omni.conf's would be.
	if s.DayMaxDollars != 0 {
		e.BudgetDayDollars = Value[float64]{s.DayMaxDollars, path}
	}
}

// SetByPerson reports whether a value came from a file a person wrote, or the
// environment, which is to say from something a client's choice can't override.
func SetByPerson(home string, v Value[string]) bool {
	return v.Source != "" && v.Source != builtinSource && v.Source != AppConfigPath(home)
}
