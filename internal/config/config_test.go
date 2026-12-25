package config

import (
	"bytes"
	"encoding/json"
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

func TestCloudProvisionAndRotation(t *testing.T) {
	s, e := Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	c := s.Get()
	c.Devices = []Device{{Location: "kitchen", Name: "fryer"}}
	if e = s.Update(c); e != nil {
		t.Fatal(e)
	}
	if e = s.ProvisionCloud("kitchen/fryer", "fixture-thing", "fixture-refresh"); e != nil {
		t.Fatal(e)
	}
	c, rev := s.RuntimeConfig()
	if c.Devices[0].Adapter != "fusion" || c.Devices[0].AllowCommands {
		t.Fatal("not read-only cloud")
	}
	if e = s.RotateCloudToken("kitchen/fryer", "fixture-thing", "fixture-refresh", "fixture-new"); e != nil {
		t.Fatal(e)
	}
	c, newRev := s.RuntimeConfig()
	if c.Devices[0].CloudRefreshToken != "fixture-new" || newRev != rev {
		t.Fatal("rotation must not restart workers")
	}
	if s.RotateCloudToken("kitchen/fryer", "fixture-thing", "fixture-refresh", "fixture-stale") == nil {
		t.Fatal("stale worker overwritten token")
	}
	b, _ := json.Marshal(c)
	if strings.Contains(string(b), "fixture-new") || strings.Contains(string(b), "fixture-thing") {
		t.Fatal("cloud identity exposed in JSON")
	}
	// A redacted web update preserves credentials.
	var redacted Config
	if json.Unmarshal(b, &redacted) != nil || s.Update(redacted) != nil {
		t.Fatal("web update failed")
	}
	if s.Get().Devices[0].CloudRefreshToken != "fixture-new" {
		t.Fatal("cloud token lost")
	}
	reloaded, e := Open(filepath.Dir(s.path))
	if e != nil || reloaded.Get().Devices[0].CloudRefreshToken != "fixture-new" {
		t.Fatal("cloud token not persisted across restart")
	}
	if ValidThing("fixture/#") || ValidThing("a+b") {
		t.Fatal("unsafe topic identity")
	}

}

func TestMQTTRetryInterval(t *testing.T) {
	c := Default()
	if c.MQTT.RetryIntervalSeconds() != 30 {
		t.Fatal("wrong default")
	}
	c.MQTT.RetrySeconds = 0
	if c.MQTT.RetryIntervalSeconds() != 30 || c.Validate() != nil {
		t.Fatal("missing setting must retain default")
	}
	c.MQTT.RetrySeconds = -1
	if c.Validate() == nil {
		t.Fatal("negative interval accepted")
	}
	c.MQTT.RetrySeconds = 42
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Update(c); err != nil {
		t.Fatal(err)
	}
	if s.Get().MQTT.RetrySeconds != 42 {
		t.Fatal("retry interval not persisted")
	}
}

func TestMQTTTLSOptions(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := s.Get()
	if c.MQTT.TLSInsecureSkipVerify || c.MQTT.TLSCAFile != "" || c.MQTT.TLSServerName != "" {
		t.Fatal("unsafe TLS defaults")
	}
	c.MQTT.TLS = true
	c.MQTT.TLSCAFile = "relative.pem"
	if c.Validate() == nil {
		t.Fatal("relative CA path accepted")
	}
	c.MQTT.TLSCAFile = "/config/fixture-ca.pem"
	c.MQTT.TLSServerName = "https://broker.example.test"
	if c.Validate() == nil {
		t.Fatal("URL accepted as TLS hostname")
	}
	c.MQTT.TLSServerName = "broker.example.test"
	if err := s.Update(c); err != nil {
		t.Fatal(err)
	}
	next, err := Open(filepath.Dir(s.path))
	if err != nil {
		t.Fatal(err)
	}
	if next.Get().MQTT != c.MQTT {
		t.Fatal("TLS settings did not persist")
	}
}

func TestFusionCommandOptions(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := s.Get()
	c.Devices = []Device{{Name: "fryer", Location: "room", Model: "HD9880", Adapter: "fusion", AllowCommands: true}}
	if err = s.Update(c); err != nil {
		t.Fatal(err)
	}
	c.Devices[0].AllowStartCommands = true
	if err = s.Update(c); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Open(filepath.Dir(s.path))
	if err != nil || !reloaded.Get().Devices[0].AllowStartCommands {
		t.Fatal("start opt-in not persisted")
	}
	c.Devices[0].AllowCommands = false
	if c.Validate() == nil {
		t.Fatal("start enabled without non-start opt-in")
	}
	c.Devices[0].AllowCommands = true
	c.Devices[0].Adapter = "spectre"
	if c.Validate() == nil {
		t.Fatal("local start unexpectedly enabled")
	}
	if err := s.ProvisionCloud("room/fryer", "fixture-thing", "fixture-refresh", "HD9875"); err != nil {
		t.Fatal(err)
	}
	d := s.Get().Devices[0]
	if d.Model != "HD9875" {
		t.Fatal("provisioned model was not saved")
	}
	if d.AllowCommands || d.AllowStartCommands {
		t.Fatal("reprovision retained command permissions")
	}
}

func TestAutomaticTransport(t *testing.T) {
	if d := (Device{}).Defaults(); d.Adapter != "spectre" {
		t.Fatal("wrong local default")
	}
	d := Device{CloudThing: "fixture-thing", CloudRefreshToken: "fixture-token"}
	if d.Defaults().Adapter != "fusion" {
		t.Fatal("cloud credentials did not select relay")
	}
	d.Adapter = "spectre"
	if d.Defaults().Adapter != "spectre" {
		t.Fatal("explicit transport overridden")
	}
}
