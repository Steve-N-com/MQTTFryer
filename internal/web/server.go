// Package web provides the embedded administration interface, authenticated
// configuration and status JSON endpoints, and temporary HomeID setup.
// The health endpoint and static application icon are intentionally
// unauthenticated; all other routes require the configured bcrypt credentials.
package web

import (
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"github.com/Steve-N-com/MQTTFryer/internal/config"
	"github.com/Steve-N-com/MQTTFryer/internal/mqtt"
	"golang.org/x/crypto/bcrypt"
	"html"
	"io"
	"mime"
	"net/http"
	"strings"
)

//go:embed index.html
var page string

//go:embed mqttfryer-icon.svg
var appIcon string

// Server serves the embedded UI and API using a private configuration store
// and the bridge monitor. It maintains temporary, in-memory setup sessions.
type Server struct {
	Store      *config.Store
	Monitor    *mqtt.Monitor
	Version    string
	setupState setupState
}

func secureEqual(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

// ServeHTTP authenticates administrative requests, serves the UI and
// dispatches API operations. Configuration writes require a same-origin
// JSON request and writable storage. Read-only status/configuration responses
// do not reveal saved credentials.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	// The public icon contains only static branding, so browsers can display
	// it even before the administrator authenticates.
	if r.URL.Path == "/favicon.svg" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, appIcon)
		}
		return
	}
	cfg := s.Store.Get()
	if r.URL.Path == "/healthz" {
		if r.Method != "GET" {
			http.Error(w, "method not allowed", 405)
			return
		}
		_, _ = w.Write([]byte("ok"))
		return
	}
	if cfg.Web.PasswordHash == "" {
		http.Error(w, "web administration locked: configure bcrypt password_hash using -hash-password", 503)
		return
	}
	u, p, ok := r.BasicAuth()
	if !ok || !secureEqual(u, cfg.Web.Username) || bcrypt.CompareHashAndPassword([]byte(cfg.Web.PasswordHash), []byte(p)) != nil {
		w.Header().Set("WWW-Authenticate", `Basic realm="MQTTFryer"`)
		http.Error(w, "authentication required", 401)
		return
	}
	switch r.URL.Path {
	case "/api/discover", "/api/homeid/start", "/api/homeid/verify", "/api/homeid/apply", "/api/homeid/cancel":
		s.setup(w, r)
		return
	case "/api/status":
		if r.Method != "GET" {
			http.Error(w, "method not allowed", 405)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if s.Monitor == nil {
			_ = json.NewEncoder(w).Encode(mqtt.Snapshot{})
			return
		}
		_ = json.NewEncoder(w).Encode(s.Monitor.Get())
		return
	case "/api/config":
		if r.Method == "GET" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"config": cfg, "writable": s.Store.Writable()})
			return
		}
		if r.Method != "PUT" {
			http.Error(w, "method not allowed", 405)
			return
		}
		media, _, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
		// Non-simple browser requests cannot be sent cross-origin without a successful CORS preflight.
		if e != nil || media != "application/json" || r.Header.Get("X-MQTTFryer-Config") != "1" || strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") {
			http.Error(w, "invalid configuration request", 403)
			return
		}
		if !s.Store.Writable() {
			http.Error(w, "read-only configuration", 403)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		var next struct {
			Config  config.Config  `json:"config"`
			Secrets config.Secrets `json:"secrets"`
		}
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if e := dec.Decode(&next); e != nil {
			http.Error(w, "invalid configuration JSON", 400)
			return
		}
		if e := dec.Decode(new(any)); e != io.EOF {
			http.Error(w, "unexpected trailing JSON", 400)
			return
		}
		if e := s.Store.UpdateSecrets(next.Config, next.Secrets); e != nil {
			http.Error(w, e.Error(), 400)
			return
		}
		w.WriteHeader(204)
		return
	case "/":
		if r.Method != "GET" {
			http.Error(w, "method not allowed", 405)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; img-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
		version := s.Version
		if version == "" {
			version = "dev"
		}
		_, _ = io.WriteString(w, strings.Replace(page, "{{BUILD_VERSION}}", html.EscapeString(version), 1))
		return
	default:
		http.NotFound(w, r)
	}
}
