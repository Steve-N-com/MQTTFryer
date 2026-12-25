package airfryer

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Steve-N-com/MQTTFryer/internal/config"
	paho "github.com/eclipse/paho.mqtt.golang"
)

type doneToken struct{ paho.Token }

func (doneToken) Done() <-chan struct{} { c := make(chan struct{}); close(c); return c }
func (doneToken) Error() error          { return nil }

type relayFixture struct {
	paho.Client
	queue chan relayMessage
	calls []string
	t     *testing.T
}

func (r *relayFixture) IsConnectionOpen() bool { return true }
func (r *relayFixture) Publish(topic string, qos byte, retain bool, payload interface{}) paho.Token {
	if retain || qos != 1 {
		r.t.Fatal("incorrect publish flags")
	}
	var p struct {
		CID     string `json:"cid"`
		Command string `json:"cn"`
		Data    struct {
			Port string `json:"portName"`
		} `json:"data"`
	}
	b, ok := payload.([]byte)
	if !ok {
		r.t.Fatal("invalid payload")
	}
	if json.Unmarshal(b, &p) != nil {
		r.t.Fatal("invalid JSON")
	}
	if topic == "$aws/things/fixture-thing/shadow/get" {
		return doneToken{}
	}
	if topic != "da_ctrl/fixture-thing/to_ncp" {
		r.t.Fatal("wrong topic")
	}
	r.calls = append(r.calls, p.Command)
	var data json.RawMessage
	switch p.Command {
	case "getAllPorts":
		data = json.RawMessage(`[{"portName":"Status","direction":"read"},{"portName":"Control","direction":"write"}]`)
	case "getPort":
		if p.Data.Port != "Status" {
			r.t.Fatal("wrong port")
		}
		data = json.RawMessage(`{"portName":"Status","properties":{"status":"cooking","temp":180,"curr_temp":150,"cur_time":322,"time":600,"temp_unit":false,"drw_opn":false}}`)
	default:
		r.t.Fatal("unexpected mutating command")
	}
	// Unrelated messages must not satisfy the request.
	r.queue <- relayMessage{"ncp", []byte(`{"cid":"unrelated","cn":"getPort","status":0}`)}
	b, _ = json.Marshal(map[string]any{"cid": p.CID, "cn": p.Command, "status": 0, "data": data})
	r.queue <- relayMessage{"ncp", b}
	return doneToken{}
}
func TestFusionReadOnlyPolling(t *testing.T) {
	q := make(chan relayMessage, 64)
	r := &relayFixture{queue: q, t: t}
	f := &Fusion{cfg: config.Device{CloudThing: "fixture-thing"}, client: r, expiry: time.Now().Add(time.Hour), messages: q}
	for i := 0; i < 2; i++ {
		s, e := f.Read(context.Background())
		if e != nil || !s.Available || s.Status != "cooking" || s.RemainingSeconds == nil || *s.RemainingSeconds != 322 || s.Fahrenheit == nil || *s.Fahrenheit {
			t.Fatalf("invalid state: %v", e)
		}
	}
	if len(r.calls) != 3 || r.calls[0] != "getAllPorts" || r.calls[1] != "getPort" || r.calls[2] != "getPort" {
		t.Fatal("unexpected poll sequence")
	}
	if f.Command(context.Background(), "start", "") != ErrUnsupported {
		t.Fatal("remote write accepted")
	}
}
