// Package reconciler makes MetaMCP match the desired server definitions.
package reconciler

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/sebastianfs82/mcpwatcher/internal/metamcp"
	"github.com/sebastianfs82/mcpwatcher/internal/spec"
)

// API is the subset of the MetaMCP client the reconciler uses.
type API interface {
	UserID() string
	ListServers(ctx context.Context) ([]metamcp.Server, error)
	CreateServer(ctx context.Context, in metamcp.ServerInput) (*metamcp.Server, error)
	UpdateServer(ctx context.Context, uuid string, in metamcp.ServerInput) (*metamcp.Server, error)
	DeleteServer(ctx context.Context, uuid string) error
	ListNamespaces(ctx context.Context) ([]metamcp.Namespace, error)
	GetNamespace(ctx context.Context, uuid string) (*metamcp.Namespace, error)
	CreateNamespace(ctx context.Context, name string, serverUUIDs []string) (*metamcp.Namespace, error)
	SetNamespaceServers(ctx context.Context, ns *metamcp.Namespace, serverUUIDs []string) error
	SetServerStatus(ctx context.Context, namespaceUUID, serverUUID, status string) error
	GetNamespaceTools(ctx context.Context, namespaceUUID string) ([]metamcp.NamespaceTool, error)
	SetToolOverrides(ctx context.Context, namespaceUUID string, t metamcp.NamespaceTool) error
}

// Options control how the reconciler treats existing objects.
type Options struct {
	AdoptExisting    bool
	DeleteOnStop     bool
	CreateNamespaces bool
	DryRun           bool
}

// Desired is the input of one reconciliation.
type Desired struct {
	Servers []spec.Server
	// Complete records, per source, whether Servers holds everything that
	// source defines. A source that could not be read is incomplete, and its
	// servers are then neither deactivated nor deleted.
	Complete map[string]bool
}

// Result summarizes a reconciliation.
type Result struct {
	Changes int
	// Problems lists definitions that could not be applied (invalid, name
	// conflicts, API refusals for a single object). They do not make the
	// reconciliation fail.
	Problems []string
}

// Reconciler applies desired state to MetaMCP.
type Reconciler struct {
	api    API
	opts   Options
	logger *slog.Logger
}

// New creates a Reconciler.
func New(api API, opts Options, logger *slog.Logger) *Reconciler {
	return &Reconciler{api: api, opts: opts, logger: logger}
}

// managed describes a server mcpwatcher is responsible for after the server
// phase. It is either defined (Def != nil), orphaned (its definition is gone:
// kept in its namespaces but INACTIVE), or neither, which means it is left
// exactly as it is because its source could not be read.
type managed struct {
	UUID   string
	Name   string
	Def    *spec.Server
	Orphan bool
}

// Reconcile makes MetaMCP match d. It returns an error only when MetaMCP
// cannot be read; problems with single objects are collected in Result.
func (r *Reconciler) Reconcile(ctx context.Context, d Desired) (*Result, error) {
	res := &Result{}

	existing, err := r.api.ListServers(ctx)
	if err != nil {
		return nil, fmt.Errorf("list servers: %w", err)
	}
	byName := make(map[string]metamcp.Server, len(existing))
	for _, s := range existing {
		byName[s.Name] = s
	}

	desired := r.dedupe(d.Servers, res)
	owned := map[string]managed{} // by uuid

	// Phase 1: servers.
	for i := range desired {
		def := &desired[i]
		uuid, ok := r.syncServer(ctx, def, byName, res)
		if ok {
			owned[uuid] = managed{UUID: uuid, Name: def.Name, Def: def}
		}
	}

	for _, s := range existing {
		_, source, isManaged := describe(s)
		if !isManaged {
			continue
		}
		if _, stillWanted := owned[s.UUID]; stillWanted {
			continue
		}
		if !d.Complete[source] {
			// The source could not be read (or is switched off), so absence
			// proves nothing: leave the server exactly as it is.
			owned[s.UUID] = managed{UUID: s.UUID, Name: s.Name}
			continue
		}
		if source == spec.SourceFile || r.opts.DeleteOnStop {
			r.logger.Info("deleting server", "server", s.Name, "source", source, "dry_run", r.opts.DryRun)
			res.Changes++
			if !r.opts.DryRun {
				if err := r.api.DeleteServer(ctx, s.UUID); err != nil {
					res.problem(r.logger, "delete server %q: %v", s.Name, err)
					owned[s.UUID] = managed{UUID: s.UUID, Name: s.Name}
				}
			}
			continue
		}
		// Docker server whose container is gone: keep it, deactivated, in its
		// namespaces so that it comes back when the container starts again.
		owned[s.UUID] = managed{UUID: s.UUID, Name: s.Name, Orphan: true}
	}

	// Phase 2: namespaces.
	if err := r.syncNamespaces(ctx, owned, res); err != nil {
		return res, err
	}
	return res, nil
}

// dedupe drops invalid definitions and later duplicates of a name.
func (r *Reconciler) dedupe(servers []spec.Server, res *Result) []spec.Server {
	var out []spec.Server
	seen := map[string]spec.Server{}
	for _, s := range servers {
		if err := s.Validate(); err != nil {
			res.problem(r.logger, "%s %s: %v", s.Source, s.Origin, err)
			continue
		}
		if first, dup := seen[s.Name]; dup {
			res.problem(r.logger, "server %q is defined by %s %s and %s %s; ignoring the second",
				s.Name, first.Source, first.Origin, s.Source, s.Origin)
			continue
		}
		seen[s.Name] = s
		out = append(out, s)
	}
	return out
}

// syncServer creates or updates one server and returns its uuid.
func (r *Reconciler) syncServer(ctx context.Context, def *spec.Server, byName map[string]metamcp.Server, res *Result) (string, bool) {
	cur, exists := byName[def.Name]
	in := r.input(def)

	if !exists {
		r.logger.Info("creating server", "server", def.Name, "type", def.Type, "origin", def.Origin, "dry_run", r.opts.DryRun)
		res.Changes++
		if r.opts.DryRun {
			return "dry-run:" + def.Name, true
		}
		created, err := r.api.CreateServer(ctx, in)
		if err != nil {
			res.problem(r.logger, "create server %q (%s): %v", def.Name, def.Origin, err)
			return "", false
		}
		return created.UUID, true
	}

	_, source, isManaged := describe(cur)
	if !isManaged && !r.opts.AdoptExisting {
		res.problem(r.logger, "server %q already exists and is not managed by mcpwatcher (set ADOPT_EXISTING=true to take it over)", def.Name)
		return "", false
	}

	diffs := r.diff(cur, def, in)
	if len(diffs) == 0 {
		return cur.UUID, true
	}
	switch {
	case !isManaged:
		r.logger.Info("adopting server", "server", def.Name, "origin", def.Origin, "changes", diffs, "dry_run", r.opts.DryRun)
	case source != def.Source:
		r.logger.Info("moving server to another source", "server", def.Name, "from", source, "to", def.Source, "dry_run", r.opts.DryRun)
	default:
		r.logger.Info("updating server", "server", def.Name, "origin", def.Origin, "changes", diffs, "dry_run", r.opts.DryRun)
	}
	res.Changes++
	if r.opts.DryRun {
		return cur.UUID, true
	}
	if _, err := r.api.UpdateServer(ctx, cur.UUID, in); err != nil {
		res.problem(r.logger, "update server %q (%s): %v", def.Name, def.Origin, err)
		// It still exists; keep managing its namespaces only if it already was ours.
		return cur.UUID, isManaged
	}
	return cur.UUID, true
}

// input builds the create/update request for a definition.
func (r *Reconciler) input(def *spec.Server) metamcp.ServerInput {
	desc := spec.WithMarker(def.Description, def.Source)
	in := metamcp.ServerInput{
		Name:        def.Name,
		Type:        def.Type,
		Description: &desc,
		Headers:     nonNilMap(def.Headers),
		BearerToken: def.BearerToken,
	}
	if def.Type == spec.TypeStdio {
		cmd := def.Command
		in.Command = &cmd
		in.Args = nonNilSlice(def.Args)
		in.Env = nonNilMap(def.Env)
	} else {
		u := def.URL
		in.URL = &u
	}
	switch {
	case def.Public:
		in.Owner = metamcp.OwnerPublic
	case r.api.UserID() != "":
		in.Owner = r.api.UserID()
	}
	return in
}

// diff lists the fields that differ between MetaMCP and the definition.
func (r *Reconciler) diff(cur metamcp.Server, def *spec.Server, in metamcp.ServerInput) []string {
	var d []string
	if deref(cur.Description) != *in.Description {
		d = append(d, "description")
	}
	if cur.Type != def.Type {
		d = append(d, "type")
	}
	if def.Type == spec.TypeStdio {
		if deref(cur.Command) != def.Command {
			d = append(d, "command")
		}
		if !slices.Equal(cur.Args, def.Args) && (len(cur.Args) > 0 || len(def.Args) > 0) {
			d = append(d, "args")
		}
		if !maps.Equal(cur.Env, def.Env) && (len(cur.Env) > 0 || len(def.Env) > 0) {
			d = append(d, "env")
		}
	} else if deref(cur.URL) != def.URL {
		d = append(d, "url")
	}
	if !maps.Equal(cur.Headers, def.Headers) && (len(cur.Headers) > 0 || len(def.Headers) > 0) {
		d = append(d, "headers")
	}
	if def.BearerToken != nil && deref(cur.BearerToken) != *def.BearerToken {
		d = append(d, "bearer_token")
	}
	switch {
	case def.Public && cur.UserID != nil:
		d = append(d, "public")
	case !def.Public && cur.UserID == nil:
		d = append(d, "private")
	case !def.Public && r.api.UserID() != "" && *cur.UserID != r.api.UserID():
		d = append(d, "owner")
	}
	return d
}

// syncNamespaces attaches every managed server to the namespaces it names,
// detaches it from the others, and sets its status. Servers mcpwatcher does
// not manage are never moved and keep their status.
func (r *Reconciler) syncNamespaces(ctx context.Context, owned map[string]managed, res *Result) error {
	list, err := r.api.ListNamespaces(ctx)
	if err != nil {
		return fmt.Errorf("list namespaces: %w", err)
	}
	known := map[string]bool{}
	for _, ns := range list {
		known[ns.Name] = true
	}

	// Namespaces named by a definition that do not exist yet.
	wantedBy := map[string][]string{} // namespace -> server uuids
	for _, m := range owned {
		if m.Def == nil {
			continue
		}
		for _, ns := range m.Def.Namespaces {
			wantedBy[ns] = append(wantedBy[ns], m.UUID)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(wantedBy)) {
		if known[name] {
			continue
		}
		if !r.opts.CreateNamespaces {
			res.problem(r.logger, "namespace %q does not exist (set CREATE_NAMESPACES=true to create it)", name)
			continue
		}
		uuids := slices.DeleteFunc(slices.Sorted(slices.Values(wantedBy[name])), isDryRunUUID)
		r.logger.Info("creating namespace", "namespace", name, "servers", len(uuids), "dry_run", r.opts.DryRun)
		res.Changes++
		if r.opts.DryRun {
			continue
		}
		// Only defined servers are added, and new mappings start ACTIVE.
		if _, err := r.api.CreateNamespace(ctx, name, uuids); err != nil {
			res.problem(r.logger, "create namespace %q: %v", name, err)
		}
	}

	for _, entry := range list {
		if err := r.syncNamespace(ctx, entry, owned, res); err != nil {
			return err
		}
	}
	return nil
}

func (r *Reconciler) syncNamespace(ctx context.Context, entry metamcp.Namespace, owned map[string]managed, res *Result) error {
	ns, err := r.api.GetNamespace(ctx, entry.UUID)
	if err != nil {
		return fmt.Errorf("get namespace %q: %w", entry.Name, err)
	}
	log := r.logger.With("namespace", ns.Name)

	current := map[string]string{} // uuid -> status
	for _, s := range ns.Servers {
		current[s.UUID] = s.Status
	}

	// Target membership: unmanaged servers stay, orphaned managed servers stay
	// where they are, defined servers go where their definition says.
	var target []string
	for _, s := range ns.Servers {
		m, isOwned := owned[s.UUID]
		if !isOwned {
			if _, _, isManaged := describe(s.Server); isManaged {
				continue // deleted this round
			}
			target = append(target, s.UUID)
			continue
		}
		if m.Def == nil || slices.Contains(m.Def.Namespaces, ns.Name) {
			target = append(target, s.UUID)
		}
	}
	var added, removed []string
	for _, m := range sortedOwned(owned) {
		if m.Def == nil || isDryRunUUID(m.UUID) || !slices.Contains(m.Def.Namespaces, ns.Name) {
			continue
		}
		if _, in := current[m.UUID]; !in {
			target = append(target, m.UUID)
			added = append(added, m.Name)
		}
	}
	for _, s := range ns.Servers {
		if !slices.Contains(target, s.UUID) {
			removed = append(removed, s.Name)
		}
	}
	for _, m := range sortedOwned(owned) {
		if m.Def != nil && isDryRunUUID(m.UUID) && slices.Contains(m.Def.Namespaces, ns.Name) {
			added = append(added, m.Name) // only reported in dry-run mode
		}
	}

	if len(added) > 0 || len(removed) > 0 {
		log.Info("updating namespace servers", "added", added, "removed", removed, "dry_run", r.opts.DryRun)
		res.Changes++
		if !r.opts.DryRun {
			if err := r.replaceServers(ctx, ns, target, res); err != nil {
				res.problem(r.logger, "update namespace %q: %v", ns.Name, err)
				return nil
			}
			// MetaMCP has set every server ACTIVE. Restore INACTIVE on the
			// servers mcpwatcher does not decide about; the loop below
			// handles the others.
			for _, uuid := range target {
				before := current[uuid]
				current[uuid] = metamcp.StatusActive
				m, isOwned := owned[uuid]
				decides := isOwned && (m.Def != nil || m.Orphan)
				if before != metamcp.StatusInactive || decides {
					continue
				}
				if err := r.api.SetServerStatus(ctx, ns.UUID, uuid, metamcp.StatusInactive); err != nil {
					res.problem(r.logger, "restore INACTIVE status in namespace %q: %v", ns.Name, err)
					continue
				}
				current[uuid] = metamcp.StatusInactive
			}
		}
	}

	// Status of managed servers: ACTIVE while defined, INACTIVE when orphaned.
	for _, uuid := range target {
		m, isOwned := owned[uuid]
		if !isOwned || (m.Def == nil && !m.Orphan) {
			continue
		}
		want := metamcp.StatusActive
		if m.Orphan {
			want = metamcp.StatusInactive
		}
		have, in := current[uuid]
		if !in || have == want {
			continue
		}
		log.Info("setting server status", "server", m.Name, "status", want, "dry_run", r.opts.DryRun)
		res.Changes++
		if r.opts.DryRun {
			continue
		}
		if err := r.api.SetServerStatus(ctx, ns.UUID, uuid, want); err != nil {
			res.problem(r.logger, "set status of %q in namespace %q: %v", m.Name, ns.Name, err)
		}
	}
	return nil
}

// replaceServers sets the namespace's server list and restores the tool
// overrides (names, titles, descriptions, annotations) that MetaMCP drops when
// it rebuilds the tool mappings. Tool statuses survive on their own.
func (r *Reconciler) replaceServers(ctx context.Context, ns *metamcp.Namespace, target []string, res *Result) error {
	tools, err := r.api.GetNamespaceTools(ctx, ns.UUID)
	if err != nil {
		return fmt.Errorf("read tool overrides: %w", err)
	}
	if err := r.api.SetNamespaceServers(ctx, ns, target); err != nil {
		return err
	}
	for _, t := range tools {
		if !t.HasOverrides() || !slices.Contains(target, t.ServerUUID) {
			continue
		}
		if err := r.api.SetToolOverrides(ctx, ns.UUID, t); err != nil {
			res.problem(r.logger, "restore overrides of tool %q in namespace %q: %v", t.Name, ns.Name, err)
		}
	}
	return nil
}

// describe returns the user-facing description, the marker source and whether
// mcpwatcher manages the server.
func describe(s metamcp.Server) (description, source string, ok bool) {
	return spec.ParseMarker(deref(s.Description))
}

func sortedOwned(owned map[string]managed) []managed {
	out := slices.Collect(maps.Values(owned))
	slices.SortFunc(out, func(a, b managed) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func isDryRunUUID(uuid string) bool { return strings.HasPrefix(uuid, "dry-run:") }

func (res *Result) problem(logger *slog.Logger, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	logger.Error(msg)
	res.Problems = append(res.Problems, msg)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func nonNilMap(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

func nonNilSlice(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
