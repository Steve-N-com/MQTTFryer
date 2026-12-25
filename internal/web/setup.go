package web

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Steve-N-com/MQTTFryer/internal/discovery"
	"github.com/Steve-N-com/MQTTFryer/internal/homeid"
)

// setupSession holds a temporary HomeID client, expiry and resolved
// appliances until explicit provisioning, cancellation or expiration.
type setupSession struct {
	client     *homeid.Client
	expires    time.Time
	appliances []homeid.Appliance
}

// setupState serializes the administrator's setup sessions and rate limit.
type setupState struct {
	mu        sync.Mutex
	sessions  map[string]*setupSession
	lastStart time.Time
}

// setup handles authenticated LAN discovery and HomeID start, verify,
// apply and cancel requests. It validates request origin and size, limits
// session lifetime, and saves credentials only for an explicitly selected
// configured device.
func (s *Server) setup(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "method not allowed", 405)
		return
	}
	media, _, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if e != nil || media != "application/json" || r.Header.Get("X-MQTTFryer-Config") != "1" || strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") || !s.Store.Writable() {
		http.Error(w, "setup requires writable configuration and same-origin request", 403)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	var req struct {
		Email     string
		Code      string
		Session   string
		Index     int
		Device    string
		Migration bool
		Cloud     bool
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF {
		http.Error(w, "invalid setup request", 400)
		return
	}
	respond := func(x any) { w.Header().Set("Content-Type", "application/json"); _ = json.NewEncoder(w).Encode(x) }
	if r.URL.Path == "/api/discover" {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		slog.Info("LAN device discovery started")
		devices, e := discovery.Scan(ctx)
		if e != nil {
			slog.Warn("LAN device discovery failed")
			http.Error(w, "LAN discovery unavailable", 502)
			return
		}
		slog.Info("LAN device discovery completed", "devices", len(devices))
		respond(devices)
		return
	}
	// One authenticated administrator can only have one cloud setup in flight.
	s.setupState.mu.Lock()
	defer s.setupState.mu.Unlock()
	now := time.Now()
	for k, v := range s.setupState.sessions {
		if now.After(v.expires) {
			v.client.Close()
			delete(s.setupState.sessions, k)
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 75*time.Second)
	defer cancel()
	switch r.URL.Path {
	case "/api/homeid/start":
		if now.Sub(s.setupState.lastStart) < 30*time.Second {
			slog.Warn("HomeID code request rate limited")
			http.Error(w, "wait before requesting another code", 429)
			return
		}
		s.setupState.lastStart = now
		for k, v := range s.setupState.sessions {
			v.client.Close()
			delete(s.setupState.sessions, k)
		}
		c := homeid.New()
		if e := c.Start(ctx, strings.TrimSpace(req.Email)); e != nil {
			c.Close()
			http.Error(w, e.Error(), 502)
			return
		}
		id := homeid.Nonce()
		s.setupState.sessions = map[string]*setupSession{id: {client: c, expires: now.Add(5 * time.Minute)}}
		// Expire even if the administrator closes the browser and never returns.
		time.AfterFunc(5*time.Minute, func() {
			s.setupState.mu.Lock()
			defer s.setupState.mu.Unlock()
			if session := s.setupState.sessions[id]; session != nil {
				session.client.Close()
				delete(s.setupState.sessions, id)
			}
		})
		respond(map[string]string{"session": id})
	case "/api/homeid/verify":
		v := s.setupState.sessions[req.Session]
		if v == nil || v.appliances != nil {
			slog.Warn("HomeID verification ignored; setup expired or already verified")
			http.Error(w, "setup expired or already verified", 400)
			return
		}
		list, e := v.client.Finish(ctx, strings.TrimSpace(req.Code))
		if e != nil {
			v.client.Close()
			delete(s.setupState.sessions, req.Session)
			http.Error(w, e.Error(), 502)
			return
		}
		v.appliances = list
		// Keep tokens in memory only until apply/cancel or expiry when a migration lookup is available.
		hasMigration := false
		for _, a := range list {
			if (a.IoT && a.ID != "" && a.Supported()) || v.client.CloudAvailable(a) {
				hasMigration = true
			}
		}
		if !hasMigration {
			v.client.Close()
		}
		type item struct {
			Label       string `json:"label"`
			Model       string `json:"model"`
			Firmware    string `json:"firmware"`
			Credentials bool   `json:"credentials"`
			Migration   bool   `json:"migration"`
			Cloud       bool   `json:"cloud"`
		}
		items := []item{}
		for _, a := range list {
			c := a.Credentials()
			name := a.Name
			if name == "" {
				name = a.FriendlyName
			}
			cloud := v.client.CloudAvailable(a)
			local := c.ID != "" && c.Secret != ""
			migration := a.IoT && a.ID != "" && a.Supported() && !a.CloudOnly() && !cloud
			items = append(items, item{name, a.Model, a.Firmware, local, migration, cloud})
		}
		respond(items)
	case "/api/homeid/apply":
		v := s.setupState.sessions[req.Session]
		if v == nil || req.Index < 0 || req.Index >= len(v.appliances) {
			http.Error(w, "setup selection expired or invalid", 400)
			return
		}
		a := v.appliances[req.Index]
		if req.Cloud {
			if req.Migration {
				http.Error(w, "choose one setup method", 400)
				return
			}
			thing, refresh, e := v.client.CloudProvision(a)
			if e != nil {
				http.Error(w, e.Error(), 400)
				return
			}
			if e = s.Store.ProvisionCloud(req.Device, thing, refresh, a.DetectedModel()); e != nil {
				http.Error(w, "cloud configuration could not be saved", 400)
				return
			}
			slog.Info("HomeID FUSION relay configured", "device", req.Device)
			v.client.Close()
			delete(s.setupState.sessions, req.Session)
			w.WriteHeader(204)
			return
		}
		targetOK := false
		for _, d := range s.Store.Get().Devices {
			if d.Key() == req.Device && d.Host != "" {
				targetOK = true
			}
		}
		if !targetOK {
			http.Error(w, "configure the target device and local address first", 400)
			return
		}
		c := a.Credentials()
		if (c.ID == "" || c.Secret == "") && req.Migration {
			if a.CloudOnly() || v.client.CloudAvailable(a) {
				http.Error(w, "use FUSION cloud relay instead of migration", 400)
				return
			}
			var e error
			c, e = v.client.MigrationCredentials(ctx, a)
			if e != nil {
				http.Error(w, e.Error(), 502)
				return
			}
		}
		if c.ID == "" || c.Secret == "" {
			http.Error(w, "no local credentials; manual setup required", 400)
			return
		}
		if e := s.Store.Provision(req.Device, c.ID, c.Secret, c.Key, a.DetectedModel()); e != nil {
			slog.Warn("HomeID credentials could not be saved")
			http.Error(w, e.Error(), 400)
			return
		}
		slog.Info("HomeID local credentials saved", "device", req.Device)
		v.client.Close()
		delete(s.setupState.sessions, req.Session)
		w.WriteHeader(204)
	case "/api/homeid/cancel":
		slog.Info("HomeID setup canceled")
		if v := s.setupState.sessions[req.Session]; v != nil {
			v.client.Close()
			delete(s.setupState.sessions, req.Session)
		}
		w.WriteHeader(204)
	default:
		http.NotFound(w, r)
	}
}
