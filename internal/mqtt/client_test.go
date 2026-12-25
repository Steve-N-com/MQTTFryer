package mqtt

import (
	"context"
	"github.com/Steve-N-com/MQTTFryer/internal/airfryer"
	"github.com/Steve-N-com/MQTTFryer/internal/config"
	"testing"
	"time"
)

func TestPublishState(t *testing.T) {
	zero := 0
	falseVal := false
	out := map[string]string{}
	publishState("room/fryer/", airfryer.State{Available: true, Status: "idle", RemainingSeconds: &zero, Fahrenheit: &falseVal, Protocol: "fusion/spectre", Capabilities: []string{"refresh"}}, func(k, v string, retain bool) {
		if !retain {
			t.Fatal("state must be retained")
		}
		out[k] = v
	})
	if out["room/fryer/remaining_seconds"] != "0" || out["room/fryer/fahrenheit"] != "false" || out["room/fryer/available"] != "online" {
		t.Fatal(out)
	}
	if out["room/fryer/protocol"] != "fusion/spectre" || out["room/fryer/capabilities"] != `["refresh"]` {
		t.Fatal("missing protocol capabilities")
	}
	if v, ok := out["room/fryer/temperature"]; !ok || v != "" {
		t.Fatal("missing field must clear stale state")
	}
}

func TestCommandSubscriptionsAndFreshness(t *testing.T) {
	d := config.Device{Adapter: "fusion"}
	if len(commandNames(d)) != 0 {
		t.Fatal("commands enabled by default")
	}
	d.AllowCommands = true
	if len(commandNames(d)) != 4 {
		t.Fatal("missing non-start commands")
	}
	d.AllowStartCommands = true
	if names := commandNames(d); len(names) != 6 || names[4] != "start" || names[5] != "resume" {
		t.Fatal("missing heating commands")
	}
	d.Adapter = "spectre"
	if len(commandNames(d)) != 4 {
		t.Fatal("local start enabled")
	}
	for _, name := range []string{"start", "resume", "pause", "stop"} {
		if !commandPayloadAllowed(name, false, false, 0) || commandPayloadAllowed(name, true, false, 0) || commandPayloadAllowed(name, false, true, 0) || commandPayloadAllowed(name, false, false, 1) {
			t.Fatal("invalid command admission")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := command{ctx: ctx, received: time.Now()}
	if !c.fresh() {
		t.Fatal("new command expired")
	}
	c.received = time.Now().Add(-11 * time.Second)
	if c.fresh() {
		t.Fatal("stale command allowed")
	}
	c.received = time.Now()
	cancel()
	if c.fresh() {
		t.Fatal("command from closed connection allowed")
	}
}
