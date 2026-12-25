// SPDX-License-Identifier: GPL-3.0-only
// Protocol port adapted from Philips HomeID for Home Assistant (BSD-2-Clause).
// See THIRD_PARTY_NOTICES.md for attribution and original license.

package airfryer

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Steve-N-com/MQTTFryer/internal/config"
)

// Spectre implements the local HTTP(S) transport for SPECTRE and supported
// Venus appliance endpoints. A single worker owns its mutable authentication,
// encryption and detected protocol state.
type Spectre struct {
	cfg     config.Device
	http    *http.Client
	auth    string
	key     []byte
	port    string
	profile family
}

// NewSpectre creates a local transport using configured credentials, TLS
// verification or an explicit certificate pin, and an optional AES key.
// Legacy HTTP key exchange is permitted only with explicit opt-in.
func NewSpectre(d config.Device) (*Spectre, error) {
	d = d.Defaults()
	if d.Host == "" || d.ClientID == "" || d.ClientSecret == "" {
		return nil, errors.New("device host and local credentials required")
	}
	if d.Scheme != "https" && d.Scheme != "http" {
		return nil, errors.New("invalid device scheme")
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if d.CertificateSHA256 != "" {
		pin, e := hex.DecodeString(d.CertificateSHA256)
		if e != nil || len(pin) != 32 {
			return nil, errors.New("invalid certificate pin")
		}
		tlsConfig.InsecureSkipVerify = true // Replace PKI validation with explicitly configured certificate pin.
		tlsConfig.VerifyConnection = func(c tls.ConnectionState) error {
			if len(c.PeerCertificates) == 0 {
				return errors.New("missing appliance certificate")
			}
			leaf := c.PeerCertificates[0]
			sum := sha256.Sum256(leaf.Raw)
			if subtle.ConstantTimeCompare(pin, sum[:]) != 1 || time.Now().Before(leaf.NotBefore) || time.Now().After(leaf.NotAfter) {
				return errors.New("appliance certificate verification failed")
			}
			return nil
		}
	}
	t := &http.Transport{TLSClientConfig: tlsConfig, DialContext: (&net.Dialer{Timeout: 7 * time.Second}).DialContext, TLSHandshakeTimeout: 7 * time.Second, MaxIdleConnsPerHost: 1}
	s := &Spectre{cfg: d, http: &http.Client{Transport: t, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	if d.EncryptionKey != "" {
		var e error
		s.key, e = parseKey(d.EncryptionKey)
		if e != nil {
			return nil, e
		}
	}
	if d.Scheme == "http" && len(s.key) == 0 && !d.AllowHTTPKeyExchange {
		return nil, errors.New("HTTP firmware requires a configured AES key")
	}
	return s, nil
}

// Close releases idle HTTP connections for the device.
func (s *Spectre) Close() {
	s.http.CloseIdleConnections()
	slog.Info("device connection closed", "device", s.cfg.Key())
}

// parseKey decodes the vendor's 128-bit AES key, allowing the legacy
// leading zero byte representation.
func parseKey(v string) ([]byte, error) {
	k, e := hex.DecodeString(strings.TrimSpace(v))
	if e != nil {
		return nil, errors.New("invalid AES key")
	}
	if len(k) == 17 && k[0] == 0 {
		k = k[1:]
	}
	if len(k) != 16 {
		return nil, errors.New("invalid AES key length")
	}
	return k, nil
}

// credentials constructs the PhilipsCondor challenge response from the
// configured client credentials. The returned authorization value is private.
func credentials(challenge, id, secret string) (string, error) {
	parts := strings.Fields(challenge)
	if len(parts) != 2 {
		return "", errors.New("unsupported authentication challenge")
	}
	switch strings.ToLower(parts[0]) {
	case "philipscondor", "philips-condor":
	default:
		return "", errors.New("unsupported authentication scheme")
	}
	nonce, e := base64.StdEncoding.DecodeString(parts[1])
	if e != nil || len(nonce) < 8 || len(nonce) > 64 {
		return "", errors.New("invalid authentication challenge")
	}
	i, e := base64.StdEncoding.DecodeString(id)
	if e != nil || len(i) == 0 {
		return "", errors.New("invalid client ID")
	}
	k, e := base64.StdEncoding.DecodeString(secret)
	if e != nil || len(k) == 0 {
		return "", errors.New("invalid client secret")
	}
	h := sha256.New()
	h.Write(nonce)
	h.Write(i)
	h.Write(k)
	return parts[0] + " " + base64.StdEncoding.EncodeToString(append(i, h.Sum(nil)...)), nil
}

// crypt implements the appliance's legacy AES-CBC wire encoding and
// validates decoded padding. This protocol-specific format is not a general
// purpose encryption scheme.
func crypt(data, key []byte, encrypt bool) ([]byte, error) {
	block, e := aes.NewCipher(key)
	if e != nil {
		return nil, e
	}
	iv := make([]byte, aes.BlockSize)
	if encrypt {
		n := aes.BlockSize - len(data)%aes.BlockSize
		buf := append(append([]byte{}, data...), bytes.Repeat([]byte{byte(n)}, n)...)
		cipher.NewCBCEncrypter(block, iv).CryptBlocks(buf, buf)
		return []byte(base64.StdEncoding.EncodeToString(buf)), nil
	}
	buf, e := base64.StdEncoding.DecodeString(strings.TrimSpace(string(data)))
	if e != nil || len(buf) == 0 || len(buf)%aes.BlockSize != 0 {
		return nil, errors.New("invalid encrypted response")
	}
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(buf, buf)
	n := int(buf[len(buf)-1])
	if n < 1 || n > aes.BlockSize || n > len(buf) {
		return nil, errors.New("invalid encrypted padding")
	}
	for _, b := range buf[len(buf)-n:] {
		if int(b) != n {
			return nil, errors.New("invalid encrypted padding")
		}
	}
	return buf[:len(buf)-n], nil
}

// requestPort performs an authenticated request to a configured local
// appliance endpoint, with bounded response size and sanitized errors.
func (s *Spectre) requestPort(ctx context.Context, method string, product int, port string, body []byte) (result []byte, err error) {
	logger := slog.With("device", s.cfg.Key(), "method", method, "product", product, "resource", port)
	started := time.Now()
	defer func() {
		if err != nil {
			logger.Warn("device interaction failed", "reason", err.Error(), "duration_ms", time.Since(started).Milliseconds())
		}
	}()

	endpoint := fmt.Sprintf("%s://%s/di/v%d/products/%d/%s", s.cfg.Scheme, net.JoinHostPort(strings.Trim(s.cfg.Host, "[]"), fmt.Sprint(s.cfg.Port)), s.cfg.ProtocolVersion, product, port)
	if len(body) > 0 && len(s.key) > 0 {
		var e error
		body, e = crypt(body, s.key, true)
		if e != nil {
			return nil, e
		}
	}
	for attempt := 0; attempt < 2; attempt++ {
		req, e := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
		if e != nil {
			return nil, errors.New("invalid device URL")
		}
		req.Header.Set("Content-Type", "application/json")
		if s.auth != "" {
			req.Header.Set("Authorization", s.auth)
		}
		logger.Info("device HTTP request", "attempt", attempt+1, "encrypted", len(s.key) > 0)
		startedAttempt := time.Now()
		resp, e := s.http.Do(req)
		if e != nil {
			// Do not log the underlying URL, certificate, or transport response.
			if errors.Is(e, context.Canceled) {
				return nil, errors.New("device request canceled")
			}
			var ne net.Error
			if errors.As(e, &ne) && ne.Timeout() {
				return nil, errors.New("device request timed out")
			}
			return nil, errors.New("device request failed")
		}
		logger.Info("device HTTP response", "attempt", attempt+1, "status", resp.StatusCode, "duration_ms", time.Since(startedAttempt).Milliseconds())
		data, e := io.ReadAll(io.LimitReader(resp.Body, 65537))
		resp.Body.Close()
		if e != nil || len(data) > 65536 {
			return nil, errors.New("invalid device response size")
		}
		if resp.StatusCode == 401 && attempt == 0 {
			logger.Info("device authentication challenge received")
			s.auth, e = credentials(resp.Header.Get("WWW-Authenticate"), s.cfg.ClientID, s.cfg.ClientSecret)
			if e != nil {
				return nil, e
			}
			continue
		}
		if resp.StatusCode != 200 {
			return nil, deviceHTTPError(resp.StatusCode)
		}
		if len(s.key) > 0 {
			return crypt(data, s.key, false)
		}
		return data, nil
	}
	return nil, errors.New("device authentication failed")
}

type deviceHTTPError int

// Error returns the HTTP status code without exposing the response body.
func (e deviceHTTPError) Error() string { return fmt.Sprintf("device returned HTTP %d", int(e)) }
func unsupportedLocalPort(err error) bool {
	var code deviceHTTPError
	return errors.As(err, &code) && (int(code) == http.StatusNotFound || int(code) == http.StatusMethodNotAllowed)
}

func (s *Spectre) request(ctx context.Context, method string, body []byte) ([]byte, error) {
	if s.port == "" {
		return nil, errors.New("local airfryer port not detected")
	}
	return s.requestPort(ctx, method, s.cfg.ProductID, s.port, body)
}

// detectLocal probes supported endpoint families in a conservative order.
// Only authenticated, valid telemetry selects a port; unsupported endpoints
// may be skipped, while other failures are returned.
func (s *Spectre) detectLocal(ctx context.Context) (State, error) {
	ports := []string{"airfryer", "venusaf", "venus1af"}
	switch modelFamily(s.cfg.Model) {
	case venus1:
		ports = []string{"venus1af", "venusaf", "airfryer"}
	case venus2:
		ports = []string{"venusaf", "venus1af", "airfryer"}
	}
	if s.port != "" {
		ports = append([]string{s.port}, ports...)
	}
	seen := map[string]bool{}
	for _, port := range ports {
		if seen[port] {
			continue
		}
		seen[port] = true
		raw, err := s.requestPort(ctx, http.MethodGet, s.cfg.ProductID, port, nil)
		if unsupportedLocalPort(err) {
			if s.port == port {
				s.port = ""
				s.profile = unknown
			}
			continue
		}
		if err != nil {
			return State{}, err
		}
		// Reuse the strict typed state parser, never guess from an HTTP 200.
		wrapped, err := json.Marshal(map[string]any{"portName": port, "properties": json.RawMessage(raw)})
		if err != nil {
			return State{}, errors.New("invalid local status")
		}
		state, err := parseFusionState(wrapped, port)
		if err != nil {
			return State{}, err
		}
		profile := spectre
		switch port {
		case "venusaf":
			profile = venus2
		case "venus1af":
			profile = venus1
		}
		if s.port != port {
			slog.Info("local airfryer protocol detected", "device", s.cfg.Key(), "protocol", string(profile), "port", port)
		}
		s.port, s.profile = port, profile
		return annotateState(state, s.cfg, profile, true, false), nil
	}
	return State{}, errors.New("no supported local airfryer port found")
}

// Read retrieves validated appliance state from the detected local endpoint,
// performing legacy key exchange only when explicitly permitted.
func (s *Spectre) Read(ctx context.Context) (state State, err error) {
	defer func() {
		if err != nil {
			slog.Warn("device state read failed", "device", s.cfg.Key(), "reason", err.Error())
			return
		}
		// State contains only validated status and typed operational telemetry.
		b, _ := json.Marshal(state)
		slog.Info("device state read", "device", s.cfg.Key(), "state", string(b))
	}()

	if s.cfg.Scheme == "http" && len(s.key) == 0 {
		if !s.cfg.AllowHTTPKeyExchange {
			return State{}, errors.New("HTTP firmware requires an AES key")
		}
		slog.Info("device key exchange requested", "device", s.cfg.Key())
		raw, e := s.requestPort(ctx, http.MethodGet, 0, "security", nil)
		if e != nil {
			return State{}, e
		}
		var wrapped struct {
			Key string `json:"key"`
		}
		if json.Unmarshal(raw, &wrapped) == nil && wrapped.Key != "" {
			raw = []byte(wrapped.Key)
		}
		s.key, e = parseKey(string(raw))
		if e != nil {
			return State{}, e
		}
		slog.Info("device key exchange succeeded", "device", s.cfg.Key())
	}

	return s.detectLocal(ctx)
}

// Command validates configuration, command values and freshly read device
// state before issuing a local non-heating operation. Local start and resume
// are not supported. An uncertain write is never safe to retry automatically.
func (s *Spectre) Command(ctx context.Context, name, value string) (err error) {
	// Unknown command names and unvalidated payloads may contain arbitrary text.
	loggedName := "unsupported"
	switch name {
	case "pause", "stop", "set_temperature", "set_duration_seconds":
		loggedName = name
	}
	logger := slog.With("device", s.cfg.Key(), "command", loggedName)
	logger.Info("device command requested")
	defer func() {
		if err != nil {
			logger.Warn("device command rejected", "reason", err.Error())
		} else {
			logger.Info("device command accepted")
		}
	}()

	if !s.cfg.AllowCommands {
		return ErrUnsupported
	}
	if name != "pause" && name != "stop" && name != "set_temperature" && name != "set_duration_seconds" {
		return ErrUnsupported
	}
	if (name == "pause" || name == "stop") && strings.TrimSpace(value) != "" {
		return ErrUnsupported
	}
	state, e := s.Read(ctx)
	if e != nil {
		return e
	}
	if s.profile.venus() {
		return s.commandLocalVenus(ctx, name, value, state)
	}
	payload := map[string]any{}
	switch name {
	case "pause", "stop":
		if !state.Active() {
			return errors.New("appliance is not in an active state")
		}
		if name == "pause" {
			if state.Status != "cooking" {
				return errors.New("appliance is not cooking")
			}
			payload["status"] = "pause"
		} else {
			payload["status"] = "standby"
		}
	case "set_temperature", "set_duration_seconds":
		// Restrict writes to the idle/setting states and never send a heating command.
		if state.Status != "idle" && state.Status != "setting" {
			return errors.New("settings require idle or setting state")
		}
		if state.Fahrenheit == nil {
			return errors.New("unknown appliance temperature unit")
		}
		n, e := strconv.Atoi(strings.TrimSpace(value))
		if e != nil {
			return errors.New("setting must be an integer")
		}
		payload["status"] = "setting"
		payload["temp_unit"] = *state.Fahrenheit
		if name == "set_temperature" {
			min, max := 40, 200
			if *state.Fahrenheit {
				min, max = 104, 392
			}
			if n < min || n > max {
				return errors.New("temperature outside conservative supported range")
			}
			payload["temp"] = n
		} else {
			if n < 60 || n > 3600 || n%60 != 0 {
				return errors.New("duration must be 60–3600 seconds in whole minutes")
			}
			payload["time"] = n
		}
	}
	body, _ := json.Marshal(payload)
	// This locally generated payload contains only validated settings.
	logger.Info("device command sending", "settings", string(body))
	reply, e := s.request(ctx, http.MethodPut, body)
	if e != nil {
		// Once a PUT has been attempted, its failure does not establish
		// that the device rejected it. Never replay a possibly applied write.
		return fmt.Errorf("%w: %v", ErrCommandUnconfirmed, e)
	}
	if !json.Valid(reply) {
		return fmt.Errorf("%w: invalid command acknowledgement", ErrCommandUnconfirmed)
	}
	return nil
}

// Local Venus uses the detected dedicated airfryer endpoint. Local heating
// remains disabled; require fresh state confirmation for Venus writes.
func (s *Spectre) commandLocalVenus(ctx context.Context, name, value string, state State) error {
	profile := s.profile
	props, err := fusionCommandProperties(name, value, state, profile)
	if err != nil {
		return err
	}
	write := func(p, expected map[string]any) error {
		if s.profile != profile || ctx.Err() != nil {
			return ErrUnsupported
		}
		body, _ := json.Marshal(p)
		reply, err := s.request(ctx, http.MethodPut, body)
		if err != nil || !json.Valid(reply) {
			return ErrCommandUnconfirmed
		}
		readCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		for readCtx.Err() == nil {
			fresh, err := s.Read(readCtx)
			if err == nil && s.profile == profile && fusionStateConfirms(fresh, expected) {
				return nil
			}
			select {
			case <-readCtx.Done():
			case <-time.After(time.Second):
			}
		}
		return ErrCommandUnconfirmed
	}
	if name == "stop" && (state.Status == "cooking" || state.Status == "maintain" || state.Status == "user_action") {
		pause := map[string]any{"status": "pause"}
		if err := write(pause, pause); err != nil {
			return err
		}
	}
	expected := props
	if name == "set_temperature" || name == "set_duration_seconds" {
		expected = make(map[string]any, len(props)+1)
		for k, v := range props {
			expected[k] = v
		}
		expected["temp_unit"] = *state.Fahrenheit
	}
	return write(props, expected)
}
