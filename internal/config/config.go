package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

type MQTT struct {
	Host        string `yaml:"host" json:"host"`
	Port        int    `yaml:"port" json:"port"`
	Username    string `yaml:"username" json:"username"`
	Password    string `yaml:"password" json:"-"`
	TopicPrefix string `yaml:"topic_prefix" json:"topic_prefix"`
	ClientID    string `yaml:"client_id" json:"client_id"`
	QoS         byte   `yaml:"qos" json:"qos"`
	TLS         bool   `yaml:"tls" json:"tls"`
}
type Web struct {
	Listen                  string `yaml:"listen" json:"listen"`
	Username                string `yaml:"username" json:"username"`
	PasswordHash            string `yaml:"password_hash" json:"-"`
	AllowInsecureLocalSetup bool   `yaml:"allow_insecure_local_setup" json:"allow_insecure_local_setup"`
}
type Device struct {
	Name     string `yaml:"name" json:"name"`
	Location string `yaml:"location" json:"location"`
	Host     string `yaml:"host" json:"host"`
	Model    string `yaml:"model" json:"model"`
	Adapter  string `yaml:"adapter" json:"adapter"`
}
type Config struct {
	MQTT    MQTT     `yaml:"mqtt" json:"mqtt"`
	Web     Web      `yaml:"web" json:"web"`
	Devices []Device `yaml:"devices" json:"devices"`
}

func Default() Config {
	return Config{MQTT: MQTT{Host: "localhost", Port: 1883, TopicPrefix: "airfryer", ClientID: "mqttfryer", QoS: 1}, Web: Web{Listen: "127.0.0.1:8080", Username: "admin"}, Devices: []Device{}}
}
func (c Config) Validate() error {
	if c.MQTT.Host == "" || c.MQTT.Port < 1 || c.MQTT.Port > 65535 || c.MQTT.QoS > 2 {
		return errors.New("invalid MQTT settings")
	}
	if c.MQTT.TopicPrefix == "" || strings.ContainsAny(c.MQTT.TopicPrefix, "+#") {
		return errors.New("invalid MQTT topic prefix")
	}
	if c.Web.Listen == "" {
		return errors.New("web listen address required")
	}
	seen := map[string]bool{}
	for _, d := range c.Devices {
		if d.Name == "" || d.Location == "" || strings.ContainsAny(d.Name+d.Location, "/+#") {
			return errors.New("invalid device location or name")
		}
		key := d.Location + "/" + d.Name
		if seen[key] {
			return fmt.Errorf("duplicate device %s", key)
		}
		seen[key] = true
	}
	return nil
}

type Store struct {
	mu       sync.RWMutex
	path     string
	cfg      Config
	writable bool
}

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
	s.cfg = c
	s.writable = probeWritable(dir)
	return s, nil
}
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
func (s *Store) Get() Config    { s.mu.RLock(); defer s.mu.RUnlock(); return s.cfg }
func (s *Store) Writable() bool { s.mu.RLock(); defer s.mu.RUnlock(); return s.writable }
func (s *Store) Update(c Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.writable {
		return errors.New("configuration directory is read-only")
	}
	// API updates must never overwrite stored secrets with redacted JSON fields.
	c.MQTT.Password = s.cfg.MQTT.Password
	c.Web.PasswordHash = s.cfg.Web.PasswordHash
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
