package provider

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/events"

	"github.com/sebastianfs82/mcpwatcher/internal/spec"
)

var logger = slog.New(slog.NewTextHandler(io.Discard, nil))

func newDocker(api DockerAPI) *Docker {
	return NewDocker(api, DockerOptions{Prefix: "metamcp", DefaultPort: 3000, DefaultPath: "/mcp", DefaultNamespaces: []string{"home"}}, logger)
}

func TestLabelsDefaults(t *testing.T) {
	s, on, err := newDocker(nil).FromLabels("immich-mcp", map[string]string{"metamcp.enabled": "true"})
	if err != nil || !on {
		t.Fatalf("err=%v on=%v", err, on)
	}
	if s.Name != "immich-mcp" || s.URL != "http://immich-mcp:3000/mcp" || s.Type != spec.TypeStreamableHTTP {
		t.Errorf("server = %+v", s)
	}
	if !slices.Equal(s.Namespaces, []string{"home"}) || s.BearerToken != nil || s.Source != spec.SourceDocker {
		t.Errorf("server = %+v", s)
	}
}

func TestLabelsFull(t *testing.T) {
	s, _, err := newDocker(nil).FromLabels("adguard-mcp", map[string]string{
		"metamcp.enabled":           "true",
		"metamcp.name":              "adguard",
		"metamcp.type":              "sse",
		"metamcp.port":              "8000",
		"metamcp.path":              "/",
		"metamcp.description":       "DNS",
		"metamcp.bearer-token":      "secret",
		"metamcp.headers.X-Api-Key": "k",
		"metamcp.namespaces":        "home, lab",
		"metamcp.public":            "true",
	})
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "adguard" || s.Type != spec.TypeSSE || s.URL != "http://adguard-mcp:8000/" || s.Description != "DNS" {
		t.Errorf("server = %+v", s)
	}
	if *s.BearerToken != "secret" || s.Headers["X-Api-Key"] != "k" || !s.Public || !slices.Equal(s.Namespaces, []string{"home", "lab"}) {
		t.Errorf("server = %+v", s)
	}
}

func TestLabelsExplicitURLAndNoNamespaces(t *testing.T) {
	s, _, err := newDocker(nil).FromLabels("evcc", map[string]string{
		"metamcp.enabled":    "true",
		"metamcp.url":        "https://evcc.example.com/mcp",
		"metamcp.namespaces": "",
	})
	if err != nil {
		t.Fatal(err)
	}
	if s.URL != "https://evcc.example.com/mcp" || len(s.Namespaces) != 0 {
		t.Errorf("server = %+v", s)
	}
}

func TestLabelsHTTPS(t *testing.T) {
	s, _, err := newDocker(nil).FromLabels("homeassistant", map[string]string{
		"metamcp.enabled": "true",
		"metamcp.scheme":  "HTTPS",
		"metamcp.port":    "8443",
	})
	if err != nil {
		t.Fatal(err)
	}
	if s.URL != "https://homeassistant:8443/mcp" {
		t.Errorf("url = %q", s.URL)
	}
}

func TestLabelsErrors(t *testing.T) {
	d := newDocker(nil)
	for name, labels := range map[string]map[string]string{
		"stdio":      {"metamcp.type": "stdio"},
		"bad type":   {"metamcp.type": "grpc"},
		"bad port":   {"metamcp.port": "x"},
		"bad scheme": {"metamcp.scheme": "ftp"},
		"url+port":   {"metamcp.url": "http://a/mcp", "metamcp.port": "1"},
		"bad name":   {"metamcp.name": "a b"},
		"underbars":  {"metamcp.name": "a__b"},
		"bad public": {"metamcp.public": "yes please"},
	} {
		labels["metamcp.enabled"] = "true"
		if _, _, err := d.FromLabels("c", labels); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
	if _, on, err := d.FromLabels("c", map[string]string{"metamcp.enabled": "false"}); on || err != nil {
		t.Errorf("disabled: on=%v err=%v", on, err)
	}
}

type fakeDocker struct{ list []container.Summary }

func (f fakeDocker) ContainerList(context.Context, container.ListOptions) ([]container.Summary, error) {
	return f.list, nil
}

func (f fakeDocker) Events(context.Context, events.ListOptions) (<-chan events.Message, <-chan error) {
	return nil, nil
}

func TestDockerLoadSkipsInvalidAndStopped(t *testing.T) {
	d := newDocker(fakeDocker{list: []container.Summary{
		{Names: []string{"/b-mcp"}, State: container.StateRunning, Labels: map[string]string{"metamcp.enabled": "true"}},
		{Names: []string{"/a-mcp"}, State: container.StateRunning, Labels: map[string]string{"metamcp.enabled": "true"}},
		{Names: []string{"/bad"}, State: container.StateRunning, Labels: map[string]string{"metamcp.enabled": "true", "metamcp.port": "x"}},
		{Names: []string{"/off"}, State: container.StateExited, Labels: map[string]string{"metamcp.enabled": "true"}},
	}})
	got, err := d.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "a-mcp" || got[1].Name != "b-mcp" {
		t.Errorf("got %+v", got)
	}
}

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestFileProvider(t *testing.T) {
	t.Setenv("CF_TOKEN", "cf-secret")
	dir := t.TempDir()
	writeFile(t, dir, "stdio.yml", `
servers:
  tibber:
    command: uv
    args: [run, server.py]
    env:
      TIBBER_API_TOKEN: "${TIBBER_API_TOKEN}"
    namespaces: []
  disabled:
    enabled: false
    url: http://x/mcp
`)
	writeFile(t, dir, "remote.yaml", `
servers:
  cloudflare:
    url: https://mcp.cloudflare.com/mcp
    bearer_token: '{{ env "CF_TOKEN" }}'
    headers: {X-A: b}
`)
	writeFile(t, dir, "notes.txt", "ignored")
	writeFile(t, dir, "empty.json", "")

	got, err := NewFile(dir, []string{"home"}, 0, logger).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d servers: %+v", len(got), got)
	}
	cf, tib := got[0], got[1] // remote.yaml sorts before stdio.yml
	if cf.Name != "cloudflare" || *cf.BearerToken != "cf-secret" || cf.Type != spec.TypeStreamableHTTP ||
		cf.Headers["X-A"] != "b" || !slices.Equal(cf.Namespaces, []string{"home"}) || cf.Source != spec.SourceFile {
		t.Errorf("cloudflare = %+v", cf)
	}
	if tib.Type != spec.TypeStdio || tib.Env["TIBBER_API_TOKEN"] != "${TIBBER_API_TOKEN}" || len(tib.Namespaces) != 0 {
		t.Errorf("tibber = %+v", tib)
	}
}

func TestFileProviderErrors(t *testing.T) {
	cases := map[string]string{
		"unknown field": "servers:\n  a:\n    urll: http://x/mcp\n",
		"missing env":   "servers:\n  a:\n    url: '{{ env \"MCPWATCHER_TEST_UNSET\" }}'\n",
		"stdio + url":   "servers:\n  a:\n    type: stdio\n    command: x\n    url: http://x/mcp\n",
		"http + args":   "servers:\n  a:\n    url: http://x/mcp\n    args: [x]\n",
		"no url":        "servers:\n  a:\n    description: x\n",
	}
	for name, content := range cases {
		p := writeFile(t, t.TempDir(), "s.yml", content)
		if _, err := NewFile(p, nil, 0, logger).Load(context.Background()); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}

	dir := t.TempDir()
	writeFile(t, dir, "a.yml", "servers:\n  x:\n    url: http://a/mcp\n")
	writeFile(t, dir, "b.yml", "servers:\n  x:\n    url: http://b/mcp\n")
	if _, err := NewFile(dir, nil, 0, logger).Load(context.Background()); err == nil || !strings.Contains(err.Error(), "both") {
		t.Errorf("duplicate across files: %v", err)
	}
}

func TestPollDetectsChanges(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "a.yml", "servers: {}\n")
	f := NewFile(dir, nil, 10*time.Millisecond, logger)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan string, 10)
	go f.poll(ctx, func(r string) { got <- r })

	time.Sleep(30 * time.Millisecond)
	select {
	case r := <-got:
		t.Fatalf("unchanged files triggered %q", r)
	default:
	}
	if err := os.WriteFile(p, []byte("servers:\n  x:\n    url: http://x/mcp\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-got:
	case <-time.After(time.Second):
		t.Fatal("change not detected")
	}
	writeFile(t, dir, "b.yml", "")
	select {
	case <-got:
	case <-time.After(time.Second):
		t.Fatal("new file not detected")
	}
}
