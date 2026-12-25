// Package mqtt connects the appliance workers to the configured MQTT broker.
// It publishes retained telemetry, receives bounded command batches, and
// maintains a thread-safe status snapshot for the web interface.
//
// Each appliance has one worker for real I/O and an independent estimated
// cooking countdown. Broker reconnects do not recreate or share appliance
// command execution across devices.
package mqtt

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Steve-N-com/MQTTFryer/internal/airfryer"
	"github.com/Steve-N-com/MQTTFryer/internal/config"
	paho "github.com/eclipse/paho.mqtt.golang"
)

// Snapshot is a point-in-time view of broker connectivity and device status.
type Snapshot struct {
	MQTTConnected bool                    `json:"mqtt_connected"`
	MQTTError     string                  `json:"mqtt_error,omitempty"`
	Devices       map[string]DeviceStatus `json:"devices"`
}

// DeviceStatus combines normalized telemetry, the latest read error and
// the timestamp of the latest device read attempt (not a countdown tick).
type DeviceStatus struct {
	State   airfryer.State `json:"state"`
	Error   string         `json:"error,omitempty"`
	Updated time.Time      `json:"updated"`
}

// Monitor synchronizes status snapshots shared between workers and HTTP handlers.
type Monitor struct {
	mu       sync.RWMutex
	snapshot Snapshot
}

// Get returns an independent snapshot map. State values and their optional
// field pointers are treated as immutable by producers and callers.
func (m *Monitor) Get() Snapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s := Snapshot{MQTTConnected: m.snapshot.MQTTConnected, MQTTError: m.snapshot.MQTTError, Devices: map[string]DeviceStatus{}}
	for k, v := range m.snapshot.Devices {
		s.Devices[k] = v
	}
	return s
}

// Reset clears device and broker status for a new worker generation.
func (m *Monitor) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.snapshot = Snapshot{Devices: map[string]DeviceStatus{}}
}
func (m *Monitor) brokerStatus(connected bool, reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.snapshot.MQTTConnected, m.snapshot.MQTTError = connected, reason
}
func (m *Monitor) set(key string, v DeviceStatus) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.snapshot.Devices[key] = v
}

// command models one queued operation or an ordered device batch. Its
// context belongs to the broker connection that received it.
type command struct {
	name, value string
	steps       []commandStep
	batch       bool
	ctx         context.Context
	received    time.Time
}

// commandNames selects subscribed individual control topics from operator
// configuration; actual command execution still checks device capabilities.
func commandNames(d config.Device) []string {
	if !d.AllowCommands {
		return nil
	}
	names := []string{"pause", "stop", "set_temperature", "set_duration_seconds"}
	if d.Adapter == "fusion" && d.AllowStartCommands {
		names = append(names, "start", "resume")
	}
	return names
}

// commandPayloadAllowed rejects retained, duplicate and malformed
// individual command messages before admission to the bounded queue.
func commandPayloadAllowed(name string, retained, duplicate bool, length int) bool {
	if retained || duplicate || length > 16 {
		return false
	}
	switch name {
	case "pause", "stop", "start", "resume":
		return length == 0
	case "set_temperature", "set_duration_seconds":
		return length > 0
	default:
		return false
	}
}

// fresh checks that a queued command is recent and its broker connection
// has not been canceled.
func (c command) fresh() bool {
	return c.ctx != nil && c.ctx.Err() == nil && time.Since(c.received) <= 10*time.Second
}

// worker owns one appliance's refresh signal and bounded command queue.
type worker struct {
	cfg      config.Device
	refresh  chan struct{}
	commands chan command
}

// signal coalesces duplicate refresh or state-change signals without blocking.
func signal(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// Run starts one worker per configured appliance and owns the MQTT broker
// lifecycle. It returns only after cancellation, device shutdown, final
// availability publication and subscription logging tasks have completed.
func Run(ctx context.Context, c config.Config, monitor *Monitor, store *config.Store) {
	monitor.Reset()
	slog.Info("MQTT worker starting", "tls", c.MQTT.TLS, "qos", c.MQTT.QoS, "devices", len(c.Devices), "retry_seconds", c.MQTT.RetryIntervalSeconds())
	workers := make([]*worker, 0, len(c.Devices))
	for _, d := range c.Devices {
		workers = append(workers, &worker{d.Defaults(), make(chan struct{}, 1), make(chan command, 1)})
	}
	byDevice := make(map[string]*worker, len(workers))
	for _, w := range workers {
		byDevice[w.cfg.Key()] = w
	}
	prefix := strings.Trim(c.MQTT.TopicPrefix, "/")
	scheme := "tcp"
	if c.MQTT.TLS {
		scheme = "ssl"
	}
	opts := paho.NewClientOptions().AddBroker(scheme+"://"+net.JoinHostPort(strings.Trim(c.MQTT.Host, "[]"), fmt.Sprint(c.MQTT.Port))).SetClientID(c.MQTT.ClientID).SetUsername(c.MQTT.Username).SetPassword(c.MQTT.Password).SetAutoReconnect(false).SetConnectRetry(false).SetConnectTimeout(5*time.Second).SetDialer(&net.Dialer{Timeout: 5 * time.Second}).SetCleanSession(true).SetOrderMatters(false).SetWill(prefix+"/bridge/available", "offline", c.MQTT.QoS, true)
	var subscriptions sync.WaitGroup
	onConnected := func(client paho.Client, connCtx context.Context) {
		client.Publish(prefix+"/bridge/available", c.MQTT.QoS, true, "online")
		watchSubscription := func(t paho.Token, device, command string) {
			subscriptions.Add(1)
			go func() {
				defer subscriptions.Done()
				if !t.WaitTimeout(2*time.Second) || t.Error() != nil {
					slog.Warn("MQTT subscription failed or timed out", "device", device, "command", command)
				} else {
					slog.Info("MQTT subscribed", "device", device, "command", command)
				}
			}()
		}
		t := client.Subscribe(prefix+"/command", c.MQTT.QoS, func(_ paho.Client, m paho.Message) {
			queueCommandBatch(connCtx, m.Payload(), m.Retained(), m.Duplicate(), byDevice)
		})
		watchSubscription(t, "bridge", "command")
		for _, w := range workers {
			w := w
			base := prefix + "/" + w.cfg.Key()
			t := client.Subscribe(base+"/refresh", c.MQTT.QoS, func(_ paho.Client, m paho.Message) {
				if ctx.Err() == nil && !m.Retained() {
					slog.Info("MQTT refresh received", "device", w.cfg.Key())
					signal(w.refresh)
				} else {
					slog.Info("MQTT refresh ignored", "device", w.cfg.Key(), "retained", m.Retained())
				}
			})
			watchSubscription(t, w.cfg.Key(), "refresh")
			for _, name := range commandNames(w.cfg) {
				name := name
				t := client.Subscribe(base+"/"+name, c.MQTT.QoS, func(_ paho.Client, m paho.Message) {
					if connCtx.Err() != nil || !commandPayloadAllowed(name, m.Retained(), m.Duplicate(), len(m.Payload())) {
						slog.Warn("MQTT command ignored", "device", w.cfg.Key(), "command", name, "retained", m.Retained(), "duplicate", m.Duplicate())
						return
					}
					select {
					case w.commands <- command{name: name, value: string(m.Payload()), ctx: connCtx, received: time.Now()}:
						slog.Info("MQTT command queued", "device", w.cfg.Key(), "command", name)
					default:
						slog.Warn("MQTT command dropped; queue full", "device", w.cfg.Key(), "command", name)
					}
				})
				watchSubscription(t, w.cfg.Key(), name)
			}
			signal(w.refresh)
		}
	}
	var activeMu sync.RWMutex
	var active paho.Client
	setActive := func(client paho.Client) {
		activeMu.Lock()
		defer activeMu.Unlock()
		active = client
	}
	var wg sync.WaitGroup
	publish := func(topic, payload string, retain bool) {
		activeMu.RLock()
		client := active
		activeMu.RUnlock()
		if client == nil || !client.IsConnectionOpen() {
			return
		}
		t := client.Publish(prefix+"/"+topic, c.MQTT.QoS, retain, payload)
		if !t.WaitTimeout(2*time.Second) || t.Error() != nil {
			slog.Warn("MQTT publish failed or timed out", "topic", topic)
		}
	}
	workersDone := make(chan struct{})
	brokerDone := make(chan struct{})
	go func() {
		defer close(brokerDone)
		var cancelConnection context.CancelFunc
		runBroker(ctx, opts, c.MQTT, time.Duration(c.MQTT.RetryIntervalSeconds())*time.Second, monitor, func(client paho.Client) {
			setActive(client)
			connCtx, cancel := context.WithCancel(ctx)
			cancelConnection = cancel
			onConnected(client, connCtx)
		}, func() {
			if cancelConnection != nil {
				cancelConnection()
			}
			setActive(nil)
		}, func() {
			<-workersDone
			for _, w := range workers {
				publish(w.cfg.Key()+"/available", "offline", true)
			}
			publish("bridge/available", "offline", true)
		})
	}()
	for _, w := range workers {
		wg.Add(1)
		go func(w *worker) { defer wg.Done(); w.run(ctx, monitor, publish, store) }(w)
	}
	<-ctx.Done()
	slog.Info("MQTT worker stopping")
	wg.Wait()
	close(workersDone)
	<-brokerDone
	// The broker loop is the only subscription producer. Join all of its
	// logging tasks before returning so a restart cannot leak old tasks.
	subscriptions.Wait()
}

// run serializes device reads, explicit refreshes and commands while
// the independent telemetry countdown estimates remaining cooking time.
func (w *worker) run(ctx context.Context, m *Monitor, publish func(string, string, bool), store *config.Store) {
	base := w.cfg.Key() + "/"
	logger := slog.With("device", w.cfg.Key())
	logger.Info("device worker starting", "host", w.cfg.Host, "port", w.cfg.Port, "scheme", w.cfg.Scheme, "idle_seconds", w.cfg.IdleSeconds, "cooking_seconds", w.cfg.CookingSeconds, "retry_seconds", w.cfg.RetrySeconds, "commands_enabled", w.cfg.AllowCommands, "start_commands_enabled", w.cfg.AllowStartCommands)
	defer logger.Info("device worker stopped")
	var adapter interface {
		airfryer.Adapter
		Close()
	}
	var e error
	if w.cfg.Adapter == "fusion" {
		adapter, e = airfryer.NewFusion(w.cfg, store)
	} else {
		adapter, e = airfryer.NewSpectre(w.cfg)
	}
	if e != nil {
		logger.Warn("device adapter initialization failed", "reason", e.Error())
		failure := DeviceStatus{Error: e.Error(), Updated: time.Now()}
		m.set(w.cfg.Key(), failure)
		for {
			publish(base+"available", "offline", true)
			select {
			case <-ctx.Done():
				return
			case <-w.refresh:
			case <-time.After(time.Duration(w.cfg.RetrySeconds) * time.Second):
			}
		}
	}
	defer adapter.Close()
	telemetry := &deviceTelemetry{key: w.cfg.Key(), monitor: m, publish: publish, updates: make(chan struct{}, 1)}
	countdownCtx, stopCountdown := context.WithCancel(ctx)
	countdownDone := make(chan struct{})
	go func() {
		defer close(countdownDone)
		telemetry.run(countdownCtx)
	}()
	defer func() {
		stopCountdown()
		<-countdownDone
	}()
	online := false
	interval := time.Duration(w.cfg.IdleSeconds) * time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		s, e := adapter.Read(ctx)
		if ctx.Err() != nil {
			return
		}
		telemetry.report(s, e, time.Now())
		if e != nil {
			online = false
			interval = time.Duration(w.cfg.RetrySeconds) * time.Second
			logger.Warn("device offline; retry scheduled", "retry_seconds", w.cfg.RetrySeconds)
		} else {
			if !online {
				logger.Info("device online")
			}
			online = true
			interval = time.Duration(w.cfg.IdleSeconds) * time.Second
			if s.Active() {
				interval = time.Duration(w.cfg.CookingSeconds) * time.Second
			}
		}
		if w.cfg.Adapter == "fusion" {
			minimum := 60 * time.Second
			if e != nil {
				minimum = 30 * time.Second
			} else if s.Active() {
				minimum = 20 * time.Second
			}
			if interval < minimum {
				interval = minimum
			}
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		case <-w.refresh:
			timer.Stop()
			logger.Info("device refresh requested")
		case cmd := <-w.commands:
			timer.Stop()
			if ctx.Err() != nil {
				return
			}
			executeCommand(cmd, w.cfg, func(commandCtx context.Context, name, value string) error {
				if name != "refresh" {
					return adapter.Command(commandCtx, name, value)
				}
				state, err := adapter.Read(commandCtx)
				if commandCtx.Err() == nil {
					telemetry.report(state, err, time.Now())
				}
				return err
			}, func(name, result string) {
				publish(base+"command_result", name+": "+result, false)
			}, batchRetryDelay)
		}
	}
}

// publishState publishes a full retained state snapshot and individual
// telemetry topics. Empty values clear previously retained optional fields.
func publishState(base string, s airfryer.State, publish func(string, string, bool)) {
	b, _ := json.Marshal(s)
	publish(base+"state", string(b), true)
	publish(base+"status", s.Status, true)
	publish(base+"protocol", s.Protocol, true)
	caps := s.Capabilities
	if caps == nil {
		caps = []string{}
	}
	capJSON, _ := json.Marshal(caps)
	publish(base+"capabilities", string(capJSON), true)
	for k, v := range map[string]*int{"temperature": s.Temperature, "current_temperature": s.CurrentTemperature, "duration_seconds": s.DurationSeconds, "remaining_seconds": s.RemainingSeconds, "program": s.Preset} {
		value := ""
		if v != nil {
			value = strconv.Itoa(*v)
		}
		publish(base+k, value, true)
	}
	for k, v := range map[string]*bool{"fahrenheit": s.Fahrenheit, "drawer_open": s.DrawerOpen, "probe_required": s.ProbeRequired} {
		value := ""
		if v != nil {
			value = strconv.FormatBool(*v)
		}
		publish(base+k, value, true)
	}
	publish(base+"available", "online", true)
}
