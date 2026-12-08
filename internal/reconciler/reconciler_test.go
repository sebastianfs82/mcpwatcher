package reconciler

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"testing"

	"github.com/sebastianfs82/mcpwatcher/internal/metamcp"
	"github.com/sebastianfs82/mcpwatcher/internal/spec"
)

var logger = slog.New(slog.NewTextHandler(io.Discard, nil))

func ptr(s string) *string { return &s }

func httpServer(name, url string, namespaces ...string) spec.Server {
	return spec.Server{
		Name: name, Type: spec.TypeStreamableHTTP, URL: url,
		Namespaces: namespaces, Source: spec.SourceDocker, Origin: name + "-mcp",
	}
}

func both() map[string]bool {
	return map[string]bool{spec.SourceDocker: true, spec.SourceFile: true}
}

func run(t *testing.T, f *fakeAPI, opts Options, servers ...spec.Server) *Result {
	t.Helper()
	res, err := New(f, opts, logger).Reconcile(context.Background(), Desired{Servers: servers, Complete: both()})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	return res
}

func status(f *fakeAPI, ns, server string) string {
	n := f.nsByName(ns)
	s := f.byName(server)
	if n == nil || s == nil || !slices.Contains(n.members, s.UUID) {
		return ""
	}
	return n.status[s.UUID]
}

func TestCreateServerAndNamespace(t *testing.T) {
	f := newFake()
	res := run(t, f, Options{CreateNamespaces: true}, httpServer("immich", "http://immich-mcp:3000/mcp", "home"))

	s := f.byName("immich")
	if s == nil {
		t.Fatal("server not created")
	}
	if got := *s.Description; got != "[mcpwatcher:docker]" {
		t.Errorf("description = %q", got)
	}
	if *s.URL != "http://immich-mcp:3000/mcp" || s.Type != spec.TypeStreamableHTTP {
		t.Errorf("server = %+v", s)
	}
	if status(f, "home", "immich") != metamcp.StatusActive {
		t.Errorf("not ACTIVE in home: %v", f.calls)
	}
	if res.Changes != 2 || len(res.Problems) != 0 {
		t.Errorf("result = %+v", res)
	}
}

func TestSecondRunIsNoop(t *testing.T) {
	f := newFake()
	def := httpServer("immich", "http://immich-mcp:3000/mcp", "home")
	def.Headers = map[string]string{"X-Key": "v"}
	def.BearerToken = ptr("tok")
	f.addNamespace("home")
	run(t, f, Options{}, def)
	f.calls = nil

	res := run(t, f, Options{}, def)
	if res.Changes != 0 || len(f.mutations()) != 0 {
		t.Errorf("second run changed things: %v", f.mutations())
	}
}

func TestMissingNamespaceWithoutCreate(t *testing.T) {
	f := newFake()
	res := run(t, f, Options{}, httpServer("immich", "http://x:3000/mcp", "home"))
	if len(res.Problems) != 1 || f.nsByName("home") != nil {
		t.Errorf("expected one problem and no namespace, got %+v", res)
	}
}

func TestAdoptExisting(t *testing.T) {
	f := newFake()
	uuid := f.addServer(metamcp.Server{Name: "mealie", Type: spec.TypeStreamableHTTP, URL: ptr("http://mealie-mcp:3000/mcp"), BearerToken: ptr("from-ui")})
	f.addNamespace("home", uuid)

	run(t, f, Options{AdoptExisting: true}, httpServer("mealie", "http://mealie-mcp:3000/mcp", "home"))

	s := f.servers[uuid]
	if _, src, ok := spec.ParseMarker(*s.Description); !ok || src != spec.SourceDocker {
		t.Errorf("not adopted: %q", *s.Description)
	}
	if *s.BearerToken != "from-ui" {
		t.Errorf("bearer token without label must be kept, got %q", *s.BearerToken)
	}
	if slices.Contains(f.calls, "namespaces.update:home") {
		t.Errorf("membership unchanged, namespace must not be rewritten: %v", f.calls)
	}
}

func TestRefuseUnmanagedWithoutAdopt(t *testing.T) {
	f := newFake()
	uuid := f.addServer(metamcp.Server{Name: "mealie", Type: spec.TypeStreamableHTTP, URL: ptr("http://old:3000/mcp")})
	res := run(t, f, Options{}, httpServer("mealie", "http://mealie-mcp:3000/mcp"))
	if len(res.Problems) != 1 || *f.servers[uuid].URL != "http://old:3000/mcp" {
		t.Errorf("unmanaged server must stay: %+v", res)
	}
}

func TestStoppedContainerDeactivatesAndReactivates(t *testing.T) {
	f := newFake()
	f.addNamespace("home")
	def := httpServer("immich", "http://immich-mcp:3000/mcp", "home")
	run(t, f, Options{}, def)

	run(t, f, Options{}) // container gone
	if f.byName("immich") == nil {
		t.Fatal("server must be kept when DELETE_ON_STOP is false")
	}
	if got := status(f, "home", "immich"); got != metamcp.StatusInactive {
		t.Errorf("status after stop = %q", got)
	}

	run(t, f, Options{}, def) // container back
	if got := status(f, "home", "immich"); got != metamcp.StatusActive {
		t.Errorf("status after start = %q", got)
	}
}

func TestDeleteOnStop(t *testing.T) {
	f := newFake()
	f.addNamespace("home")
	run(t, f, Options{DeleteOnStop: true}, httpServer("immich", "http://x:3000/mcp", "home"))
	run(t, f, Options{DeleteOnStop: true})
	if f.byName("immich") != nil {
		t.Error("server must be deleted")
	}
}

func TestFileServerRemovedIsDeleted(t *testing.T) {
	f := newFake()
	def := spec.Server{Name: "tibber", Type: spec.TypeStdio, Command: "uv", Args: []string{"run"}, Source: spec.SourceFile}
	run(t, f, Options{}, def)
	run(t, f, Options{})
	if f.byName("tibber") != nil {
		t.Error("file server must be deleted when removed from the file")
	}
}

func TestIncompleteSourceIsLeftAlone(t *testing.T) {
	f := newFake()
	f.addNamespace("home")
	run(t, f, Options{DeleteOnStop: true}, httpServer("immich", "http://x:3000/mcp", "home"))
	f.calls = nil

	_, err := New(f, Options{DeleteOnStop: true}, logger).Reconcile(context.Background(),
		Desired{Complete: map[string]bool{spec.SourceFile: true}})
	if err != nil {
		t.Fatal(err)
	}
	if f.byName("immich") == nil || status(f, "home", "immich") != metamcp.StatusActive || len(f.mutations()) != 0 {
		t.Errorf("unreadable docker source must not change its servers: %v", f.mutations())
	}
}

func TestNamespaceMoveKeepsOthersAndRestoresState(t *testing.T) {
	f := newFake()
	push := f.addServer(metamcp.Server{Name: "pushover", Type: spec.TypeStdio, Command: ptr("npx")})
	off := f.addServer(metamcp.Server{Name: "manual", Type: spec.TypeStdio, Command: ptr("npx")})
	home := f.addNamespace("home", push, off)
	f.namespaces[home].status[off] = metamcp.StatusInactive
	f.tools[home] = []metamcp.NamespaceTool{{UUID: "t1", Name: "send", ServerUUID: push, OverrideName: ptr("notify")}}

	run(t, f, Options{}, httpServer("immich", "http://x:3000/mcp", "home"))

	n := f.nsByName("home")
	if len(n.members) != 3 {
		t.Fatalf("members = %v", n.members)
	}
	if n.status[off] != metamcp.StatusInactive {
		t.Error("INACTIVE status of an unmanaged server must be restored")
	}
	if got := f.tools[home][0].OverrideName; got == nil || *got != "notify" {
		t.Errorf("tool override must be restored, got %v", got)
	}

	// Remove immich from home: only it goes.
	run(t, f, Options{CreateNamespaces: true}, httpServer("immich", "http://x:3000/mcp", "other"))
	if len(f.nsByName("home").members) != 2 || status(f, "other", "immich") != metamcp.StatusActive {
		t.Errorf("home=%v other=%v", f.nsByName("home").members, f.nsByName("other"))
	}
}

func TestUpdateDetectsChanges(t *testing.T) {
	f := newFake()
	run(t, f, Options{}, httpServer("immich", "http://a:3000/mcp"))
	def := httpServer("immich", "http://b:3000/mcp")
	def.Public = true
	run(t, f, Options{}, def)
	s := f.byName("immich")
	if *s.URL != "http://b:3000/mcp" || s.UserID != nil {
		t.Errorf("server = %+v", s)
	}
}

func TestDuplicateNamesKeepFirst(t *testing.T) {
	f := newFake()
	a := httpServer("immich", "http://a:3000/mcp")
	b := httpServer("immich", "http://b:3000/mcp")
	res := run(t, f, Options{}, a, b)
	if len(res.Problems) != 1 || *f.byName("immich").URL != "http://a:3000/mcp" {
		t.Errorf("res=%+v", res)
	}
}

func TestDryRunChangesNothing(t *testing.T) {
	f := newFake()
	old := f.addServer(metamcp.Server{Name: "gone", Description: ptr("[mcpwatcher:file]"), Type: spec.TypeStdio, Command: ptr("x")})
	f.addNamespace("home", old)
	res := run(t, f, Options{DryRun: true, CreateNamespaces: true},
		httpServer("immich", "http://x:3000/mcp", "home", "new"))
	if len(f.mutations()) != 0 {
		t.Errorf("dry run mutated: %v", f.mutations())
	}
	if res.Changes == 0 {
		t.Error("dry run should report planned changes")
	}
}
