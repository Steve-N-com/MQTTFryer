package web

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Steve-N-com/MQTTFryer/internal/config"
)

type Server struct{ Store *config.Store }

func secureEqual(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	cfg := s.Store.Get()
	if r.URL.Path == "/healthz" {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
		return
	}
	// Setup is intentionally locked without a configured password hash.
	// Hash format: sha256:<64 hex chars>; suitable only for initial scaffolding.
	if cfg.Web.PasswordHash == "" {
		if !(cfg.Web.AllowInsecureLocalSetup && (strings.HasPrefix(cfg.Web.Listen, "127.0.0.1:") || strings.HasPrefix(cfg.Web.Listen, "localhost:"))) {
			http.Error(w, "web administration locked: configure password_hash", http.StatusServiceUnavailable)
			return
		}
	} else {
		u, p, ok := r.BasicAuth()
		sum := sha256.Sum256([]byte(p))
		if !ok || !secureEqual(u, cfg.Web.Username) || !secureEqual(cfg.Web.PasswordHash, "sha256:"+hex.EncodeToString(sum[:])) {
			w.Header().Set("WWW-Authenticate", `Basic realm="MQTTFryer"`)
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
	}
	if r.URL.Path == "/api/config" {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"config": cfg, "writable": s.Store.Writable()})
			return
		}
		if r.Method != http.MethodPut {
			http.Error(w, "method not allowed", 405)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		var next config.Config
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&next); err != nil {
			http.Error(w, "invalid JSON", 400)
			return
		}
		if err := s.Store.Update(next); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'")
	_, _ = io.WriteString(w, `<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>MQTTFryer</title><style>body{font:16px system-ui;max-width:950px;margin:3rem auto;padding:0 1rem;background:#111827;color:#e5e7eb}textarea{width:100%;height:380px;background:#1f2937;color:#e5e7eb;padding:1rem;box-sizing:border-box}button{padding:.75rem 1rem}pre{white-space:pre-wrap}</style><h1>MQTTFryer</h1><p>Configuration editor (JSON). Philips device adapter is not yet implemented.</p><p id="status"></p><textarea id="editor" spellcheck="false"></textarea><p><button id="save">Save configuration</button></p><script>let writable=false;async function load(){let r=await fetch('/api/config');if(!r.ok){document.querySelector('#status').textContent='Failed to load';return}let x=await r.json();writable=x.writable;document.querySelector('#editor').value=JSON.stringify(x.config,null,2);document.querySelector('#save').disabled=!writable;document.querySelector('#status').textContent=writable?'Configuration writable':'Configuration read-only'}document.querySelector('#save').onclick=async()=>{let x;try{x=JSON.parse(document.querySelector('#editor').value)}catch(e){alert('Invalid JSON');return}let r=await fetch('/api/config',{method:'PUT',headers:{'Content-Type':'application/json'},body:JSON.stringify(x)});document.querySelector('#status').textContent=r.ok?'Saved on disk; restart required for changes to take effect':await r.text()};load();</script></html>`)
	_ = html.EscapeString
	_ = fmt.Sprint
	_ = time.Second
}
