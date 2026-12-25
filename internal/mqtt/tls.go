package mqtt

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"os"
	"strings"

	"github.com/Steve-N-com/MQTTFryer/internal/config"
)

// The path and raw file/crypto errors never leave this function.
type brokerTLSSetupError string

// Error returns a fixed, sanitized TLS setup diagnostic.
func (e brokerTLSSetupError) Error() string { return string(e) }

// brokerTLSConfig is called before each connection attempt, so replacing a
// missing or invalid CA file permits recovery without restarting the bridge.
func brokerTLSConfig(m config.MQTT) (*tls.Config, error) {
	if !m.TLS {
		return nil, nil
	}
	name := m.TLSServerName
	if name == "" {
		name = strings.Trim(m.Host, "[]")
	}
	cfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		ServerName: name,
		// Explicit administrator opt-in only; defaults to false.
		InsecureSkipVerify: m.TLSInsecureSkipVerify,
	}
	if m.TLSCAFile == "" {
		return cfg, nil
	}
	const maxCABytes = 1 << 20
	info, err := os.Stat(m.TLSCAFile)
	if err != nil || !info.Mode().IsRegular() {
		return nil, brokerTLSSetupError("Broker TLS CA file is missing, unreadable or not a regular file")
	}
	f, err := os.Open(m.TLSCAFile)
	if err != nil {
		return nil, brokerTLSSetupError("Broker TLS CA file is unreadable")
	}
	defer f.Close()
	pem, err := io.ReadAll(io.LimitReader(f, maxCABytes+1))
	if err != nil {
		return nil, brokerTLSSetupError("Broker TLS CA file is unreadable")
	}
	if len(pem) > maxCABytes {
		return nil, brokerTLSSetupError("Broker TLS CA file exceeds 1 MiB")
	}
	roots, err := x509.SystemCertPool()
	if err != nil || roots == nil {
		return nil, brokerTLSSetupError("Broker TLS system CA certificates unavailable")
	}
	if !roots.AppendCertsFromPEM(pem) {
		return nil, brokerTLSSetupError("Broker TLS CA file contains no valid PEM certificates")
	}
	cfg.RootCAs = roots
	return cfg, nil
}
