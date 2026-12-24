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

type Snapshot struct {
	MQTTConnected bool                    `json:"mqtt_connected"`
	MQTTError     string                  `json:"mqtt_error,omitempty"`
	Devices       map[string]DeviceStatus `json:"devices"`
}
type DeviceStatus struct {
	State   airfryer.State `json:"state"`
	Error   string         `json:"error,omitempty"`
	Updated time.Time      `json:"updated"`
}
type Monitor struct {
	mu       sync.RWMutex
	snapshot Snapshot
}

func (m *Monitor) Get() Snapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s := Snapshot{MQTTConnected: m.snapshot.MQTTConnected, MQTTError: m.snapshot.MQTTError, Devices: map[string]DeviceStatus{}}
	for k, v := range m.snapshot.Devices {
		s.Devices[k] = v
	}
	return s
}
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

type command struct{ name, value string }
type worker struct {
	cfg      config.Device
	refresh  chan struct{}
	commands chan command
}

func signal(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}
func Run(ctx context.Context, c config.Config, monitor *Monitor, store *config.Store) {
	monitor.Reset()
	slog.Info("MQTT worker starting", "tls", c.MQTT.TLS, "qos", c.MQTT.QoS, "devices", len(c.Devices), "retry_seconds", c.MQTT.RetryIntervalSeconds())
	workers := make([]*worker, 0, len(c.Devices))
	for _, d := range c.Devices {
		workers = append(workers, &worker{d.Defaults(), make(chan struct{}, 1), make(chan command, 1)})
	}
	prefix := strings.Trim(c.MQTT.TopicPrefix, "/")
	scheme := "tcp"
	if c.MQTT.TLS {
		scheme = "ssl"
	}
	opts := paho.NewClientOptions().AddBroker(scheme+"://"+net.JoinHostPort(strings.Trim(c.MQTT.Host, "[]"), fmt.Sprint(c.MQTT.Port))).SetClientID(c.MQTT.ClientID).SetUsername(c.MQTT.Username).SetPassword(c.MQTT.Password).SetAutoReconnect(false).SetConnectRetry(false).SetConnectTimeout(5*time.Second).SetDialer(&net.Dialer{Timeout: 5 * time.Second}).SetCleanSession(true).SetOrderMatters(false).SetWill(prefix+"/bridge/available", "offline", c.MQTT.QoS, true)
	onConnected := func(client paho.Client) {
		client.Publish(prefix+"/bridge/available", c.MQTT.QoS, true, "online")
		watchSubscription := func(t paho.Token, device, command string) {
			if !t.WaitTimeout(2*time.Second) || t.Error() != nil {
				slog.Warn("MQTT subscription failed or timed out", "device", device, "command", command)
			} else {
				slog.Info("MQTT subscribed", "device", device, "command", command)
			}
		}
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
			go watchSubscription(t, w.cfg.Key(), "refresh")
			if w.cfg.AllowCommands {
				for _, name := range []string{"pause", "stop", "set_temperature", "set_duration_seconds"} {
					name := name
					t := client.Subscribe(base+"/"+name, c.MQTT.QoS, func(_ paho.Client, m paho.Message) {
						if ctx.Err() != nil || m.Retained() || m.Duplicate() || len(m.Payload()) > 16 || ((name == "pause" || name == "stop") && len(m.Payload()) != 0) {
							slog.Warn("MQTT command ignored", "device", w.cfg.Key(), "command", name, "retained", m.Retained(), "duplicate", m.Duplicate())
							return
						}
						select {
						case w.commands <- command{name, string(m.Payload())}:
							slog.Info("MQTT command queued", "device", w.cfg.Key(), "command", name)
						default:
							slog.Warn("MQTT command dropped; queue full", "device", w.cfg.Key(), "command", name)
						}
					})
					go watchSubscription(t, w.cfg.Key(), name)
				}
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
		runBroker(ctx, opts, c.MQTT, time.Duration(c.MQTT.RetryIntervalSeconds())*time.Second, monitor, func(client paho.Client) {
			setActive(client)
			onConnected(client)
		}, func() { setActive(nil) }, func() {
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
}

func (w *worker) run(ctx context.Context, m *Monitor, publish func(string, string, bool), store *config.Store) {
	base := w.cfg.Key() + "/"
	logger := slog.With("device", w.cfg.Key())
	logger.Info("device worker starting", "host", w.cfg.Host, "port", w.cfg.Port, "scheme", w.cfg.Scheme, "idle_seconds", w.cfg.IdleSeconds, "cooking_seconds", w.cfg.CookingSeconds, "retry_seconds", w.cfg.RetrySeconds, "commands_enabled", w.cfg.AllowCommands)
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
		state := DeviceStatus{State: s, Updated: time.Now()}
		if e != nil {
			online = false
			state.Error = e.Error()
			publish(base+"available", "offline", true)
			interval = time.Duration(w.cfg.RetrySeconds) * time.Second
			logger.Warn("device offline; retry scheduled", "retry_seconds", w.cfg.RetrySeconds)
		} else {
			publishState(base, s, publish)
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
		m.set(w.cfg.Key(), state)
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
			if e := adapter.Command(ctx, cmd.name, cmd.value); e != nil {
				publish(base+"command_result", cmd.name+": rejected", false)
			} else {
				publish(base+"command_result", cmd.name+": accepted", false)
			}
		}
	}
}

func publishState(base string, s airfryer.State, publish func(string, string, bool)) {
	b, _ := json.Marshal(s)
	publish(base+"state", string(b), true)
	publish(base+"status", s.Status, true)
	for k, v := range map[string]*int{"temperature": s.Temperature, "current_temperature": s.CurrentTemperature, "duration_seconds": s.DurationSeconds, "remaining_seconds": s.RemainingSeconds, "program": s.Preset} {
		value := ""
		if v != nil {
			value = strconv.Itoa(*v)
		}
		publish(base+k, value, true)
	}
	for k, v := range map[string]*bool{"fahrenheit": s.Fahrenheit, "drawer_open": s.DrawerOpen} {
		value := ""
		if v != nil {
			value = strconv.FormatBool(*v)
		}
		publish(base+k, value, true)
	}
	publish(base+"available", "online", true)
}
