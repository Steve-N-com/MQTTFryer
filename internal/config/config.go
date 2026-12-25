// Package config defines the YAML configuration and manages private,
// atomic updates to config.yaml. Runtime snapshots are protected by a
// mutex; JSON responses omit credential fields and operator revisions
// control when bridge workers must restart.
package config

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"golang.org/x/crypto/bcrypt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

// MQTT contains user-configurable broker connection, topic, QoS, TLS and
// retry settings. Password is stored in private YAML but omitted from JSON.
type MQTT struct {
	Host                  string `yaml:"host" json:"host"`
	Port                  int    `yaml:"port" json:"port"`
	Username              string `yaml:"username" json:"username"`
	Password              string `yaml:"password" json:"-"`
	TopicPrefix           string `yaml:"topic_prefix" json:"topic_prefix"`
	ClientID              string `yaml:"client_id" json:"client_id"`
	QoS                   byte   `yaml:"qos" json:"qos"`
	TLS                   bool   `yaml:"tls" json:"tls"`
	TLSCAFile             string `yaml:"tls_ca_file" json:"tls_ca_file"`
	TLSServerName         string `yaml:"tls_server_name" json:"tls_server_name"`
	TLSInsecureSkipVerify bool   `yaml:"tls_insecure_skip_verify" json:"tls_insecure_skip_verify"`
	RetrySeconds          int    `yaml:"retry_seconds" json:"retry_seconds"`
}

// Web configures the HTTP listener and administrator authentication.
// PasswordHash is a bcrypt hash and is excluded from JSON responses.
type Web struct {
	Listen       string `yaml:"listen" json:"listen"`
	Username     string `yaml:"username" json:"username"`
	PasswordHash string `yaml:"password_hash" json:"-"`
}

// Device configures one appliance, its transport, polling and command
// permissions. Location and Name together form its MQTT identity. Local and
// cloud credentials are private YAML fields and are omitted from API JSON.
type Device struct {
	Name                 string `yaml:"name" json:"name"`
	Location             string `yaml:"location" json:"location"`
	Host                 string `yaml:"host" json:"host"`
	Model                string `yaml:"model" json:"model"`
	Adapter              string `yaml:"adapter" json:"adapter"`
	Scheme               string `yaml:"scheme" json:"scheme"`
	Port                 int    `yaml:"port" json:"port"`
	ProductID            int    `yaml:"product_id" json:"product_id"`
	ProtocolVersion      int    `yaml:"protocol_version" json:"protocol_version"`
	ClientID             string `yaml:"client_id" json:"-"`
	ClientSecret         string `yaml:"client_secret" json:"-"`
	EncryptionKey        string `yaml:"encryption_key" json:"-"`
	AllowHTTPKeyExchange bool   `yaml:"allow_http_key_exchange" json:"allow_http_key_exchange"`
	CertificateSHA256    string `yaml:"certificate_sha256" json:"certificate_sha256"`
	IdleSeconds          int    `yaml:"idle_seconds" json:"idle_seconds"`
	CookingSeconds       int    `yaml:"cooking_seconds" json:"cooking_seconds"`
	RetrySeconds         int    `yaml:"retry_seconds" json:"retry_seconds"`
	CloudThing           string `yaml:"cloud_thing,omitempty" json:"-"`
	CloudRefreshToken    string `yaml:"cloud_refresh_token,omitempty" json:"-"`
	AllowCommands        bool   `yaml:"allow_commands" json:"allow_commands"`
	AllowStartCommands   bool   `yaml:"allow_start_commands" json:"allow_start_commands"`
}

// Config is the complete mountable application configuration.
type Config struct {
	MQTT    MQTT     `yaml:"mqtt" json:"mqtt"`
	Web     Web      `yaml:"web" json:"web"`
	Devices []Device `yaml:"devices" json:"devices"`
}

// Default returns the initial configuration without device credentials.
// The administrator interface remains locked until a bcrypt hash is set.
func Default() Config {
	return Config{MQTT: MQTT{Host: "localhost", Port: 1883, TopicPrefix: "airfryer", ClientID: "mqttfryer", QoS: 1, RetrySeconds: 30}, Web: Web{Listen: "127.0.0.1:8080", Username: "admin"}, Devices: []Device{}}
}

// RetryIntervalSeconds treats a missing or zero value as the default for
// compatibility with older configuration files and API clients.
func (m MQTT) RetryIntervalSeconds() int {
	if m.RetrySeconds == 0 {
		return 30
	}
	return m.RetrySeconds
}

// Key returns the unique location/name identifier used by MQTT and the web API.
func (d Device) Key() string { return d.Location + "/" + d.Name }

// Defaults fills omitted device transport and polling settings on a copy.
func (d Device) Defaults() Device {
	if d.Adapter == "" {
		d.Adapter = "spectre"
		if d.CloudThing != "" && d.CloudRefreshToken != "" {
			d.Adapter = "fusion"
		}
	}
	if d.Scheme == "" {
		d.Scheme = "http"
	}
	if d.Port == 0 {
		if d.Scheme == "https" {
			d.Port = 443
		} else {
			d.Port = 80
		}
	}
	if d.ProductID == 0 {
		d.ProductID = 1
	}
	if d.ProtocolVersion == 0 {
		d.ProtocolVersion = 1
	}
	if d.IdleSeconds == 0 {
		d.IdleSeconds = 60
	}
	if d.CookingSeconds == 0 {
		d.CookingSeconds = 5
	}
	if d.RetrySeconds == 0 {
		d.RetrySeconds = 30
	}
	return d
}

// Validate checks endpoints, topic identities, credentials, command
// permissions and polling ranges without establishing network connections.
func (c Config) Validate() error {
	if c.MQTT.Host == "" || c.MQTT.Port < 1 || c.MQTT.Port > 65535 || c.MQTT.QoS > 2 {
		return errors.New("invalid MQTT settings")
	}
	if seconds := c.MQTT.RetryIntervalSeconds(); seconds < 1 || seconds > 86400 {
		return errors.New("MQTT retry interval must be 1–86400 seconds")
	}
	if c.MQTT.TLSCAFile != "" && (!filepath.IsAbs(c.MQTT.TLSCAFile) || strings.ContainsRune(c.MQTT.TLSCAFile, 0)) {
		return errors.New("MQTT TLS CA file must be an absolute container path")
	}
	if name := c.MQTT.TLSServerName; name != "" && net.ParseIP(name) == nil {
		if len(name) > 253 || strings.ContainsAny(name, "/\\@?#: []\t\r\n") || strings.ContainsRune(name, 0) {
			return errors.New("MQTT TLS server name must be a hostname or IP address")
		}
	}
	if c.MQTT.TopicPrefix == "" || strings.ContainsAny(c.MQTT.TopicPrefix, "+#") {
		return errors.New("invalid MQTT topic prefix")
	}
	if _, port, err := net.SplitHostPort(c.Web.Listen); err != nil || port == "" {
		return errors.New("web listen address required")
	}
	if c.Web.Username == "" {
		return errors.New("web username required")
	}
	if c.Web.PasswordHash != "" {
		if _, err := bcrypt.Cost([]byte(c.Web.PasswordHash)); err != nil {
			return errors.New("web password_hash must be bcrypt; use -hash-password")
		}
	}
	if c.MQTT.ClientID == "" || strings.ContainsAny(c.MQTT.Host, "/\\@?# ") || strings.Trim(c.MQTT.TopicPrefix, "/") == "" {
		return errors.New("invalid MQTT host, client ID or prefix")
	}
	_, port, _ := net.SplitHostPort(c.Web.Listen)
	if n, e := strconv.Atoi(port); e != nil || n < 1 || n > 65535 {
		return errors.New("invalid web port")
	}
	seen := map[string]bool{}
	cloudTokens := map[string]bool{}
	cloudThings := map[string]bool{}
	for _, d := range c.Devices {
		if d.Name == "" || d.Location == "" || strings.ContainsAny(d.Name+d.Location, "/+#") {
			return errors.New("invalid device location or name")
		}
		key := d.Location + "/" + d.Name
		if d.Location == "bridge" {
			return errors.New("bridge is a reserved device location")
		}
		if seen[key] {
			return fmt.Errorf("duplicate device %s", key)
		}
		seen[key] = true
		d = d.Defaults()
		if d.Adapter == "fusion" {
			if d.CloudRefreshToken != "" && cloudTokens[d.CloudRefreshToken] {
				return errors.New("each cloud device requires a separate HomeID login")
			}
			if d.CloudThing != "" && cloudThings[d.CloudThing] {
				return errors.New("duplicate cloud device")
			}
			cloudTokens[d.CloudRefreshToken] = true
			cloudThings[d.CloudThing] = true
		}
		if d.Adapter != "spectre" && d.Adapter != "fusion" {
			return fmt.Errorf("unsupported adapter for %s", key)
		}
		if d.Adapter == "fusion" && d.CloudThing != "" && !ValidThing(d.CloudThing) {
			return errors.New("invalid FUSION thing name")
		}
		if d.AllowStartCommands && (!d.AllowCommands || d.Adapter != "fusion") {
			return errors.New("start commands require FUSION and allow_commands")
		}
		if d.Scheme != "http" && d.Scheme != "https" {
			return errors.New("device scheme must be http or https")
		}
		if strings.ContainsAny(d.Host, "/\\@?# ") || d.Port < 1 || d.Port > 65535 || d.ProductID < 1 || d.ProtocolVersion < 1 {
			return errors.New("invalid device endpoint")
		}
		for _, seconds := range []int{d.IdleSeconds, d.CookingSeconds, d.RetrySeconds} {
			if seconds < 2 || seconds > 86400 {
				return errors.New("poll intervals must be 2–86400 seconds")
			}
		}
		for _, v := range []string{d.ClientID, d.ClientSecret} {
			if v != "" {
				if b, e := base64.StdEncoding.DecodeString(v); e != nil || len(b) == 0 {
					return errors.New("invalid base64 device credentials")
				}
			}
		}
		if d.EncryptionKey != "" {
			b, e := hex.DecodeString(d.EncryptionKey)
			if e != nil || (len(b) != 16 && (len(b) != 17 || b[0] != 0)) {
				return errors.New("invalid encryption key")
			}
		}
		if d.CertificateSHA256 != "" {
			b, e := hex.DecodeString(d.CertificateSHA256)
			if e != nil || len(b) != 32 {
				return errors.New("invalid certificate fingerprint")
			}
		}
	}
	return nil
}

// Store owns the in-memory configuration, disk path and worker revision.
// Use its methods rather than mutating shared configuration or writing the
// file directly. Updates require a writable mounted configuration directory.
type Store struct {
	mu       sync.RWMutex
	path     string
	cfg      Config
	writable bool
	revision uint64
}

// Open loads and validates config.yaml from dir, creating a private default
// file if none exists. It checks whether the directory supports updates.
func Open(dir string) (*Store, error) {
	path := filepath.Join(dir, "config.yaml")
	s := &Store{path: path}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if err = os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
		d := Default()
		data, _ := yaml.Marshal(d)
		if err = os.WriteFile(path, data, 0600); err != nil {
			return nil, fmt.Errorf("cannot create config: %w", err)
		}
		slog.Info("default configuration created")
		b = data
	} else if err != nil {
		return nil, err
	}
	c := Default()
	if err = yaml.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	if err = c.Validate(); err != nil {
		return nil, err
	}
	c.MQTT.RetrySeconds = c.MQTT.RetryIntervalSeconds()
	for i := range c.Devices {
		c.Devices[i].Adapter = c.Devices[i].Defaults().Adapter
	}
	s.cfg = c
	s.writable = probeWritable(dir)
	return s, nil
}

// probeWritable tests directory writability by creating and removing a
// temporary file, which is required for atomic replacement.
func probeWritable(dir string) bool {
	f, e := os.CreateTemp(dir, ".write-test-")
	if e != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

// Get returns a copy of the current configuration, including private fields.
// Only the JSON representation redacts secrets; never log this value.
func (s *Store) Get() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c := s.cfg
	c.Devices = append([]Device{}, c.Devices...)
	return c
}

// Writable reports whether the configuration directory was writable at open.
func (s *Store) Writable() bool { s.mu.RLock(); defer s.mu.RUnlock(); return s.writable }

var thingPattern = regexp.MustCompile(`^[A-Za-z0-9:_-]{1,128}$`)

// ValidThing checks the allowed syntax of an appliance's cloud thing name.
func ValidThing(v string) bool { return thingPattern.MatchString(v) }

// RuntimeConfig returns a snapshot and revision; automatic token rotations do
// not change the worker revision, while operator changes do.
func (s *Store) RuntimeConfig() (Config, uint64) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c := s.cfg
	c.Devices = append([]Device{}, c.Devices...)
	return c, s.revision
}

// DeviceSecrets provides explicit credential updates for a selected device.
// Nil leaves a field unchanged; a pointer to an empty string requests clearing it.
type DeviceSecrets struct {
	ClientID          *string `json:"client_id"`
	ClientSecret      *string `json:"client_secret"`
	EncryptionKey     *string `json:"encryption_key"`
	CloudThing        *string `json:"cloud_thing"`
	CloudRefreshToken *string `json:"cloud_refresh_token"`
}

// Secrets carries write-only credential changes alongside a configuration
// update. The values must never be logged or returned to the browser.
type Secrets struct {
	MQTTPassword *string                  `json:"mqtt_password"`
	WebPassword  *string                  `json:"web_password"`
	Devices      map[string]DeviceSecrets `json:"devices"`
}

// Update saves validated non-secret configuration changes, preserving
// applicable stored secrets.
func (s *Store) Update(c Config) error { return s.UpdateSecrets(c, Secrets{}) }

// UpdateSecrets validates, merges and atomically saves a configuration and
// its explicitly supplied credentials. Operator changes to devices or the
// broker increment the worker revision.
func (s *Store) UpdateSecrets(c Config, secrets Secrets) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.updateSecrets(c, secrets)
}

// Only a model code, not an appliance label or other account data, is saved.
var provisionedModelPattern = regexp.MustCompile(`^(?:HD9[0-9]{2}[0-9X]|NA[0-9]{3})$`)

func applyProvisionedModel(d *Device, model []string) {
	if len(model) > 0 && provisionedModelPattern.MatchString(model[0]) {
		d.Model = model[0]
	}
}

// Provision updates only the selected saved device, atomically.
func (s *Store) Provision(key, id, secret, aes string, model ...string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.cfg
	c.Devices = append([]Device{}, c.Devices...)
	for i, d := range c.Devices {
		if d.Key() == key {
			if d.Host == "" {
				return errors.New("configure the local address first")
			}
			c.Devices[i].Adapter = "spectre"
			applyProvisionedModel(&c.Devices[i], model)
			values := DeviceSecrets{ClientID: &id, ClientSecret: &secret}
			if aes != "" {
				values.EncryptionKey = &aes
			}
			return s.updateSecrets(c, Secrets{Devices: map[string]DeviceSecrets{key: values}})
		}
	}
	return errors.New("unknown device")
}

// ProvisionCloud is called only after explicit user confirmation.
func (s *Store) ProvisionCloud(key, thing, refresh string, model ...string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !ValidThing(thing) || refresh == "" {
		return errors.New("cloud device or refresh token unavailable")
	}
	c := s.cfg
	c.Devices = append([]Device{}, c.Devices...)
	for i := range c.Devices {
		if c.Devices[i].Key() == key {
			c.Devices[i].Adapter = "fusion"
			applyProvisionedModel(&c.Devices[i], model)
			c.Devices[i].AllowCommands = false
			c.Devices[i].AllowStartCommands = false
			return s.updateSecrets(c, Secrets{Devices: map[string]DeviceSecrets{key: {CloudThing: &thing, CloudRefreshToken: &refresh}}})
		}
	}
	return errors.New("unknown device")
}

// RotateCloudToken commits a rotated credential without restarting the worker.
// Compare-and-swap prevents a stale worker from overwriting a new login.
func (s *Store) RotateCloudToken(key, thing, old, next string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.writable || next == "" {
		return errors.New("cloud token cannot be persisted")
	}
	c := s.cfg
	c.Devices = append([]Device{}, c.Devices...)
	for i := range c.Devices {
		d := &c.Devices[i]
		if d.Key() == key && d.Adapter == "fusion" && d.CloudThing == thing && d.CloudRefreshToken == old {
			d.CloudRefreshToken = next
			if err := c.Validate(); err != nil {
				return errors.New("cloud token rotation rejected")
			}
			if err := s.persist(c); err != nil {
				return errors.New("cloud token cannot be persisted")
			}
			slog.Info("cloud refresh token rotated", "device", key)
			return nil
		}
	}
	return errors.New("cloud configuration changed; reauthenticate if needed")
}

// updateSecrets merges redacted API configuration with stored credentials.
// The caller must hold the write lock; endpoint changes invalidate stale
// local credentials and switching to FUSION clears local secrets.
func (s *Store) updateSecrets(c Config, secrets Secrets) (err error) {
	stage := "validation"
	defer func() {
		if err != nil {
			slog.Warn("configuration update rejected", "stage", stage)
		}
	}()

	if !s.writable {
		return errors.New("configuration directory is read-only")
	}
	// API updates must never overwrite stored secrets with redacted JSON fields.
	c.MQTT.Password = s.cfg.MQTT.Password
	if c.MQTT.RetrySeconds == 0 {
		c.MQTT.RetrySeconds = s.cfg.MQTT.RetryIntervalSeconds()
	}
	c.Web.PasswordHash = s.cfg.Web.PasswordHash
	if secrets.MQTTPassword != nil {
		c.MQTT.Password = *secrets.MQTTPassword
	}
	if secrets.WebPassword != nil {
		if len(*secrets.WebPassword) < 12 || len(*secrets.WebPassword) > 72 {
			return errors.New("web password must be 12–72 bytes")
		}
		hash, e := bcrypt.GenerateFromPassword([]byte(*secrets.WebPassword), bcrypt.DefaultCost)
		if e != nil {
			return errors.New("password hashing failed")
		}
		c.Web.PasswordHash = string(hash)
	}
	old := map[string]Device{}
	for _, d := range s.cfg.Devices {
		old[d.Key()] = d
	}
	for i := range c.Devices {
		d := &c.Devices[i]
		p := old[d.Key()]
		if d.Adapter == "" {
			d.Adapter = p.Adapter
			if d.Adapter == "" {
				d.Adapter = d.Defaults().Adapter
			}
			if v, ok := secrets.Devices[d.Key()]; ok && p.Adapter == "" && v.CloudThing != nil && *v.CloudThing != "" && v.CloudRefreshToken != nil && *v.CloudRefreshToken != "" {
				d.Adapter = "fusion"
			}
		}
		if p.Adapter == "fusion" && d.Adapter == "fusion" {
			d.CloudThing, d.CloudRefreshToken = p.CloudThing, p.CloudRefreshToken
		} else {
			d.CloudThing, d.CloudRefreshToken = "", ""
		}
		if p.Host != d.Host || p.Scheme != d.Scheme || p.Port != d.Port || p.CertificateSHA256 != d.CertificateSHA256 {
			p = Device{}
		}
		d.ClientID = p.ClientID
		d.ClientSecret = p.ClientSecret
		d.EncryptionKey = p.EncryptionKey
		if v, ok := secrets.Devices[d.Key()]; ok {
			if v.ClientID != nil {
				d.ClientID = *v.ClientID
			}
			if v.ClientSecret != nil {
				d.ClientSecret = *v.ClientSecret
			}
			if v.EncryptionKey != nil {
				d.EncryptionKey = *v.EncryptionKey
			}
			if d.Adapter == "fusion" {
				if v.CloudThing != nil {
					d.CloudThing = *v.CloudThing
				}
				if v.CloudRefreshToken != nil {
					d.CloudRefreshToken = *v.CloudRefreshToken
				}
			}
		}
	}
	for i := range c.Devices {
		if c.Devices[i].Adapter == "fusion" {
			c.Devices[i].ClientID, c.Devices[i].ClientSecret, c.Devices[i].EncryptionKey = "", "", ""
		}
	}
	for key := range secrets.Devices {
		found := false
		for _, d := range c.Devices {
			if d.Key() == key {
				found = true
				break
			}
		}
		if !found {
			return errors.New("unknown device for credential update")
		}
	}
	if err := c.Validate(); err != nil {
		return err
	}
	stage = "persist"
	oldConfig := s.cfg
	if err := s.persist(c); err != nil {
		return err
	}
	if oldConfig.MQTT != c.MQTT || !reflect.DeepEqual(oldConfig.Devices, c.Devices) {
		s.revision++
	}
	logConfigChange(oldConfig, c)
	return nil
}

// persist writes a private temporary file, synchronizes it and atomically
// renames it over the configuration. The caller must hold the write lock.
func (s *Store) persist(c Config) error {
	b, err := yaml.Marshal(c)
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	f, err := os.CreateTemp(dir, ".config-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err = f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), s.path); err != nil {
		return err
	}
	s.cfg = c
	return nil
}

// Log only field-change indicators, counts, and configured device labels, never
// a configuration object or error returned by a parser or filesystem.
func logConfigChange(old, next Config) {
	slog.Info("configuration saved", "mqtt_changed", old.MQTT != next.MQTT,
		"mqtt_credentials_changed", old.MQTT.Username != next.MQTT.Username || old.MQTT.Password != next.MQTT.Password,
		"web_changed", old.Web != next.Web,
		"web_credentials_changed", old.Web.Username != next.Web.Username || old.Web.PasswordHash != next.Web.PasswordHash,
		"web_restart_required", old.Web.Listen != next.Web.Listen, "devices", len(next.Devices))
	previous := map[string]Device{}
	for _, d := range old.Devices {
		previous[d.Key()] = d
	}
	for _, d := range next.Devices {
		p, exists := previous[d.Key()]
		if !exists {
			slog.Info("device configuration added", "device", d.Key())
		} else if p != d {
			slog.Info("device configuration changed", "device", d.Key(),
				"endpoint_changed", p.Host != d.Host || p.Port != d.Port || p.Scheme != d.Scheme,
				"credentials_changed", p.ClientID != d.ClientID || p.ClientSecret != d.ClientSecret || p.EncryptionKey != d.EncryptionKey || p.CertificateSHA256 != d.CertificateSHA256 || p.CloudRefreshToken != d.CloudRefreshToken || p.CloudThing != d.CloudThing)
		}
		delete(previous, d.Key())
	}
	for k := range previous {
		slog.Info("device configuration removed", "device", k)
	}
}
