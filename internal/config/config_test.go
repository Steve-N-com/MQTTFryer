package config

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRoundtrip(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := s.Get()
	c.Devices = []Device{{Name: "fryer", Location: "kitchen"}}
	if err = s.Update(c); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(b) == 0 {
		t.Fatal("empty config")
	}
	next, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(next.Get().Devices) != 1 {
		t.Fatal("device not persisted")
	}
}
func TestRejectDuplicateDevices(t *testing.T) {
	c := Default()
	c.Devices = []Device{{Name: "one", Location: "room"}, {Name: "one", Location: "room"}}
	if c.Validate() == nil {
		t.Fatal("expected duplicate validation error")
	}
}
func TestSecretPreservation(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.cfg.MQTT.Password = "secret"
	c := s.Get()
	c.MQTT.Password = ""
	if err = s.Update(c); err != nil {
		t.Fatal(err)
	}
	if s.Get().MQTT.Password != "secret" {
		t.Fatal("secret lost")
	}
}

func TestDeviceSecretsAndRedaction(t *testing.T) {
	s, e := Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	c := s.Get()
	c.Devices = []Device{{Name: "fryer", Location: "test", Host: "localhost"}}
	id := "aWQ="
	secret := "c2VjcmV0"
	key := "00112233445566778899aabbccddeeff"
	if e = s.UpdateSecrets(c, Secrets{Devices: map[string]DeviceSecrets{"test/fryer": {ClientID: &id, ClientSecret: &secret, EncryptionKey: &key}}}); e != nil {
		t.Fatal(e)
	}
	c = s.Get()
	c.Devices[0].Name = "changed"
	if s.Get().Devices[0].Name != "fryer" {
		t.Fatal("store shares slice")
	}
	c = s.Get()
	c.Devices[0].Host = "new-host"
	if e = s.Update(c); e != nil {
		t.Fatal(e)
	}
	if s.Get().Devices[0].ClientSecret != "" {
		t.Fatal("credentials reused for changed host")
	}
}

func TestProvisionOnlySelectedDevice(t *testing.T) {
	s, e := Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	c := s.Get()
	c.Devices = []Device{{Location: "kitchen", Name: "fixture", Host: "192.0.2.10"}, {Location: "other", Name: "fixture", Host: "192.0.2.11"}}
	if e = s.Update(c); e != nil {
		t.Fatal(e)
	}
	if e = s.Provision("kitchen/fixture", "aWQ=", "c2VjcmV0", ""); e != nil {
		t.Fatal(e)
	}
	c = s.Get()
	if c.Devices[0].ClientID != "aWQ=" || c.Devices[1].ClientID != "" {
		t.Fatal("wrong device provisioned")
	}
	if e = s.Provision("missing", "aWQ=", "c2VjcmV0", ""); e == nil {
		t.Fatal("unknown device accepted")
	}
}

func TestConfigurationLoggingRedactsSecrets(t *testing.T) {
	var logs bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(before)
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := s.Get()
	c.MQTT.Username = "fixture-private-mqtt-user"
	c.Web.Username = "fixture-private-web-user"
	c.Devices = []Device{{Name: "fryer", Location: "kitchen", Host: "localhost"}}
	password, webPass := "fixture-private-mqtt-password", "fixture-private-web-password"
	id, secret, key := "Zml4dHVyZS1wcml2YXRlLWlk", "Zml4dHVyZS1wcml2YXRlLXNlY3JldA==", "00112233445566778899aabbccddeeff"
	if err := s.UpdateSecrets(c, Secrets{MQTTPassword: &password, WebPassword: &webPass, Devices: map[string]DeviceSecrets{"kitchen/fryer": {ClientID: &id, ClientSecret: &secret, EncryptionKey: &key}}}); err != nil {
		t.Fatal(err)
	}
	c = s.Get()
	hash := c.Web.PasswordHash
	c.Devices[0].Host = "new-host"
	if err := s.Update(c); err != nil {
		t.Fatal(err)
	}
	c = s.Get()
	c.Devices = nil
	if err := s.Update(c); err != nil {
		t.Fatal(err)
	}
	c.MQTT.Port = -1
	if err := s.Update(c); err == nil {
		t.Fatal("invalid update accepted")
	}
	for _, secret := range []string{password, webPass, c.MQTT.Username, c.Web.Username, hash, id, secret, key} {
		if strings.Contains(logs.String(), secret) {
			t.Fatal("configuration secret leaked")
		}
	}
	for _, event := range []string{"configuration saved", "mqtt_credentials_changed=true", "device configuration added", "device configuration changed", "credentials_changed=true", "device configuration removed", "configuration update rejected"} {
		if !strings.Contains(logs.String(), event) {
			t.Errorf("missing event %q", event)
		}
	}
}
