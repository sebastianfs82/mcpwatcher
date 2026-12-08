package reconciler

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/sebastianfs82/mcpwatcher/internal/metamcp"
)

const me = "user-1"

// fakeAPI is an in-memory MetaMCP that reproduces the behaviour the
// reconciler has to cope with: namespaces.update resets every server to
// ACTIVE and drops tool overrides.
type fakeAPI struct {
	servers    map[string]*metamcp.Server // by uuid
	namespaces map[string]*fakeNamespace  // by uuid
	tools      map[string][]metamcp.NamespaceTool
	seq        int
	calls      []string
}

type fakeNamespace struct {
	ns      metamcp.Namespace
	members []string          // server uuids
	status  map[string]string // server uuid -> status
}

func newFake() *fakeAPI {
	return &fakeAPI{
		servers:    map[string]*metamcp.Server{},
		namespaces: map[string]*fakeNamespace{},
		tools:      map[string][]metamcp.NamespaceTool{},
	}
}

func (f *fakeAPI) id(prefix string) string {
	f.seq++
	return fmt.Sprintf("%s-%d", prefix, f.seq)
}

func (f *fakeAPI) addServer(s metamcp.Server) string {
	s.UUID = f.id("srv")
	if s.UserID == nil {
		u := me
		s.UserID = &u
	}
	f.servers[s.UUID] = &s
	return s.UUID
}

func (f *fakeAPI) addNamespace(name string, members ...string) string {
	uuid := f.id("ns")
	st := map[string]string{}
	for _, m := range members {
		st[m] = metamcp.StatusActive
	}
	u := me
	f.namespaces[uuid] = &fakeNamespace{ns: metamcp.Namespace{UUID: uuid, Name: name, UserID: &u}, members: members, status: st}
	return uuid
}

func (f *fakeAPI) byName(name string) *metamcp.Server {
	for _, s := range f.servers {
		if s.Name == name {
			return s
		}
	}
	return nil
}

func (f *fakeAPI) nsByName(name string) *fakeNamespace {
	for _, n := range f.namespaces {
		if n.ns.Name == name {
			return n
		}
	}
	return nil
}

func (f *fakeAPI) UserID() string { return me }

func (f *fakeAPI) ListServers(context.Context) ([]metamcp.Server, error) {
	f.calls = append(f.calls, "mcpServers.list")
	var out []metamcp.Server
	for _, k := range slices.Sorted(maps.Keys(f.servers)) {
		out = append(out, *f.servers[k])
	}
	return out, nil
}

func apply(s *metamcp.Server, in metamcp.ServerInput) {
	s.Name, s.Type = in.Name, in.Type
	if in.Description != nil {
		s.Description = in.Description
	}
	if in.URL != nil {
		s.URL = in.URL
	}
	if in.Command != nil {
		s.Command = in.Command
	}
	if in.Args != nil {
		s.Args = in.Args
	}
	if in.Env != nil {
		s.Env = in.Env
	}
	if in.Headers != nil {
		s.Headers = in.Headers
	}
	if in.BearerToken != nil {
		s.BearerToken = in.BearerToken
	}
	switch in.Owner {
	case metamcp.OwnerKeep:
	case metamcp.OwnerPublic:
		s.UserID = nil
	default:
		o := in.Owner
		s.UserID = &o
	}
}

func (f *fakeAPI) CreateServer(_ context.Context, in metamcp.ServerInput) (*metamcp.Server, error) {
	f.calls = append(f.calls, "mcpServers.create:"+in.Name)
	if f.byName(in.Name) != nil {
		return nil, fmt.Errorf("duplicate name")
	}
	s := &metamcp.Server{}
	apply(s, in)
	uuid := f.addServer(*s)
	return f.servers[uuid], nil
}

func (f *fakeAPI) UpdateServer(_ context.Context, uuid string, in metamcp.ServerInput) (*metamcp.Server, error) {
	f.calls = append(f.calls, "mcpServers.update:"+in.Name)
	s, ok := f.servers[uuid]
	if !ok {
		return nil, fmt.Errorf("not found")
	}
	apply(s, in)
	return s, nil
}

func (f *fakeAPI) DeleteServer(_ context.Context, uuid string) error {
	f.calls = append(f.calls, "mcpServers.delete:"+f.servers[uuid].Name)
	delete(f.servers, uuid)
	for _, n := range f.namespaces {
		n.members = slices.DeleteFunc(n.members, func(m string) bool { return m == uuid })
		delete(n.status, uuid)
	}
	return nil
}

func (f *fakeAPI) ListNamespaces(context.Context) ([]metamcp.Namespace, error) {
	var out []metamcp.Namespace
	for _, k := range slices.Sorted(maps.Keys(f.namespaces)) {
		out = append(out, f.namespaces[k].ns)
	}
	return out, nil
}

func (f *fakeAPI) GetNamespace(_ context.Context, uuid string) (*metamcp.Namespace, error) {
	n := f.namespaces[uuid]
	ns := n.ns
	for _, m := range n.members {
		ns.Servers = append(ns.Servers, metamcp.NamespaceServer{Server: *f.servers[m], Status: n.status[m]})
	}
	return &ns, nil
}

func (f *fakeAPI) CreateNamespace(_ context.Context, name string, uuids []string) (*metamcp.Namespace, error) {
	f.calls = append(f.calls, "namespaces.create:"+name)
	uuid := f.addNamespace(name, uuids...)
	return &f.namespaces[uuid].ns, nil
}

func (f *fakeAPI) SetNamespaceServers(_ context.Context, ns *metamcp.Namespace, uuids []string) error {
	f.calls = append(f.calls, "namespaces.update:"+ns.Name)
	n := f.namespaces[ns.UUID]
	n.members = slices.Clone(uuids)
	n.status = map[string]string{}
	for _, u := range uuids {
		n.status[u] = metamcp.StatusActive
	}
	// Overrides are lost.
	var kept []metamcp.NamespaceTool
	for _, t := range f.tools[ns.UUID] {
		if slices.Contains(uuids, t.ServerUUID) {
			kept = append(kept, metamcp.NamespaceTool{UUID: t.UUID, Name: t.Name, ServerUUID: t.ServerUUID})
		}
	}
	f.tools[ns.UUID] = kept
	return nil
}

func (f *fakeAPI) SetServerStatus(_ context.Context, nsUUID, srvUUID, status string) error {
	f.calls = append(f.calls, "namespaces.updateServerStatus:"+f.servers[srvUUID].Name+"="+status)
	n := f.namespaces[nsUUID]
	if !slices.Contains(n.members, srvUUID) {
		return fmt.Errorf("Server not found in namespace")
	}
	n.status[srvUUID] = status
	return nil
}

func (f *fakeAPI) GetNamespaceTools(_ context.Context, nsUUID string) ([]metamcp.NamespaceTool, error) {
	return slices.Clone(f.tools[nsUUID]), nil
}

func (f *fakeAPI) SetToolOverrides(_ context.Context, nsUUID string, t metamcp.NamespaceTool) error {
	f.calls = append(f.calls, "namespaces.updateToolOverrides:"+t.Name)
	for i, x := range f.tools[nsUUID] {
		if x.UUID == t.UUID {
			f.tools[nsUUID][i] = t
		}
	}
	return nil
}

func (f *fakeAPI) mutations() []string {
	var out []string
	for _, c := range f.calls {
		if c != "mcpServers.list" {
			out = append(out, c)
		}
	}
	return out
}
