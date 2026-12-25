package airfryer

import (
	"encoding/json"
	"testing"
)

func TestDetectAmbiguousPorts(t *testing.T) {
	for _, raw := range []string{
		`[{"portName":"Status","direction":"read"},{"portName":"venusaf_s","direction":"read"},{"portName":"Control","direction":"write"}]`,
		`[{"portName":"Status","direction":"read"},{"portName":"venusaf_c","direction":"write"}]`,
		`[{"portName":"Status","direction":"read"},{"portName":"Control","direction":"read"}]`,
	} {
		p := discoverFusionPorts(json.RawMessage(raw))
		if p.writable(p.family("HD9285", State{Status: "standby"}, nil)) {
			t.Fatal("ambiguous or read-only ports enabled writes")
		}
	}
}
