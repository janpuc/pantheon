package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
)

const DefaultURL = "http://127.0.0.1:8080"

type LocalConfig struct {
	Shell    string   `toml:"shell"`
	HardDeny []string `toml:"hard_deny"`
}

type UIConfig struct {
	BootSplash bool `toml:"boot_splash"`
	Images     bool `toml:"images"`
	GhostText  bool `toml:"ghost_text"`
	Haptics    bool `toml:"haptics"`
}

func DefaultUIConfig() UIConfig { return UIConfig{true, true, true, true} }

type Config struct {
	ServerURL    string      `toml:"server_url"`
	Theme        string      `toml:"theme"`
	UI           UIConfig    `toml:"ui"`
	Local        LocalConfig `toml:"local"`
	Token        string      `toml:"-"`
	Provider     string      `toml:"-"`
	Keys         KeyMap      `toml:"-"`
	KeyNotices   []string    `toml:"-"`
	ConfigExists bool        `toml:"-"`
	sources      map[string]string
}

func (c Config) Source(key string) string {
	if s, ok := c.sources[key]; ok {
		return s
	}
	return "default"
}

func ConfigDir() string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "pantheon")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "pantheon")
}

func DefaultTOMLPath() string { return filepath.Join(ConfigDir(), "config.toml") }
func Load() (Config, error)   { return LoadFromDir(ConfigDir()) }

func LoadFromDir(dir string) (Config, error) {
	cfg := Config{ServerURL: DefaultURL, Theme: "dark", UI: DefaultUIConfig(), Provider: "auto", sources: map[string]string{}}
	path := filepath.Join(dir, "config.toml")
	data, err := os.ReadFile(path)
	if err == nil {
		cfg.ConfigExists = true
		if err = cfg.decode(data); err != nil {
			return cfg, fmt.Errorf("%s: %w", path, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return cfg, err
	}
	for _, v := range []struct {
		key, env string
		dst      *string
	}{
		{"server_url", "PANTHEON_URL", &cfg.ServerURL}, {"theme", "PANTHEON_THEME", &cfg.Theme}, {"intelligence_provider", "PANTHEON_INTELLIGENCE_PROVIDER", &cfg.Provider},
	} {
		if value := strings.TrimSpace(os.Getenv(v.env)); value != "" {
			*v.dst = value
			cfg.sources[v.key] = v.env
		}
	}
	cfg.ServerURL = strings.TrimRight(strings.TrimSpace(cfg.ServerURL), "/")
	if cfg.ServerURL == "" {
		return cfg, fmt.Errorf("server_url cannot be empty")
	}
	if cfg.Theme != "dark" && cfg.Theme != "light" {
		return cfg, fmt.Errorf("theme must be dark or light")
	}
	if token := strings.TrimSpace(os.Getenv("PANTHEON_TOKEN")); token != "" {
		cfg.Token, cfg.sources["token"] = token, "PANTHEON_TOKEN"
	} else if token, err := readToken(filepath.Join(dir, "token")); err != nil {
		return cfg, err
	} else if token != "" {
		cfg.Token, cfg.sources["token"] = token, "token file"
	}
	return cfg, nil
}

func readToken(path string) (string, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() || st.Mode().Perm() != 0600 || st.Size() > 1<<16 {
		return "", fmt.Errorf("%s must be a regular token file with mode 0600", path)
	}
	data := make([]byte, st.Size())
	n, err := f.Read(data)
	if len(data) > 0 && err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data[:n])), nil
}

func (c *Config) decode(data []byte) error {
	doc := struct {
		Config
		RawKeys map[string]any `toml:"keys"`
	}{Config: *c}
	if err := toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields().Decode(&doc); err != nil {
		var missing *toml.StrictMissingError
		if errors.As(err, &missing) && len(missing.Errors) > 0 {
			e := &missing.Errors[0]
			line, column := e.Position()
			key := strings.Join(e.Key(), ".")
			for path, at := range configPositions(data) {
				if at.Line == line && at.Column == column && strings.HasSuffix(path, "."+key) {
					key = path
					break
				}
			}
			return fmt.Errorf("line %d: unknown config key %q", line, key)
		}
		var de *toml.DecodeError
		if errors.As(err, &de) {
			line, _ := de.Position()
			return fmt.Errorf("line %d: %w", line, err)
		}
		return err
	}
	*c = doc.Config
	paths := configPositions(data)
	for key := range paths {
		c.sources[key] = "config.toml"
	}
	known := map[string]Binding{}
	for _, b := range bindings {
		known[b.Context.Section()+"."+b.Action] = b
	}
	overrides := map[string][]string{}
	var collect func(string, map[string]any) error
	collect = func(parent string, fields map[string]any) error {
		names := make([]string, 0, len(fields))
		for k := range fields {
			names = append(names, k)
		}
		slices.Sort(names)
		for _, name := range names {
			value := fields[name]
			path := parent + "." + name
			if parent == "keys" && slices.Contains(contexts[1:], KeyContext(name)) {
				if table, ok := value.(map[string]any); ok {
					if err := collect(path, table); err != nil {
						return err
					}
					continue
				}
				return fmt.Errorf("line %d: %s must be a table", configLine(paths, path), path)
			}
			if _, ok := known[path]; !ok {
				return fmt.Errorf("line %d: unknown config key %q", configLine(paths, path), path)
			}
			list, ok := value.([]any)
			if !ok {
				return fmt.Errorf("line %d: %s must be an array of chords", configLine(paths, path), path)
			}
			chords := make([]string, 0, len(list))
			for _, elem := range list {
				s, ok := elem.(string)
				if !ok {
					return fmt.Errorf("line %d: %s must be an array of chords", configLine(paths, path), path)
				}
				if !slices.Contains(chords, s) {
					chords = append(chords, s)
				}
			}
			overrides[path] = chords
		}
		return nil
	}
	if err := collect("keys", doc.RawKeys); err != nil {
		return err
	}
	c.Keys, c.KeyNotices = resolveKeys(overrides)
	return nil
}

func configPositions(data []byte) map[string]unstable.Position {
	positions := map[string]unstable.Position{}
	var p unstable.Parser
	p.Reset(data)
	var visit func([]string, *unstable.Node)
	visit = func(prefix []string, n *unstable.Node) {
		parts := slices.Clone(prefix)
		it := n.Key()
		for it.Next() {
			key := it.Node()
			parts = append(parts, string(key.Data))
			positions[strings.Join(parts, ".")] = p.Shape(key.Raw).Start
		}
		if n.Kind == unstable.KeyValue && n.Value().Kind == unstable.InlineTable {
			it := n.Value().Children()
			for it.Next() {
				visit(parts, it.Node())
			}
		}
	}
	var prefix []string
	for p.NextExpression() {
		n := p.Expression()
		switch n.Kind {
		case unstable.Table, unstable.ArrayTable:
			visit(nil, n)
			prefix = nil
			it := n.Key()
			for it.Next() {
				prefix = append(prefix, string(it.Node().Data))
			}
		case unstable.KeyValue:
			visit(prefix, n)
		}
	}
	return positions
}

func configLine(positions map[string]unstable.Position, path string) int {
	for path != "" {
		if p, ok := positions[path]; ok {
			return p.Line
		}
		i := strings.LastIndexByte(path, '.')
		if i < 0 {
			break
		}
		path = path[:i]
	}
	return 1
}

func InitialTOML(serverURL, theme string) string {
	return fmt.Sprintf("# Pantheon reads this file and never rewrites it.\nserver_url = %q\ntheme = %q\n", serverURL, theme)
}

// InitFiles creates a missing config and writes a supplied token without exposing it in config.toml.
func InitFiles(dir, serverURL, theme, token string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if token != "" {
		f, err := os.CreateTemp(dir, ".token-*")
		if err != nil {
			return err
		}
		defer os.Remove(f.Name())
		_, writeErr := fmt.Fprintln(f, token)
		if err := errors.Join(writeErr, f.Close()); err != nil {
			return err
		}
		if err := os.Rename(f.Name(), filepath.Join(dir, "token")); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(filepath.Join(dir, "config.toml"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, writeErr := f.WriteString(InitialTOML(serverURL, theme))
	return errors.Join(writeErr, f.Close())
}
