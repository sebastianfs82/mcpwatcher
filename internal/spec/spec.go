// Package spec defines the desired state of an MCP server as the providers
// (Docker labels, configuration files) describe it, independent of how
// MetaMCP stores it.
package spec

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// Server types accepted by MetaMCP.
const (
	TypeStdio          = "STDIO"
	TypeSSE            = "SSE"
	TypeStreamableHTTP = "STREAMABLE_HTTP"
)

// Sources a server can come from. The source is recorded in MetaMCP (see
// Marker) so that a later run knows which provider is responsible for it.
const (
	SourceDocker = "docker"
	SourceFile   = "file"
)

// Server is the desired state of one MetaMCP MCP server.
type Server struct {
	Name        string
	Type        string
	Description string

	// URL is used by SSE and STREAMABLE_HTTP servers.
	URL string

	// Command, Args and Env are used by STDIO servers, which MetaMCP runs
	// inside its own container.
	Command string
	Args    []string
	Env     map[string]string

	// Headers are sent by MetaMCP with every request to the server.
	Headers map[string]string

	// BearerToken is sent as "Authorization: Bearer <token>". nil leaves the
	// token stored in MetaMCP untouched, so a token entered in the UI survives.
	BearerToken *string

	// Namespaces lists the MetaMCP namespaces the server is attached to.
	Namespaces []string

	// Public makes the server visible to all MetaMCP users instead of only the
	// user mcpwatcher signs in as.
	Public bool

	// Source is SourceDocker or SourceFile.
	Source string
	// Origin names where the definition came from (container or file name),
	// for log messages only.
	Origin string
}

var (
	namePattern         = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
	consecutiveUnderbar = regexp.MustCompile(`_{2,}`)
)

// NormalizeType maps the spellings MetaMCP's own importer accepts onto the
// enum values: "http", "streamable-http", "streamable_http" and
// "streamableHttp" all mean STREAMABLE_HTTP, "std" means STDIO.
func NormalizeType(t string) (string, error) {
	switch strings.ToUpper(strings.NewReplacer("-", "_").Replace(strings.TrimSpace(t))) {
	case "", "STREAMABLE_HTTP", "STREAMABLEHTTP", "HTTP":
		return TypeStreamableHTTP, nil
	case "SSE":
		return TypeSSE, nil
	case "STDIO", "STD":
		return TypeStdio, nil
	}
	return "", fmt.Errorf("unsupported type %q: must be STREAMABLE_HTTP, SSE or STDIO", t)
}

// Validate mirrors MetaMCP's server-side validation, so a bad definition is
// reported with its origin instead of as an opaque API error.
func (s *Server) Validate() error {
	if s.Name == "" {
		return fmt.Errorf("name is required")
	}
	if !namePattern.MatchString(s.Name) {
		return fmt.Errorf("invalid name %q: only letters, digits, _ and - are allowed", s.Name)
	}
	if consecutiveUnderbar.MatchString(s.Name) {
		return fmt.Errorf("invalid name %q: consecutive underscores are not allowed", s.Name)
	}
	switch s.Type {
	case TypeStdio:
		if strings.TrimSpace(s.Command) == "" {
			return fmt.Errorf("server %q: command is required for type STDIO", s.Name)
		}
	case TypeSSE, TypeStreamableHTTP:
		if strings.TrimSpace(s.URL) == "" {
			return fmt.Errorf("server %q: url is required for type %s", s.Name, s.Type)
		}
		u, err := url.Parse(s.URL)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return fmt.Errorf("server %q: invalid url %q", s.Name, s.URL)
		}
	default:
		return fmt.Errorf("server %q: unsupported type %q", s.Name, s.Type)
	}
	for _, ns := range s.Namespaces {
		if strings.TrimSpace(ns) == "" {
			return fmt.Errorf("server %q: empty namespace name", s.Name)
		}
	}
	return nil
}

// SplitList splits a comma-separated value, trimming whitespace, dropping
// empty entries and duplicates while keeping the order.
func SplitList(v string) []string {
	var out []string
	for _, part := range strings.Split(v, ",") {
		p := strings.TrimSpace(part)
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Ownership marker
// ---------------------------------------------------------------------------

// MetaMCP has no field to record who manages a server, so mcpwatcher appends a
// marker to the description: "Photos and albums [mcpwatcher:docker]". The
// marker identifies the servers mcpwatcher may change or remove, and the source
// decides what happens when the definition disappears.
var markerPattern = regexp.MustCompile(`\s*\[mcpwatcher:(docker|file)\]\s*$`)

// WithMarker returns the description as stored in MetaMCP.
func WithMarker(description, source string) string {
	m := "[mcpwatcher:" + source + "]"
	if description == "" {
		return m
	}
	return description + " " + m
}

// ParseMarker splits a stored description into the user-facing description and
// the source of the marker; ok is false for servers mcpwatcher does not manage.
func ParseMarker(stored string) (description, source string, ok bool) {
	m := markerPattern.FindStringSubmatchIndex(stored)
	if m == nil {
		return stored, "", false
	}
	return stored[:m[0]], stored[m[2]:m[3]], true
}
