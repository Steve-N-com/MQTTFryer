package config

import (
	"os"
	"path/filepath"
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
