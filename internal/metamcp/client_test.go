package metamcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// newServer emulates MetaMCP's sign-in and tRPC endpoints.
func newServer(t *testing.T, handle func(proc string, input json.RawMessage) any) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var signIns atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/auth/sign-in/email", func(w http.ResponseWriter, r *http.Request) {
		var creds map[string]string
		_ = json.NewDecoder(r.Body).Decode(&creds)
		if creds["password"] != "pw" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"code":"INVALID_EMAIL_OR_PASSWORD"}`)
			return
		}
		n := signIns.Add(1)
		// Secure cookie, as better-auth sets it behind an https APP_URL.
		http.SetCookie(w, &http.Cookie{Name: "__Secure-better-auth.session_token", Value: "tok" + string('0'+rune(n)), Secure: true, HttpOnly: true})
		_, _ = io.WriteString(w, `{"user":{"id":"user-1"}}`)
	})
	mux.HandleFunc("/trpc/", func(w http.ResponseWriter, r *http.Request) {
		proc := strings.TrimPrefix(r.URL.Path, "/trpc/frontend.")
		ck, err := r.Cookie("__Secure-better-auth.session_token")
		if err != nil || ck.Value != "tok"+string('0'+rune(signIns.Load())) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `[{"error":{"message":"UNAUTHORIZED","data":{"code":"UNAUTHORIZED"}}}]`)
			return
		}
		var raw string
		if r.Method == http.MethodGet {
			raw = r.URL.Query().Get("input")
		} else {
			b, _ := io.ReadAll(r.Body)
			raw = string(b)
		}
		if r.URL.Query().Get("batch") != "1" {
			t.Errorf("%s: batch=1 missing", proc)
		}
		var batch map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &batch); err != nil {
			t.Errorf("%s: bad envelope %q", proc, raw)
		}
		wantGET := proc == "mcpServers.list" || proc == "namespaces.get" || proc == "namespaces.getTools" || proc == "namespaces.list"
		if (r.Method == http.MethodGet) != wantGET {
			t.Errorf("%s: wrong method %s", proc, r.Method)
		}
		_ = json.NewEncoder(w).Encode([]any{map[string]any{"result": map[string]any{"data": handle(proc, batch["0"])}}})
	})
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, `{"status":"ok"}`) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &signIns
}

func TestSignInAndSecureCookieOverHTTP(t *testing.T) {
	srv, _ := newServer(t, func(proc string, _ json.RawMessage) any {
		return map[string]any{"success": true, "data": []map[string]any{{"uuid": "u1", "name": "immich"}}}
	})
	c := New(srv.URL+"/", "a@b.c", "pw")
	got, err := c.ListServers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "immich" || c.UserID() != "user-1" {
		t.Errorf("got %+v user=%q", got, c.UserID())
	}
	if err := c.Ping(context.Background()); err != nil {
		t.Errorf("ping: %v", err)
	}
}

func TestWrongPassword(t *testing.T) {
	srv, _ := newServer(t, func(string, json.RawMessage) any { return nil })
	_, err := New(srv.URL, "a@b.c", "nope").ListServers(context.Background())
	if !errors.Is(err, ErrUnauthorized) || !strings.Contains(err.Error(), "INVALID_EMAIL_OR_PASSWORD") {
		t.Errorf("err = %v", err)
	}
}

func TestReSignInOnExpiredSession(t *testing.T) {
	srv, signIns := newServer(t, func(string, json.RawMessage) any {
		return map[string]any{"success": true, "data": []any{}}
	})
	c := New(srv.URL, "a@b.c", "pw")
	if _, err := c.ListServers(context.Background()); err != nil {
		t.Fatal(err)
	}
	signIns.Add(1) // server-side: the session the client holds is now stale
	if _, err := c.ListServers(context.Background()); err != nil {
		t.Fatalf("expected transparent re-sign-in, got %v", err)
	}
	if signIns.Load() != 3 {
		t.Errorf("sign-ins = %d", signIns.Load())
	}
}

func TestUpdateServerBody(t *testing.T) {
	var body map[string]any
	srv, _ := newServer(t, func(proc string, in json.RawMessage) any {
		if proc == "mcpServers.update" {
			_ = json.Unmarshal(in, &body)
		}
		return map[string]any{"success": true, "data": map[string]any{"uuid": "u1"}}
	})
	c := New(srv.URL, "a@b.c", "pw")
	u := "http://x/mcp"
	_, err := c.UpdateServer(context.Background(), "u1", ServerInput{
		Name: "x", Type: "STREAMABLE_HTTP", URL: &u, Headers: map[string]string{}, Owner: OwnerPublic,
	})
	if err != nil {
		t.Fatal(err)
	}
	if body["uuid"] != "u1" || body["url"] != u {
		t.Errorf("body = %v", body)
	}
	if v, ok := body["user_id"]; !ok || v != nil {
		t.Errorf("public must send user_id:null, body = %v", body)
	}
	if h, ok := body["headers"]; !ok || len(h.(map[string]any)) != 0 {
		t.Errorf("empty headers must be sent to clear them, body = %v", body)
	}
	if _, ok := body["bearerToken"]; ok {
		t.Errorf("nil bearer token must be omitted, body = %v", body)
	}
}

func TestEnvelopeFailure(t *testing.T) {
	srv, _ := newServer(t, func(string, json.RawMessage) any {
		return map[string]any{"success": false, "message": "Access denied"}
	})
	err := New(srv.URL, "a@b.c", "pw").DeleteServer(context.Background(), "u1")
	if err == nil || !strings.Contains(err.Error(), "Access denied") {
		t.Errorf("err = %v", err)
	}
}
