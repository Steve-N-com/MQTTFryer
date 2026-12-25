package mqtt

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Steve-N-com/MQTTFryer/internal/config"
	"github.com/eclipse/paho.mqtt.golang/packets"
)

func testBrokerCertificate(t *testing.T, notBefore, notAfter time.Time) (tls.Certificate, []byte) {
	t.Helper()
	now := time.Now()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Fixture CA"},
		NotBefore: now.Add(-72 * time.Hour), NotAfter: now.Add(72 * time.Hour),
		BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "broker.example.test"},
		DNSNames:  []string{"broker.example.test"},
		NotBefore: notBefore, NotAfter: notAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der, caDER}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
}

func TestMQTTTLSConnection(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name, serverName, fileMode, reason string
		notBefore, notAfter                time.Time
		skip                               bool
	}{
		{"untrusted", "broker.example.test", "", "Broker TLS certificate authority is not trusted", now.Add(-time.Hour), now.Add(time.Hour), false},
		{"trusted CA and overridden hostname", "broker.example.test", "valid", "", now.Add(-time.Hour), now.Add(time.Hour), false},
		{"hostname mismatch", "", "valid", "Broker TLS certificate hostname mismatch", now.Add(-time.Hour), now.Add(time.Hour), false},
		{"expired", "broker.example.test", "valid", "Broker TLS certificate has expired", now.Add(-2 * time.Hour), now.Add(-time.Hour), false},
		{"not yet valid", "broker.example.test", "valid", "Broker TLS certificate is not yet valid", now.Add(time.Hour), now.Add(2 * time.Hour), false},
		{"missing CA file", "broker.example.test", "missing", "Broker TLS CA file is missing, unreadable or not a regular file", now.Add(-time.Hour), now.Add(time.Hour), false},
		{"invalid CA file", "broker.example.test", "invalid", "Broker TLS CA file contains no valid PEM certificates", now.Add(-time.Hour), now.Add(time.Hour), false},
		{"explicit unsafe override", "", "", "", now.Add(-time.Hour), now.Add(time.Hour), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cert, ca := testBrokerCertificate(t, tc.notBefore, tc.notAfter)
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			port := l.Addr().(*net.TCPAddr).Port
			stop, _ := startTestBrokerListener(t, tls.NewListener(l, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}), packets.Accepted)
			defer stop()
			c := config.Default()
			c.MQTT.Host, c.MQTT.Port, c.MQTT.QoS = "127.0.0.1", port, 0
			c.MQTT.TLS, c.MQTT.TLSServerName, c.MQTT.TLSInsecureSkipVerify = true, tc.serverName, tc.skip
			c.MQTT.RetrySeconds = 1
			if tc.fileMode != "" {
				c.MQTT.TLSCAFile = filepath.Join(t.TempDir(), "fixture-ca.pem")
				if tc.fileMode == "valid" {
					if err := os.WriteFile(c.MQTT.TLSCAFile, ca, 0600); err != nil {
						t.Fatal(err)
					}
				}
				if tc.fileMode == "invalid" {
					if err := os.WriteFile(c.MQTT.TLSCAFile, []byte("invalid fixture"), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			m := &Monitor{}
			go func() { Run(ctx, c, m, nil); close(done) }()
			defer func() { cancel(); <-done }()
			waitBroker(t, m, tc.reason == "", tc.reason)
			if tc.fileMode == "missing" {
				if err := os.WriteFile(c.MQTT.TLSCAFile, ca, 0600); err != nil {
					t.Fatal(err)
				}
				waitBroker(t, m, true, "")
			}
		})
	}
}

func TestBrokerTLSConfigDefaults(t *testing.T) {
	m := config.Default().MQTT
	if cfg, err := brokerTLSConfig(m); cfg != nil || err != nil {
		t.Fatal("plain MQTT must not use TLS config")
	}
	m.TLS = true
	cfg, err := brokerTLSConfig(m)
	if err != nil || cfg.InsecureSkipVerify || cfg.ServerName != m.Host || cfg.RootCAs != nil {
		t.Fatal("secure system-trust defaults changed")
	}
}
