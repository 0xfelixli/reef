package admin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/0xfelixli/reef/internal/config"
	"github.com/0xfelixli/reef/internal/gateway"
)

func TestWebUIServed(t *testing.T) {
	cfg := config.DefaultConfig()
	gw := gateway.New(cfg, "", nil)
	srv := NewServer(gw)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("expected text/html, got %s", rec.Header().Get("Content-Type"))
	}
	if !strings.Contains(rec.Body.String(), "reef") {
		t.Fatalf("expected WebUI HTML body")
	}
}
