package web

import (
	"bytes"
	"encoding/json"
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

func TestSetupRequiresAuthenticationAndCSRF(t *testing.T) {
	store, _ := config.Open(t.TempDir())
	pw := "fixture-admin-password"
	if e := store.UpdateSecrets(store.Get(), config.Secrets{WebPassword: &pw}); e != nil {
		t.Fatal(e)
	}
	s := &Server{Store: store}
	for _, path := range []string{"/api/discover", "/api/homeid/start", "/api/homeid/verify", "/api/homeid/apply", "/api/homeid/cancel"} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}"))
		out := httptest.NewRecorder()
		s.ServeHTTP(out, req)
		if out.Code != 401 {
			t.Fatalf("%s without auth: %d", path, out.Code)
		}
		req = httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}"))
		req.SetBasicAuth("admin", pw)
		out = httptest.NewRecorder()
		s.ServeHTTP(out, req)
		if out.Code != 403 {
			t.Fatalf("%s without CSRF: %d", path, out.Code)
		}
	}
}

func TestMQTTTLSWebConfiguration(t *testing.T) {
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pw := "fixture-admin-password"
	if err := store.UpdateSecrets(store.Get(), config.Secrets{WebPassword: &pw}); err != nil {
		t.Fatal(err)
	}
	s := &Server{Store: store}
	c := store.Get()
	c.MQTT.TLS = true
	c.MQTT.TLSCAFile = "/config/fixture-ca.pem"
	c.MQTT.TLSServerName = "broker.example.test"
	c.MQTT.TLSInsecureSkipVerify = true
	body, err := json.Marshal(map[string]any{"config": c})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/config", bytes.NewReader(body))
	req.SetBasicAuth("admin", pw)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-MQTTFryer-Config", "1")
	out := httptest.NewRecorder()
	s.ServeHTTP(out, req)
	if out.Code != http.StatusNoContent {
		t.Fatalf("save failed: %d", out.Code)
	}
	req = httptest.NewRequest(http.MethodGet, "/api/config", nil)
	req.SetBasicAuth("admin", pw)
	out = httptest.NewRecorder()
	s.ServeHTTP(out, req)
	var result struct{ Config config.Config }
	if out.Code != 200 || json.Unmarshal(out.Body.Bytes(), &result) != nil || result.Config.MQTT != c.MQTT {
		t.Fatal("TLS settings absent or incorrect in API response")
	}
}

func TestFooterShowsBuildVersion(t *testing.T) {
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pw := "fixture-admin-password"
	if err := store.UpdateSecrets(store.Get(), config.Secrets{WebPassword: &pw}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		version string
		want    string
	}{
		{"v0.0.42", "v0.0.42"},
		{"", "dev"},
		{"<test>&", "&lt;test&gt;&amp;"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.SetBasicAuth("admin", pw)
		out := httptest.NewRecorder()
		(&Server{Store: store, Version: tc.version}).ServeHTTP(out, req)
		if out.Code != http.StatusOK || !strings.Contains(out.Body.String(), "<footer>MQTTFryer "+tc.want+" · GPL-3.0") || strings.Contains(out.Body.String(), "{{BUILD_VERSION}}") {
			t.Fatalf("footer version %q missing or incorrectly escaped (HTTP %d)", tc.version, out.Code)
		}
	}
}

func TestApplicationIcon(t *testing.T) {
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Store: store}
	// The static icon is available even when administration is locked.
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost} {
		out := httptest.NewRecorder()
		s.ServeHTTP(out, httptest.NewRequest(method, "/favicon.svg", nil))
		switch method {
		case http.MethodGet:
			if out.Code != http.StatusOK || out.Body.String() != appIcon ||
				out.Header().Get("Content-Type") != "image/svg+xml" ||
				!strings.Contains(out.Body.String(), "<svg") {
				t.Fatal("embedded SVG not served correctly")
			}
			if !strings.Contains(out.Header().Get("Content-Security-Policy"), "sandbox") {
				t.Fatal("SVG response must have a restrictive content security policy")
			}
		case http.MethodHead:
			if out.Code != http.StatusOK || out.Body.Len() != 0 || out.Header().Get("Content-Type") != "image/svg+xml" {
				t.Fatal("invalid icon HEAD response")
			}
		case http.MethodPost:
			if out.Code != http.StatusMethodNotAllowed {
				t.Fatal("icon must be read-only")
			}
		}
	}
	pw := "fixture-admin-password"
	if err := store.UpdateSecrets(store.Get(), config.Secrets{WebPassword: &pw}); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	out := httptest.NewRecorder()
	s.ServeHTTP(out, req)
	if out.Code != http.StatusUnauthorized {
		t.Fatal("administration must still require authentication")
	}
	req.SetBasicAuth("admin", pw)
	out = httptest.NewRecorder()
	s.ServeHTTP(out, req)
	body := out.Body.String()
	if out.Code != http.StatusOK ||
		!strings.Contains(body, `rel="icon" type="image/svg+xml" href="/favicon.svg"`) ||
		!strings.Contains(body, `<img src="/favicon.svg"`) ||
		!strings.Contains(out.Header().Get("Content-Security-Policy"), "img-src 'self'") {
		t.Fatal("application header or favicon is missing")
	}
}
