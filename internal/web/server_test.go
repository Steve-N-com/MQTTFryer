package web

import (
	"github.com/Steve-N-com/MQTTFryer/internal/config"
	"net/http"
	"net/http/httptest"
	"strings"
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

func TestConfigSecretsAreWriteOnly(t *testing.T) {
	s, e := config.Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	c := s.Get()
	pw := "fixture-admin-password"
	mp := "fixture-mqtt-password"
	if e = s.UpdateSecrets(c, config.Secrets{WebPassword: &pw, MQTTPassword: &mp}); e != nil {
		t.Fatal(e)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	req.SetBasicAuth("admin", pw)
	out := httptest.NewRecorder()
	(&Server{Store: s}).ServeHTTP(out, req)
	if out.Code != 200 || strings.Contains(out.Body.String(), mp) || strings.Contains(out.Body.String(), s.Get().Web.PasswordHash) {
		t.Fatal("secret leaked or auth failed")
	}
	req = httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader("{}"))
	req.SetBasicAuth("admin", pw)
	out = httptest.NewRecorder()
	(&Server{Store: s}).ServeHTTP(out, req)
	if out.Code != 403 {
		t.Fatalf("expected CSRF rejection, got %d", out.Code)
	}
}
