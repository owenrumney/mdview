package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/owenrumney/mdview/render"
)

// echoBackend replies with the message it was sent.
type echoBackend struct{}

func (echoBackend) Reply(_ context.Context, _, message string, _ *chatSelection) (string, error) {
	return message, nil
}

func (echoBackend) Close() error { return nil }

// postChat sends body to a chat handler whose token is "secret".
func postChat(t *testing.T, opts render.Options, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	path := filepath.Join(t.TempDir(), "notes.md")
	if err := os.WriteFile(path, []byte("# Notes\n"), 0o600); err != nil {
		t.Fatalf("write markdown: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/chat", bytes.NewBufferString(body))
	req.Header.Set("X-Mdview-Token", token)
	rec := httptest.NewRecorder()
	handleChat(servedDocument{root: path}, "secret", opts, echoBackend{}).ServeHTTP(rec, req)
	return rec
}

func TestHandleChatRequiresToken(t *testing.T) {
	rec := postChat(t, render.Options{}, "", `{"message":"hello"}`)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusForbidden)
	}
}

func TestHandleChatRendersReplySafelyWhenDocumentAllowsUnsafeHTML(t *testing.T) {
	rec := postChat(t, render.Options{Unsafe: true}, "secret", `{"message":"<script>alert(1)</script>"}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	var res chatResponse
	if err := json.NewDecoder(rec.Body).Decode(&res); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if strings.Contains(res.ReplyHTML, "<script>") {
		t.Fatalf("reply HTML contains unsafe script: %q", res.ReplyHTML)
	}
}

func TestHandleChatReturnsBackendReply(t *testing.T) {
	rec := postChat(t, render.Options{}, "secret", `{"message":"summarise this"}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	var res chatResponse
	if err := json.NewDecoder(rec.Body).Decode(&res); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !strings.Contains(res.Reply, "summarise this") {
		t.Fatalf("reply = %q, want echoed message", res.Reply)
	}
}
