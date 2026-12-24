package mqtt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Steve-N-com/MQTTFryer/internal/config"
	"github.com/eclipse/paho.mqtt.golang/packets"
)

func waitBroker(t *testing.T, m *Monitor, connected bool, reason string) {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		s := m.Get()
		if s.MQTTConnected == connected && s.MQTTError == reason {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	s := m.Get()
	t.Fatalf("broker status: connected=%v error=%q; want %v %q", s.MQTTConnected, s.MQTTError, connected, reason)
}

// Simulated MQTT v3 broker. Only loopback and synthesized messages are used.
func startTestBroker(t *testing.T, addr string, code byte) (func(), <-chan string) {
	t.Helper()
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	return startTestBrokerListener(t, listener, code)
}

func startTestBrokerListener(t *testing.T, listener net.Listener, code byte) (func(), <-chan string) {
	t.Helper()
	var mu sync.Mutex
	var active net.Conn
	stopped := false
	messages := make(chan string, 16)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			func() {
				mu.Lock()
				if stopped {
					mu.Unlock()
					conn.Close()
					return
				}
				active = conn
				mu.Unlock()
				defer func() { conn.Close(); mu.Lock(); active = nil; mu.Unlock() }()
				_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
				p, err := packets.ReadPacket(conn)
				if err != nil {
					return
				}
				if _, ok := p.(*packets.ConnectPacket); !ok {
					return
				}
				ack := packets.NewControlPacket(packets.Connack).(*packets.ConnackPacket)
				ack.ReturnCode = code
				if ack.Write(conn) != nil || code != 0 {
					return
				}
				for {
					p, err := packets.ReadPacket(conn)
					if err != nil {
						return
					}
					switch v := p.(type) {
					case *packets.PublishPacket:
						if strings.HasSuffix(v.TopicName, "/bridge/available") {
							messages <- string(v.Payload)
						}
					case *packets.SubscribePacket:
						ack := packets.NewControlPacket(packets.Suback).(*packets.SubackPacket)
						ack.MessageID = v.MessageID
						ack.ReturnCodes = append([]byte(nil), v.Qoss...)
						if ack.Write(conn) != nil {
							return
						}
					case *packets.DisconnectPacket:
						return
					}
				}
			}()
		}
	}()
	return func() {
		mu.Lock()
		defer mu.Unlock()
		stopped = true
		_ = listener.Close()
		if active != nil {
			_ = active.Close()
		}
	}, messages
}

func TestBrokerInitialFailureRecoveryAndRedaction(t *testing.T) {
	// Reserve a port, then close it so that initial attempts are refused.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	c := config.Default()
	c.MQTT.Port, c.MQTT.Host, c.MQTT.QoS = port, "127.0.0.1", 0
	c.MQTT.RetrySeconds = 1
	c.MQTT.Username, c.MQTT.Password, c.MQTT.ClientID = "fixture-user-private", "fixture-password-private", "fixture-id-private"
	m := &Monitor{}
	var logs bytes.Buffer
	oldLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(oldLogger)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { Run(ctx, c, m, nil); close(done) }()
	defer func() { cancel(); <-done }()
	waitBroker(t, m, false, "Broker connection refused")
	time.Sleep(1200 * time.Millisecond) // duplicate failure should not log again
	stopReject, _ := startTestBroker(t, addr, packets.ErrRefusedNotAuthorised)
	defer stopReject()
	waitBroker(t, m, false, "Broker rejected authentication or authorization")
	stopReject()
	stop, messages := startTestBroker(t, addr, packets.Accepted)
	defer stop()
	waitBroker(t, m, true, "")
	select {
	case v := <-messages:
		if v != "online" {
			t.Fatalf("unexpected availability %q", v)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("no online publication")
	}
	// Drop an established connection and restart the mock broker. The same
	// interval and diagnostic path applies after loss, without restarting Run.
	stop()
	deadline := time.Now().Add(4 * time.Second)
	for m.Get().MQTTConnected && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if m.Get().MQTTConnected || m.Get().MQTTError == "" {
		t.Fatal("loss was not diagnosed")
	}
	stop2, messages2 := startTestBroker(t, addr, packets.Accepted)
	defer stop2()
	waitBroker(t, m, true, "")
	select {
	case v := <-messages2:
		if v != "online" {
			t.Fatalf("unexpected recovery availability %q", v)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("no recovery publication")
	}
	cancel()
	select {
	case v := <-messages2:
		if v != "offline" {
			t.Fatalf("unexpected availability %q", v)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("no offline publication")
	}
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("worker did not stop")
	}
	if strings.Count(logs.String(), "Broker connection refused") != 1 {
		t.Fatalf("duplicate failures not suppressed: %s", logs.String())
	}
	for _, secret := range []string{c.MQTT.Username, c.MQTT.Password, c.MQTT.ClientID, addr} {
		if strings.Contains(logs.String(), secret) {
			t.Fatal("broker data leaked in log")
		}
	}
	b, _ := json.Marshal(m.Get())
	if strings.Contains(string(b), c.MQTT.Password) {
		t.Fatal("secret leaked in snapshot")
	}
}

func TestBrokerErrorIsAllowlisted(t *testing.T) {
	secret := "fake-secret-that-must-not-leak"
	if got := brokerError(errors.New(secret)); strings.Contains(got, secret) || got != "Broker connection failed (unknown cause)" {
		t.Fatalf("unexpected error category %q", got)
	}
}

func TestBrokerCancelDuringRetry(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	c := config.Default()
	c.MQTT.Host, c.MQTT.Port, c.MQTT.RetrySeconds = "127.0.0.1", port, 30
	m := &Monitor{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { Run(ctx, c, m, nil); close(done) }()
	waitBroker(t, m, false, "Broker connection refused")
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("shutdown waited for 30s retry")
	}
}
