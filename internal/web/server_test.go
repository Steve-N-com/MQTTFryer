package web

import (
	"github.com/Steve-N-com/MQTTFryer/internal/config"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLockedWithoutCredentials(t *testing.T) {
	s, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	out := httptest.NewRecorder()
	(&Server{Store: s}).ServeHTTP(out, req)
	if out.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d", out.Code)
	}
}
func TestHealth(t *testing.T) {
	s, _ := config.Open(t.TempDir())
	out := httptest.NewRecorder()
	(&Server{Store: s}).ServeHTTP(out, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if out.Code != 200 {
		t.Fatalf("got %d", out.Code)
	}
}
