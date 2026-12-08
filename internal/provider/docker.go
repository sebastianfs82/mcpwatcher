// Package provider turns Docker labels and configuration files into desired
// server definitions.
package provider

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/events"
	"github.com/docker/docker/api/types/filters"

	"github.com/sebastianfs82/mcpwatcher/internal/spec"
)

// DockerAPI is the subset of the Docker client the provider uses.
type DockerAPI interface {
	ContainerList(ctx context.Context, opts container.ListOptions) ([]container.Summary, error)
	Events(ctx context.Context, opts events.ListOptions) (<-chan events.Message, <-chan error)
}

// DockerOptions configure the label provider.
type DockerOptions struct {
	Prefix            string // label prefix without the dot, e.g. "metamcp"
	DefaultPort       int
	DefaultPath       string
	DefaultNamespaces []string
}

// Docker reads server definitions from the labels of running containers.
type Docker struct {
	api    DockerAPI
	opts   DockerOptions
	logger *slog.Logger
}

// NewDocker creates a Docker label provider.
func NewDocker(api DockerAPI, opts DockerOptions, logger *slog.Logger) *Docker {
	return &Docker{api: api, opts: opts, logger: logger}
}

func (d *Docker) label(name string) string { return d.opts.Prefix + "." + name }

// Load returns the servers of all running containers with <prefix>.enabled=true.
// Containers with invalid labels are logged and skipped; the error is only set
// when Docker itself cannot be queried, so that the caller does not mistake an
// unreachable daemon for "every container stopped".
func (d *Docker) Load(ctx context.Context) ([]spec.Server, error) {
	containers, err := d.api.ContainerList(ctx, container.ListOptions{
		Filters: filters.NewArgs(filters.Arg("label", d.label("enabled"))),
	})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}

	var servers []spec.Server
	for _, c := range containers {
		if c.State != container.StateRunning {
			continue
		}
		name := containerName(c)
		srv, enabled, err := d.FromLabels(name, c.Labels)
		if err != nil {
			d.logger.Error("invalid labels, container skipped", "container", name, "error", err)
			continue
		}
		if enabled {
			servers = append(servers, *srv)
		}
	}
	slices.SortFunc(servers, func(a, b spec.Server) int { return strings.Compare(a.Origin, b.Origin) })
	return servers, nil
}

// FromLabels builds a server definition from a container's labels. enabled is
// false when <prefix>.enabled is not true.
func (d *Docker) FromLabels(containerName string, labels map[string]string) (srv *spec.Server, enabled bool, err error) {
	get := func(k string) string { return strings.TrimSpace(labels[d.label(k)]) }

	if v := get("enabled"); v == "" {
		return nil, false, nil
	} else if on, err := strconv.ParseBool(v); err != nil {
		return nil, false, fmt.Errorf("invalid %s value %q", d.label("enabled"), v)
	} else if !on {
		return nil, false, nil
	}

	typ, err := spec.NormalizeType(get("type"))
	if err != nil {
		return nil, true, fmt.Errorf("%s: %w", d.label("type"), err)
	}
	if typ == spec.TypeStdio {
		return nil, true, fmt.Errorf("%s: STDIO servers run inside MetaMCP and cannot come from a container; define them in a configuration file", d.label("type"))
	}

	srv = &spec.Server{
		Name:        get("name"),
		Type:        typ,
		Description: get("description"),
		URL:         get("url"),
		Headers:     map[string]string{},
		Namespaces:  d.opts.DefaultNamespaces,
		Source:      spec.SourceDocker,
		Origin:      containerName,
	}
	if srv.Name == "" {
		srv.Name = containerName
	}

	if srv.URL == "" {
		host := get("host")
		if host == "" {
			host = containerName
		}
		scheme := strings.ToLower(get("scheme"))
		switch scheme {
		case "":
			scheme = "http"
		case "http", "https":
		default:
			return nil, true, fmt.Errorf("invalid %s value %q: want http or https", d.label("scheme"), get("scheme"))
		}
		port := d.opts.DefaultPort
		if p := get("port"); p != "" {
			port, err = strconv.Atoi(p)
			if err != nil || port < 1 || port > 65535 {
				return nil, true, fmt.Errorf("invalid %s value %q", d.label("port"), p)
			}
		}
		path := d.opts.DefaultPath
		if p, ok := labels[d.label("path")]; ok {
			path = strings.TrimSpace(p)
			if path != "" && !strings.HasPrefix(path, "/") {
				path = "/" + path
			}
		}
		srv.URL = fmt.Sprintf("%s://%s:%d%s", scheme, host, port, path)
	} else {
		for _, k := range []string{"host", "port", "path", "scheme"} {
			if get(k) != "" {
				return nil, true, fmt.Errorf("%s and %s are mutually exclusive", d.label("url"), d.label(k))
			}
		}
	}

	// The bearer token is only managed when the label exists. An empty value
	// clears it; no label at all keeps a token entered in the MetaMCP UI.
	if v, ok := labels[d.label("bearer-token")]; ok {
		tok := strings.TrimSpace(v)
		srv.BearerToken = &tok
	}

	headerPrefix := d.label("headers") + "."
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		if name, ok := strings.CutPrefix(k, headerPrefix); ok && name != "" {
			srv.Headers[name] = labels[k]
		}
	}

	if v, ok := labels[d.label("namespaces")]; ok {
		srv.Namespaces = spec.SplitList(v)
	}

	if v := get("public"); v != "" {
		srv.Public, err = strconv.ParseBool(v)
		if err != nil {
			return nil, true, fmt.Errorf("invalid %s value %q", d.label("public"), v)
		}
	}

	if err := srv.Validate(); err != nil {
		return nil, true, err
	}
	return srv, true, nil
}

// Watch calls trigger whenever a labelled container starts, stops or is
// removed. It reconnects with back-off until ctx ends.
func (d *Docker) Watch(ctx context.Context, trigger func(reason string)) {
	f := filters.NewArgs(
		filters.Arg("type", string(events.ContainerEventType)),
		filters.Arg("label", d.label("enabled")),
		filters.Arg("event", string(events.ActionStart)),
		filters.Arg("event", string(events.ActionDie)),
		filters.Arg("event", string(events.ActionDestroy)),
	)
	for attempt := 0; ctx.Err() == nil; attempt++ {
		eventCh, errCh := d.api.Events(ctx, events.ListOptions{Filters: f})
		if attempt > 0 {
			// Events may have been missed while disconnected.
			trigger("docker events reconnected")
		}
		err := d.consume(ctx, eventCh, errCh, trigger, func() { attempt = 0 })
		if ctx.Err() != nil {
			return
		}
		delay := min(time.Duration(1<<min(attempt, 6))*time.Second, time.Minute)
		d.logger.Error("docker event stream lost, reconnecting", "error", err, "delay", delay)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

func (d *Docker) consume(ctx context.Context, eventCh <-chan events.Message, errCh <-chan error, trigger func(string), connected func()) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-errCh:
			return err
		case ev, ok := <-eventCh:
			if !ok {
				return fmt.Errorf("event stream closed")
			}
			connected()
			name := ev.Actor.Attributes["name"]
			d.logger.Debug("container event", "action", ev.Action, "container", name)
			trigger(fmt.Sprintf("container %s %s", name, ev.Action))
		}
	}
}

func containerName(c container.Summary) string {
	if len(c.Names) > 0 {
		return strings.TrimPrefix(c.Names[0], "/")
	}
	if len(c.ID) > 12 {
		return c.ID[:12]
	}
	return c.ID
}
