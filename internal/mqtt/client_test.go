package mqtt

import (
	"github.com/Steve-N-com/MQTTFryer/internal/airfryer"
	"testing"
)

func TestPublishState(t *testing.T) {
	zero := 0
	falseVal := false
	out := map[string]string{}
	publishState("room/fryer/", airfryer.State{Available: true, Status: "idle", RemainingSeconds: &zero, Fahrenheit: &falseVal}, func(k, v string, retain bool) {
		if !retain {
			t.Fatal("state must be retained")
		}
		out[k] = v
	})
	if out["room/fryer/remaining_seconds"] != "0" || out["room/fryer/fahrenheit"] != "false" || out["room/fryer/available"] != "online" {
		t.Fatal(out)
	}
	if v, ok := out["room/fryer/temperature"]; !ok || v != "" {
		t.Fatal("missing field must clear stale state")
	}
}
