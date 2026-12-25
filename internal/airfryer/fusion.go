// SPDX-License-Identifier: GPL-3.0-only
// FUSION relay protocol adapted from Philips HomeID for Home Assistant
// (BSD-2-Clause; see THIRD_PARTY_NOTICES.md).

package airfryer

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/Steve-N-com/MQTTFryer/internal/config"
	"github.com/Steve-N-com/MQTTFryer/internal/homeid"
	paho "github.com/eclipse/paho.mqtt.golang"
)

const fusionBroker = "wss://ats.prod.eu-da.iot.versuni.com:443/mqtt"

type relayMessage struct {
	kind string
	body []byte
}

// Fusion implements the cloud relay transport for supported appliance families.
// Read, Command and Close are serialized by the device worker;
// MQTT callbacks only enqueue bounded, private response messages.
type Fusion struct {
	cfg              config.Device
	store            *config.Store
	auth             *homeid.Client
	client           paho.Client
	expiry           time.Time
	refresh, pending string
	port             string
	controlPort      string
	lastNCPRead      bool
	ports            fusionPorts
	profile          family
	lastProfile      family
	lastSend         time.Time
	messages         chan relayMessage
}

// NewFusion constructs a FUSION cloud adapter for one configured appliance.
// A resolved thing, refresh token and writable store are required so token
// rotation can be persisted safely. It does not connect until the first read.
func NewFusion(d config.Device, store *config.Store) (*Fusion, error) {
	if !config.ValidThing(d.CloudThing) || d.CloudRefreshToken == "" {
		return nil, errors.New("FUSION HomeID setup required")
	}
	if store == nil || !store.Writable() {
		return nil, errors.New("FUSION requires writable configuration for token renewal")
	}
	return &Fusion{cfg: d, store: store, auth: homeid.New(), refresh: d.CloudRefreshToken}, nil
}

// Close disconnects the relay and discards in-memory authentication material.
// The owning device worker calls it after completing device operations.
func (f *Fusion) Close() {
	f.disconnect()
	f.auth.Close()
	f.refresh, f.pending = "", ""
}

// disconnect clears connection-scoped port and protocol evidence; a later
// connection must rediscover the available ports.
func (f *Fusion) disconnect() {
	if f.client != nil {
		f.client.Disconnect(250)
		f.client = nil
		slog.Info("FUSION cloud disconnected", "device", f.cfg.Key())
	}
	f.port, f.controlPort = "", ""
	f.lastNCPRead = false
	f.ports = fusionPorts{}
	f.profile = unknown
}

// waitRelay waits for an MQTT operation within the caller's context and a
// bounded transport timeout. Errors deliberately omit vendor response data.
func waitRelay(ctx context.Context, t paho.Token) error {
	deadline := time.NewTimer(8 * time.Second)
	defer deadline.Stop()
	select {
	case <-ctx.Done():
		return errors.New("FUSION request canceled")
	case <-deadline.C:
		return errors.New("FUSION MQTT operation timed out")
	case <-t.Done():
		if t.Error() != nil {
			return errors.New("FUSION MQTT operation failed")
		}
		return nil
	}
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, e := rand.Read(b); e != nil {
		return "", errors.New("secure randomness unavailable")
	}
	return hex.EncodeToString(b), nil
}

// persistPending commits a newly rotated refresh token before further relay
// operations, using the store's compare-and-swap protection.
func (f *Fusion) persistPending() error {
	if f.pending == "" {
		return nil
	}
	if err := f.store.RotateCloudToken(f.cfg.Key(), f.cfg.CloudThing, f.refresh, f.pending); err != nil {
		return err
	}
	f.refresh, f.pending = f.pending, ""
	return nil
}

// connect reuses an authorized relay connection while its token is valid.
// Otherwise it renews authorization, persists any rotation and subscribes to
// the selected appliance's response topics.
func (f *Fusion) connect(ctx context.Context) error {
	if f.client != nil && f.client.IsConnectionOpen() && time.Until(f.expiry) > time.Minute {
		return nil
	}
	f.disconnect()
	if err := f.persistPending(); err != nil {
		return err
	}
	slog.Info("FUSION cloud authorization starting", "device", f.cfg.Key())
	tokens, err := f.auth.RefreshRelay(ctx, f.refresh)
	if err != nil {
		return err
	}
	if tokens.Refresh != f.refresh {
		f.pending = tokens.Refresh
		if err = f.persistPending(); err != nil {
			return err
		}
	}
	signature, user, err := f.auth.RelayAuthorization(ctx, tokens)
	if err != nil {
		return err
	}
	nonce, err := randomHex(16)
	if err != nil {
		return err
	}
	// A fresh UUID-like client ID and WSS custom-authorizer headers are used
	// only for the fixed, TLS-verified manufacturer broker.
	nonce = nonce[:8] + "-" + nonce[8:12] + "-" + nonce[12:16] + "-" + nonce[16:20] + "-" + nonce[20:]
	headers := http.Header{}
	headers.Set("x-amz-customauthorizer-name", "CustomAuthorizer")
	headers.Set("x-amz-customauthorizer-signature", signature)
	headers.Set("token-header", "Bearer "+tokens.Access)
	headers.Set("tenant", "da")
	headers.Set("content-type", "application/json")
	opts := paho.NewClientOptions().AddBroker(fusionBroker).SetClientID(user + "_" + nonce).SetHTTPHeaders(headers).SetTLSConfig(&tls.Config{MinVersion: tls.VersionTLS12}).SetCleanSession(true).SetAutoReconnect(false).SetConnectRetry(false).SetConnectTimeout(8 * time.Second).SetKeepAlive(30 * time.Second).SetOrderMatters(false)
	opts.SetConnectionLostHandler(func(_ paho.Client, _ error) { slog.Warn("FUSION cloud connection lost", "device", f.cfg.Key()) })
	c := paho.NewClient(opts)
	if err = waitRelay(ctx, c.Connect()); err != nil {
		c.Disconnect(0)
		return err
	}
	f.client = c
	f.expiry = time.Now().Add(tokens.Lifetime())
	queue := make(chan relayMessage, 64)
	f.messages = queue
	topics := map[string]string{
		f.shadow() + "/get/accepted":    "shadow",
		f.shadow() + "/get/rejected":    "rejected",
		f.shadow() + "/update/accepted": "shadow_event",
		f.shadow() + "/update/rejected": "shadow_update_rejected",
		f.ncp() + "/from_ncp":           "ncp",
	}
	for topic, kind := range topics {
		kind := kind
		t := c.Subscribe(topic, 0, func(_ paho.Client, m paho.Message) {
			if len(m.Payload()) > 65536 {
				return
			}
			select {
			case queue <- relayMessage{kind, append([]byte(nil), m.Payload()...)}:
			default:
			}
		})
		if err = waitRelay(ctx, t); err != nil {
			f.disconnect()
			return err
		}
		if sub, ok := t.(*paho.SubscribeToken); ok {
			for _, q := range sub.Result() {
				if q >= 128 {
					f.disconnect()
					return errors.New("FUSION subscription denied")
				}
			}
		}
	}
	slog.Info("FUSION cloud connected", "device", f.cfg.Key())
	return nil
}
func (f *Fusion) shadow() string { return "$aws/things/" + f.cfg.CloudThing + "/shadow" }
func (f *Fusion) ncp() string    { return "da_ctrl/" + f.cfg.CloudThing }

// send publishes a correlated NCP command and returns its request ID.
// The caller, not this transport helper, must verify the acknowledgement.
func (f *Fusion) send(ctx context.Context, command, port string, properties map[string]any) (string, error) {
	// Keep NCP operations serialized, with a gap between all sends.
	if delay := time.Until(f.lastSend.Add(time.Second)); delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return "", errors.New("FUSION request canceled")
		case <-timer.C:
		}
	}
	if ctx.Err() != nil {
		return "", errors.New("FUSION request canceled")
	}
	cid, e := randomHex(4)
	if e != nil {
		return "", e
	}
	body := map[string]any{"cid": cid, "time": time.Now().UTC().Format("2006-01-02T15:04:05Z"), "type": "command", "cn": command, "ct": "mobile"}
	if port != "" {
		data := map[string]any{"portName": port}
		if properties != nil {
			data["properties"] = properties
		}
		body["data"] = data
	}
	b, _ := json.Marshal(body)
	slog.Info("FUSION NCP request", "device", f.cfg.Key(), "operation", command, "port", port)
	f.lastSend = time.Now()
	return cid, waitRelay(ctx, f.client.Publish(f.ncp()+"/to_ncp", 1, false, b))
}

type ncpReply struct {
	CID     string          `json:"cid"`
	Type    string          `json:"type"`
	Command string          `json:"cn"`
	Status  *int            `json:"status"`
	Data    json.RawMessage `json:"data"`
}

// parseFusionState validates the expected port and normalizes typed fields
// from the supported telemetry aliases without retaining raw response data.
func parseFusionState(data json.RawMessage, port string) (State, error) {
	var reply struct {
		Port       string                     `json:"portName"`
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if json.Unmarshal(data, &reply) != nil || reply.Port != port {
		return State{}, errors.New("FUSION status response invalid")
	}
	p := reply.Properties
	var s State
	if json.Unmarshal(p["status"], &s.Status) != nil {
		return s, errors.New("FUSION status missing")
	}
	switch s.Status {
	case "standby", "idle", "setting", "cooking", "pause", "finish", "pairing", "precook", "parasetting", "maintain", "user_action", "powersave", "mainmenu":
	default:
		return State{}, errors.New("FUSION status unsupported")
	}
	intField := func(names ...string) *int {
		for _, n := range names {
			if raw, ok := p[n]; ok {
				var v *int
				if json.Unmarshal(raw, &v) == nil && v != nil {
					return v
				}
			}
		}
		return nil
	}
	boolField := func(names ...string) *bool {
		for _, n := range names {
			if raw, ok := p[n]; ok {
				var v *bool
				if json.Unmarshal(raw, &v) == nil && v != nil {
					return v
				}
			}
		}
		return nil
	}
	s.Available = true
	s.Temperature = intField("temp")
	s.CurrentTemperature = intField("cur_temp", "curr_temp", "current_temp")
	s.DurationSeconds = intField("time", "total_time")
	s.RemainingSeconds = intField("cur_time", "disp_time")
	s.Fahrenheit = boolField("temp_unit")
	s.DrawerOpen = boolField("drawer_open", "drw_opn")
	s.ProbeRequired = boolField("probe_required", "probe_rqrd")
	s.Preset = intField("preset", "method")
	return s, nil
}

// Read obtains correlated FUSION appliance telemetry by discovering the
// advertised NCP interfaces and reading the recognized status port. A
// reported shadow may indicate standby when fresh NCP state is unavailable;
// that fallback does not authorize control-port writes.
func (f *Fusion) Read(ctx context.Context) (State, error) {
	f.lastNCPRead = false
	if err := f.connect(ctx); err != nil {
		return State{}, err
	}
	// A fresh, correlated NCP reply is required for cooking state. Do not
	// replay stale push data; shadow power-off is only a standby fallback.
	for i := 0; i < cap(f.messages) && len(f.messages) > 0; i++ {
		<-f.messages
	}
	shadowCID, err := randomHex(8)
	if err != nil {
		return State{}, err
	}
	shadowRequest, _ := json.Marshal(map[string]string{"clientToken": shadowCID})
	if err := waitRelay(ctx, f.client.Publish(f.shadow()+"/get", 1, false, shadowRequest)); err != nil {
		return State{}, err
	}
	command := "getPort"
	if f.port == "" || f.controlPort == "" {
		command = "getAllPorts"
	}
	readPort := f.port
	if command == "getAllPorts" {
		readPort = ""
	}
	cid, err := f.send(ctx, command, readPort, nil)
	if err != nil {
		return State{}, err
	}
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	shadowOff, shadowKnown := false, false
	var ncpFailure error
	for {
		select {
		case <-ctx.Done():
			return State{}, errors.New("FUSION read canceled")
		case <-timer.C:
			if shadowOff {
				return f.shadowStandby(), nil
			}
			if ncpFailure != nil {
				return State{}, ncpFailure
			}
			return State{}, errors.New("FUSION device did not report status; wake it at its control panel if asleep")
		case msg := <-f.messages:
			if msg.kind == "shadow" {
				var shadow struct {
					ClientToken string `json:"clientToken"`
					State       struct {
						Reported struct {
							Power *bool `json:"powerOn"`
						} `json:"reported"`
					} `json:"state"`
				}
				if json.Unmarshal(msg.body, &shadow) == nil && shadow.ClientToken == shadowCID && shadow.State.Reported.Power != nil {
					shadowKnown = true
					shadowOff = !*shadow.State.Reported.Power
					if ncpFailure != nil {
						if shadowOff {
							return f.shadowStandby(), nil
						}
						return State{}, ncpFailure
					}
				}
				continue
			}
			if msg.kind != "ncp" || ncpFailure != nil {
				continue
			}
			var reply ncpReply
			if json.Unmarshal(msg.body, &reply) != nil || reply.CID != cid || reply.Command != command || reply.Type == "event" || reply.Status == nil {
				continue
			}
			slog.Info("FUSION NCP response", "device", f.cfg.Key(), "operation", command, "status", *reply.Status)
			if *reply.Status != 0 {
				if *reply.Status == 8 {
					f.port, f.controlPort = "", ""
				}
				if shadowOff {
					return f.shadowStandby(), nil
				}
				ncpFailure = fmt.Errorf("FUSION device read rejected (NCP status %d)", *reply.Status)
				if shadowKnown {
					return State{}, ncpFailure
				}
				continue
			}
			if command == "getAllPorts" {
				f.ports = discoverFusionPorts(reply.Data)
				f.port, f.controlPort = f.ports.status, f.ports.control
				if f.port == "" {
					if shadowOff {
						return f.shadowStandby(), nil
					}
					ncpFailure = errors.New("FUSION airfryer status port not advertised")
					if shadowKnown {
						return State{}, ncpFailure
					}
					continue
				}
				command = "getPort"
				cid, err = f.send(ctx, command, f.port, nil)
				if err != nil {
					return State{}, err
				}
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(8 * time.Second)
				continue
			}
			s, e := parseFusionState(reply.Data, f.port)
			if e == nil {
				f.lastNCPRead = true
				f.profile = f.ports.family(f.cfg.Model, s, reply.Data)
				if f.profile != unknown {
					if f.profile != f.lastProfile {
						slog.Info("FUSION protocol detected", "device", f.cfg.Key(), "protocol", string(f.profile), "control_advertised", f.ports.writable(f.profile))
					}
					f.lastProfile = f.profile
				} else {
					f.lastProfile = unknown
				}
				if f.profile.venus() && f.ports.auxiliary != "" {
					f.readAuxiliary(ctx, &s)
				}
				s = annotateState(s, f.cfg, f.profile, f.ports.writable(f.profile), true)
				b, _ := json.Marshal(s)
				slog.Info("FUSION device state read", "device", f.cfg.Key(), "state", string(b))
			}
			return s, e
		}
	}
}

// The reported shadow is useful for detecting sleep, but cannot authorize
// a control-port write or be substituted for a confirmed NCP cooking state.
func (f *Fusion) shadowStandby() State {
	slog.Info("FUSION standby from reported cloud shadow; NCP state unavailable", "device", f.cfg.Key())
	return annotateState(State{Available: true, Status: "standby"}, f.cfg, f.lastProfile, false, true)
}

// Read the advertised Venus auxiliary port for fresh drawer/probe information.
// Never merge an unsolicited push, old reading or another port's reply.
func (f *Fusion) readAuxiliary(ctx context.Context, s *State) {
	if s.DrawerOpen != nil && s.ProbeRequired != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	cid, err := f.send(ctx, "getPort", f.ports.auxiliary, nil)
	if err != nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case msg := <-f.messages:
			var r ncpReply
			if msg.kind != "ncp" || json.Unmarshal(msg.body, &r) != nil || r.CID != cid || r.Command != "getPort" || r.Type == "event" || r.Status == nil {
				continue
			}
			if *r.Status != 0 {
				return
			}
			var data struct {
				Port       string                     `json:"portName"`
				Properties map[string]json.RawMessage `json:"properties"`
			}
			if json.Unmarshal(r.Data, &data) != nil || data.Port != f.ports.auxiliary {
				return
			}
			for _, x := range []struct {
				keys []string
				out  **bool
			}{
				{[]string{"drawer_open", "drw_opn"}, &s.DrawerOpen},
				{[]string{"probe_required", "probe_rqrd"}, &s.ProbeRequired},
			} {
				for _, key := range x.keys {
					var v *bool
					if json.Unmarshal(data.Properties[key], &v) == nil && v != nil {
						// When reports disagree, never infer a closed drawer or an unused probe.
						if *x.out == nil || *v {
							*x.out = v
						}
						break
					}
				}
			}
			return
		}
	}
}
