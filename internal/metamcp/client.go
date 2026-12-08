// Package metamcp is a small client for the MetaMCP admin API.
//
// MetaMCP has no documented admin API: its web UI talks tRPC to the backend,
// and that tRPC surface (/trpc/frontend.<router>.<procedure>) is what this
// package speaks. Every admin procedure needs a better-auth session cookie; an
// API key only opens the MCP gateway, never the admin API. A session is opened
// by posting email and password to /api/auth/sign-in/email.
//
// Wire format (tRPC v11, no transformer): a batch of one. Queries are GET with
// ?batch=1&input={"0":<input>}, mutations are POST with the same body, and the
// answer is [{"result":{"data":...}}] or [{"error":{...}}].
package metamcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Errors callers may match on.
var (
	ErrUnauthorized = errors.New("metamcp: unauthorized")
	ErrRateLimited  = errors.New("metamcp: rate limited")
)

// Client is safe for concurrent use.
type Client struct {
	baseURL  string
	email    string
	password string
	http     *http.Client

	mu sync.Mutex
	// cookie is the raw Cookie header of the session. It is kept by hand
	// rather than in a cookie jar: when MetaMCP's APP_URL is https, better-auth
	// marks the cookie Secure, and a jar would then never send it to an
	// internal http:// address such as http://metamcp:12008.
	cookie string
	userID string
}

// New creates a client for the MetaMCP instance at baseURL.
func New(baseURL, email, password string) *Client {
	return &Client{
		baseURL:  strings.TrimRight(baseURL, "/"),
		email:    email,
		password: password,
		http:     &http.Client{Timeout: 30 * time.Second},
	}
}

// UserID returns the id of the signed-in user, empty before the first sign-in.
func (c *Client) UserID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.userID
}

// SignIn opens a new session.
func (c *Client) SignIn(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.signInLocked(ctx)
}

func (c *Client) signInLocked(ctx context.Context) error {
	body, err := json.Marshal(map[string]string{"email": c.email, "password": c.password})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/auth/sign-in/email", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("metamcp: sign-in: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	payload, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		return fmt.Errorf("%w: sign-in throttled by better-auth", ErrRateLimited)
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		// The body only carries a code such as INVALID_EMAIL_OR_PASSWORD, never
		// the submitted credentials.
		return fmt.Errorf("%w: sign-in failed (HTTP %d): %s", ErrUnauthorized, resp.StatusCode, truncate(string(payload), 200))
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("metamcp: sign-in failed (HTTP %d): %s", resp.StatusCode, truncate(string(payload), 200))
	}

	var cookies []string
	for _, ck := range resp.Cookies() {
		if ck.Value != "" {
			cookies = append(cookies, ck.Name+"="+ck.Value)
		}
	}
	if len(cookies) == 0 {
		return errors.New("metamcp: sign-in returned no session cookie")
	}
	c.cookie = strings.Join(cookies, "; ")

	var who struct {
		User struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	if json.Unmarshal(payload, &who) == nil {
		c.userID = who.User.ID
	}
	return nil
}

// Ping checks that MetaMCP answers. It does not need a session.
func (c *Client) Ping(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/health", nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("metamcp unreachable: %w", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode >= 500 {
		return fmt.Errorf("metamcp returned HTTP %d", resp.StatusCode)
	}
	return nil
}

// tRPCError is an error inside a tRPC envelope.
type tRPCError struct {
	Message string `json:"message"`
	Data    struct {
		Code string `json:"code"`
	} `json:"data"`
}

func (e *tRPCError) Error() string {
	if e.Data.Code != "" {
		return fmt.Sprintf("metamcp: %s: %s", e.Data.Code, e.Message)
	}
	return "metamcp: " + e.Message
}

// isQuery reports whether a procedure is a tRPC query (GET). Everything else
// is a mutation (POST); sending a query as POST returns 405.
func isQuery(proc string) bool {
	verb := proc[strings.LastIndex(proc, ".")+1:]
	return verb == "list" || strings.HasPrefix(verb, "get")
}

// call invokes a frontend procedure and decodes result.data into out. On 401
// it signs in again once, because sessions expire after 7 days without use.
func (c *Client) call(ctx context.Context, proc string, input, out any) error {
	c.mu.Lock()
	if c.cookie == "" {
		if err := c.signInLocked(ctx); err != nil {
			c.mu.Unlock()
			return err
		}
	}
	cookie := c.cookie
	c.mu.Unlock()

	err := c.do(ctx, proc, input, out, cookie)
	if !errors.Is(err, ErrUnauthorized) {
		return err
	}

	c.mu.Lock()
	if c.cookie == cookie { // nobody else renewed the session meanwhile
		if err := c.signInLocked(ctx); err != nil {
			c.mu.Unlock()
			return err
		}
	}
	cookie = c.cookie
	c.mu.Unlock()
	return c.do(ctx, proc, input, out, cookie)
}

func (c *Client) do(ctx context.Context, proc string, input, out any, cookie string) error {
	raw, err := json.Marshal(input)
	if err != nil {
		return fmt.Errorf("metamcp: encode input for %s: %w", proc, err)
	}
	// Batch-of-one envelope; MetaMCP uses no superjson transformer, so the
	// input is not wrapped in {"json": ...}.
	body := `{"0":` + string(raw) + `}`
	endpoint := c.baseURL + "/trpc/frontend." + proc + "?batch=1"

	var req *http.Request
	if isQuery(proc) {
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"&input="+url.QueryEscape(body), nil)
	} else {
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(body))
		if req != nil {
			req.Header.Set("Content-Type", "application/json")
		}
	}
	if err != nil {
		return err
	}
	req.Header.Set("Cookie", cookie)

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("metamcp: %s: %w", proc, err)
	}
	defer func() { _ = resp.Body.Close() }()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return fmt.Errorf("metamcp: read %s response: %w", proc, err)
	}

	var batch []struct {
		Result *struct {
			Data json.RawMessage `json:"data"`
		} `json:"result"`
		Error *tRPCError `json:"error"`
	}
	decodeErr := json.Unmarshal(payload, &batch)

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return fmt.Errorf("%w (%s)", ErrUnauthorized, proc)
	case http.StatusTooManyRequests:
		return fmt.Errorf("%w (%s)", ErrRateLimited, proc)
	default:
		if decodeErr == nil && len(batch) > 0 && batch[0].Error != nil {
			if batch[0].Error.Data.Code == "UNAUTHORIZED" {
				return fmt.Errorf("%w (%s)", ErrUnauthorized, proc)
			}
			return fmt.Errorf("%s: %w", proc, batch[0].Error)
		}
		return fmt.Errorf("metamcp: %s returned HTTP %d: %s", proc, resp.StatusCode, truncate(string(payload), 300))
	}
	if decodeErr != nil {
		return fmt.Errorf("metamcp: decode %s response: %w", proc, decodeErr)
	}
	if len(batch) == 0 {
		return fmt.Errorf("metamcp: empty response from %s", proc)
	}
	if batch[0].Error != nil {
		return fmt.Errorf("%s: %w", proc, batch[0].Error)
	}
	if batch[0].Result == nil {
		return fmt.Errorf("metamcp: %s returned neither result nor error", proc)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(batch[0].Result.Data, out); err != nil {
		return fmt.Errorf("metamcp: decode %s data: %w", proc, err)
	}
	return nil
}

// envelope is the {success, message, data} wrapper most procedures return.
// MetaMCP reports refusals as success:false with HTTP 200.
type envelope[T any] struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
	Data    T      `json:"data"`
}

func (e envelope[T]) err(proc string) error {
	if e.Success {
		return nil
	}
	if e.Message == "" {
		return fmt.Errorf("metamcp: %s failed", proc)
	}
	return fmt.Errorf("metamcp: %s: %s", proc, e.Message)
}

func callEnvelope[T any](ctx context.Context, c *Client, proc string, input any) (T, error) {
	var out envelope[T]
	if err := c.call(ctx, proc, input, &out); err != nil {
		return out.Data, err
	}
	return out.Data, out.err(proc)
}

// --- MCP servers -----------------------------------------------------------

// ListServers returns every server visible to the user.
func (c *Client) ListServers(ctx context.Context) ([]Server, error) {
	return callEnvelope[[]Server](ctx, c, "mcpServers.list", nil)
}

// CreateServer creates a server.
func (c *Client) CreateServer(ctx context.Context, in ServerInput) (*Server, error) {
	body, err := serverBody(in, "")
	if err != nil {
		return nil, err
	}
	return callEnvelope[*Server](ctx, c, "mcpServers.create", body)
}

// UpdateServer updates a server in place. Fields left nil are not changed.
func (c *Client) UpdateServer(ctx context.Context, uuid string, in ServerInput) (*Server, error) {
	body, err := serverBody(in, uuid)
	if err != nil {
		return nil, err
	}
	return callEnvelope[*Server](ctx, c, "mcpServers.update", body)
}

// DeleteServer deletes a server, which also detaches it from all namespaces.
func (c *Client) DeleteServer(ctx context.Context, uuid string) error {
	_, err := callEnvelope[json.RawMessage](ctx, c, "mcpServers.delete", map[string]string{"uuid": uuid})
	return err
}

func serverBody(in ServerInput, uuid string) (map[string]any, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	body := map[string]any{}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, err
	}
	// omitempty drops empty maps and slices, but an update must be able to
	// clear them, so they are always sent when non-nil.
	if in.Args != nil {
		body["args"] = in.Args
	}
	if in.Env != nil {
		body["env"] = in.Env
	}
	if in.Headers != nil {
		body["headers"] = in.Headers
	}
	switch in.Owner {
	case OwnerKeep:
	case OwnerPublic:
		body["user_id"] = nil
	default:
		body["user_id"] = in.Owner
	}
	if uuid != "" {
		body["uuid"] = uuid
	}
	return body, nil
}

// --- Namespaces --------------------------------------------------------------

// ListNamespaces returns every namespace visible to the user, without servers.
func (c *Client) ListNamespaces(ctx context.Context) ([]Namespace, error) {
	return callEnvelope[[]Namespace](ctx, c, "namespaces.list", nil)
}

// GetNamespace returns a namespace with its servers and their status.
func (c *Client) GetNamespace(ctx context.Context, uuid string) (*Namespace, error) {
	return callEnvelope[*Namespace](ctx, c, "namespaces.get", map[string]string{"uuid": uuid})
}

// CreateNamespace creates a namespace owned by the signed-in user.
func (c *Client) CreateNamespace(ctx context.Context, name string, serverUUIDs []string) (*Namespace, error) {
	return callEnvelope[*Namespace](ctx, c, "namespaces.create", map[string]any{
		"name":           name,
		"mcpServerUuids": nonNil(serverUUIDs),
	})
}

// SetNamespaceServers replaces the server list of a namespace. MetaMCP then
// resets every server's status in it to ACTIVE and drops tool overrides; it
// keeps tool statuses. Callers restore the rest.
func (c *Client) SetNamespaceServers(ctx context.Context, ns *Namespace, serverUUIDs []string) error {
	body := map[string]any{
		"uuid":           ns.UUID,
		"name":           ns.Name,
		"mcpServerUuids": nonNil(serverUUIDs),
	}
	if ns.Description != nil {
		body["description"] = *ns.Description
	}
	_, err := callEnvelope[json.RawMessage](ctx, c, "namespaces.update", body)
	return err
}

// SetServerStatus sets a server ACTIVE or INACTIVE within a namespace.
func (c *Client) SetServerStatus(ctx context.Context, namespaceUUID, serverUUID, status string) error {
	_, err := callEnvelope[json.RawMessage](ctx, c, "namespaces.updateServerStatus", map[string]string{
		"namespaceUuid": namespaceUUID,
		"serverUuid":    serverUUID,
		"status":        status,
	})
	return err
}

// GetNamespaceTools returns the tools of a namespace with their overrides.
func (c *Client) GetNamespaceTools(ctx context.Context, namespaceUUID string) ([]NamespaceTool, error) {
	return callEnvelope[[]NamespaceTool](ctx, c, "namespaces.getTools", map[string]string{"namespaceUuid": namespaceUUID})
}

// SetToolOverrides writes the overrides of one tool in a namespace.
func (c *Client) SetToolOverrides(ctx context.Context, namespaceUUID string, t NamespaceTool) error {
	_, err := callEnvelope[json.RawMessage](ctx, c, "namespaces.updateToolOverrides", map[string]any{
		"namespaceUuid":       namespaceUUID,
		"toolUuid":            t.UUID,
		"serverUuid":          t.ServerUUID,
		"overrideName":        t.OverrideName,
		"overrideTitle":       t.OverrideTitle,
		"overrideDescription": t.OverrideDescription,
		"overrideAnnotations": t.OverrideAnnotations,
	})
	return err
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
