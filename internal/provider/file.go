package provider

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/template"
	"time"

	"github.com/fsnotify/fsnotify"
	"gopkg.in/yaml.v3"

	"github.com/sebastianfs82/mcpwatcher/internal/spec"
)

// fileDoc is the schema of a configuration file:
//
//	servers:
//	  tibber:
//	    type: STDIO
//	    command: uv
//	    args: [run, server.py]
//	    env: {TIBBER_API_TOKEN: "${TIBBER_API_TOKEN}"}
//	  cloudflare:
//	    url: https://mcp.cloudflare.com/mcp
//	    bearer_token: '{{ env "CLOUDFLARE_API_TOKEN" }}'
type fileDoc struct {
	Servers map[string]fileServer `yaml:"servers"`
}

type fileServer struct {
	Type        string            `yaml:"type"`
	Description string            `yaml:"description"`
	URL         string            `yaml:"url"`
	Command     string            `yaml:"command"`
	Args        []string          `yaml:"args"`
	Env         map[string]string `yaml:"env"`
	Headers     map[string]string `yaml:"headers"`
	BearerToken *string           `yaml:"bearer_token"`
	Namespaces  *[]string         `yaml:"namespaces"`
	Public      bool              `yaml:"public"`
	Enabled     *bool             `yaml:"enabled"`
}

// File reads server definitions from a file or from every *.yml, *.yaml and
// *.json file in a directory (not recursive), like Traefik's file provider.
type File struct {
	path              string
	defaultNamespaces []string
	pollInterval      time.Duration
	logger            *slog.Logger
}

// NewFile creates a file provider for path. pollInterval is used when the
// files cannot be watched with inotify; 0 disables polling.
func NewFile(path string, defaultNamespaces []string, pollInterval time.Duration, logger *slog.Logger) *File {
	return &File{path: path, defaultNamespaces: defaultNamespaces, pollInterval: pollInterval, logger: logger}
}

// Load parses all files. Any error makes the whole result unusable: a file
// that fails to parse must not read as "all its servers were removed".
func (f *File) Load(_ context.Context) ([]spec.Server, error) {
	files, err := f.files()
	if err != nil {
		return nil, err
	}
	var servers []spec.Server
	seen := map[string]string{}
	for _, path := range files {
		got, err := LoadFile(path, f.defaultNamespaces)
		if err != nil {
			return nil, err
		}
		for _, s := range got {
			if other, dup := seen[s.Name]; dup {
				return nil, fmt.Errorf("server %q is defined in both %s and %s", s.Name, other, path)
			}
			seen[s.Name] = path
			servers = append(servers, s)
		}
	}
	return servers, nil
}

func (f *File) files() ([]string, error) {
	info, err := os.Stat(f.path)
	if err != nil {
		return nil, fmt.Errorf("config path: %w", err)
	}
	if !info.IsDir() {
		return []string{f.path}, nil
	}
	entries, err := os.ReadDir(f.path)
	if err != nil {
		return nil, fmt.Errorf("config path: %w", err)
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") || !isConfigFile(e.Name()) {
			continue
		}
		out = append(out, filepath.Join(f.path, e.Name()))
	}
	slices.Sort(out)
	return out, nil
}

func isConfigFile(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".yml", ".yaml", ".json":
		return true
	}
	return false
}

// LoadFile parses one configuration file. The file is first rendered as a Go
// template, which offers {{ env "NAME" }} and {{ file "/path" }} so that
// secrets stay out of the file. "${NAME}" is left alone: MetaMCP itself
// resolves it in the env of STDIO servers from its container environment.
func LoadFile(path string, defaultNamespaces []string) ([]spec.Server, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	rendered, err := render(path, raw)
	if err != nil {
		return nil, err
	}

	var doc fileDoc
	dec := yaml.NewDecoder(bytes.NewReader(rendered))
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil && !errors.Is(err, io.EOF) { // an empty file is valid
		return nil, fmt.Errorf("%s: %w", path, err)
	}

	base := filepath.Base(path)
	var servers []spec.Server
	for _, name := range slices.Sorted(maps.Keys(doc.Servers)) {
		fs := doc.Servers[name]
		if fs.Enabled != nil && !*fs.Enabled {
			continue
		}
		typ, err := spec.NormalizeType(fs.Type)
		if err != nil {
			return nil, fmt.Errorf("%s: server %q: %w", path, name, err)
		}
		// Without a type, a server with a command is STDIO.
		if strings.TrimSpace(fs.Type) == "" && fs.Command != "" && fs.URL == "" {
			typ = spec.TypeStdio
		}
		s := spec.Server{
			Name:        name,
			Type:        typ,
			Description: fs.Description,
			URL:         fs.URL,
			Command:     fs.Command,
			Args:        fs.Args,
			Env:         fs.Env,
			Headers:     fs.Headers,
			BearerToken: fs.BearerToken,
			Namespaces:  defaultNamespaces,
			Public:      fs.Public,
			Source:      spec.SourceFile,
			Origin:      base,
		}
		if fs.Namespaces != nil {
			s.Namespaces = *fs.Namespaces
		}
		if s.Type != spec.TypeStdio && (s.Command != "" || len(s.Args) > 0 || len(s.Env) > 0) {
			return nil, fmt.Errorf("%s: server %q: command, args and env are only used by STDIO servers", path, name)
		}
		if s.Type == spec.TypeStdio && s.URL != "" {
			return nil, fmt.Errorf("%s: server %q: url is not used by STDIO servers", path, name)
		}
		if err := s.Validate(); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		servers = append(servers, s)
	}
	return servers, nil
}

func render(path string, raw []byte) ([]byte, error) {
	tmpl, err := template.New(filepath.Base(path)).
		Option("missingkey=error").
		Funcs(template.FuncMap{
			"env": func(name string) (string, error) {
				v, ok := os.LookupEnv(name)
				if !ok {
					return "", fmt.Errorf("environment variable %s is not set", name)
				}
				return v, nil
			},
			"envOr": func(name, fallback string) string {
				if v, ok := os.LookupEnv(name); ok {
					return v
				}
				return fallback
			},
			"file": func(name string) (string, error) {
				b, err := os.ReadFile(name)
				if err != nil {
					return "", err
				}
				return strings.TrimRight(string(b), "\r\n"), nil
			},
		}).
		Parse(string(raw))
	if err != nil {
		return nil, fmt.Errorf("%s: template: %w", path, err)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, nil); err != nil {
		return nil, fmt.Errorf("%s: template: %w", path, err)
	}
	return buf.Bytes(), nil
}

// Watch calls trigger when a configuration file changes. It watches the
// directory rather than the files, so that editors and git, which replace a
// file instead of writing it in place, are noticed too.
//
// When inotify is not available (the host's fs.inotify.max_user_instances is
// used up, or a network filesystem), it logs one warning and polls the files'
// names, sizes and modification times every pollInterval instead.
func (f *File) Watch(ctx context.Context, trigger func(reason string)) {
	dir := f.path
	if info, err := os.Stat(f.path); err == nil && !info.IsDir() {
		dir = filepath.Dir(f.path)
	}
	err := f.watchDir(ctx, dir, trigger)
	if ctx.Err() != nil {
		return
	}
	if f.pollInterval <= 0 {
		f.logger.Warn("cannot watch configuration, changes are picked up by the periodic reconciliation only",
			"path", dir, "error", err)
		return
	}
	f.logger.Warn("cannot watch configuration with inotify, polling instead",
		"path", dir, "interval", f.pollInterval, "error", err)
	trigger("config watch switched to polling") // changes may have been missed
	f.poll(ctx, trigger)
}

// poll calls trigger whenever the fingerprint of the configuration changes.
func (f *File) poll(ctx context.Context, trigger func(string)) {
	t := time.NewTicker(f.pollInterval)
	defer t.Stop()
	last := f.fingerprint()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if fp := f.fingerprint(); fp != last {
				last = fp
				trigger("config changed (poll)")
			}
		}
	}
}

// fingerprint summarizes the configuration files: their names, sizes and
// modification times, or the error that prevents listing them.
func (f *File) fingerprint() string {
	files, err := f.files()
	if err != nil {
		return "error: " + err.Error()
	}
	var b strings.Builder
	for _, p := range files {
		info, err := os.Stat(p)
		if err != nil {
			fmt.Fprintf(&b, "%s:error;", p)
			continue
		}
		fmt.Fprintf(&b, "%s:%d:%d;", p, info.Size(), info.ModTime().UnixNano())
	}
	return b.String()
}

func (f *File) watchDir(ctx context.Context, dir string, trigger func(string)) error {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer func() { _ = w.Close() }()
	if err := w.Add(dir); err != nil {
		return err
	}
	f.logger.Info("watching configuration", "path", dir)
	for {
		select {
		case <-ctx.Done():
			return nil
		case err, ok := <-w.Errors:
			if !ok {
				return errors.New("watcher closed")
			}
			return err
		case ev, ok := <-w.Events:
			if !ok {
				return errors.New("watcher closed")
			}
			if ev.Op == fsnotify.Chmod {
				continue
			}
			if dir != f.path && ev.Name != f.path {
				continue // single-file mode: ignore siblings
			}
			if dir == f.path && !isConfigFile(ev.Name) {
				continue
			}
			trigger("config changed: " + filepath.Base(ev.Name))
		}
	}
}
