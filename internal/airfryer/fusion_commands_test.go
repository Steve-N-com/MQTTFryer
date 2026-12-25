package airfryer

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Steve-N-com/MQTTFryer/internal/config"
	paho "github.com/eclipse/paho.mqtt.golang"
)

type fusionCommandFixture struct {
	paho.Client
	t                                                          *testing.T
	f                                                          *Fusion
	status                                                     string
	temp, duration                                             int
	drawer                                                     *bool
	writes                                                     []map[string]any
	ack                                                        int
	noAck, noChange, noPort, venus                             bool
	unknownStandbyUnit                                         bool
	unknownUnit                                                bool
	sleeping, shadowOff, rejectWake, missingWakeAck, noRestore bool
	shadowAfterNCP                                             bool
	silentNCP                                                  bool
	shadowToken                                                string
	wakeStatus                                                 string
	family                                                     family
	probe                                                      *bool
	wakes                                                      int
}

func (r *fusionCommandFixture) IsConnectionOpen() bool { return true }
func (r *fusionCommandFixture) Publish(topic string, qos byte, retain bool, payload interface{}) paho.Token {
	r.t.Helper()
	if qos != 1 || retain {
		r.t.Fatal("unsafe publish flags")
	}
	if topic == "$aws/things/fixture-thing/shadow/get" {
		var p struct {
			ClientToken string `json:"clientToken"`
		}
		if err := json.Unmarshal(payload.([]byte), &p); err != nil {
			r.t.Fatal(err)
		}
		r.shadowToken = p.ClientToken
		if (r.sleeping || r.shadowOff) && !r.shadowAfterNCP {
			r.reportShadowOff()
		}
		return doneToken{}
	}
	if topic == "$aws/things/fixture-thing/shadow/update" {
		var p struct {
			ClientToken string `json:"clientToken"`
			State       struct {
				Desired map[string]bool `json:"desired"`
			} `json:"state"`
		}
		if err := json.Unmarshal(payload.([]byte), &p); err != nil || p.ClientToken == "" || !reflect.DeepEqual(p.State.Desired, map[string]bool{"powerOn": true}) {
			r.t.Fatal("invalid wake payload")
		}
		r.wakes++
		r.f.messages <- relayMessage{"shadow_event", []byte(`{"clientToken":"unrelated"}`)}
		if !r.missingWakeAck {
			kind := "shadow_event"
			if r.rejectWake {
				kind = "shadow_update_rejected"
			}
			response := map[string]any{"clientToken": p.ClientToken}
			if r.rejectWake {
				response["code"] = 403
			}
			body, _ := json.Marshal(response)
			r.f.messages <- relayMessage{kind, body}
		}
		if !r.rejectWake && !r.noRestore {
			r.sleeping, r.shadowOff, r.noPort = false, false, false
			if r.wakeStatus != "" {
				r.status = r.wakeStatus
			}
		}
		return doneToken{}
	}
	if topic != "da_ctrl/fixture-thing/to_ncp" {
		r.t.Fatal("unexpected topic")
	}
	var p struct {
		CID, CN string
		Data    struct {
			Port       string         `json:"portName"`
			Properties map[string]any `json:"properties"`
		}
	}
	if err := json.Unmarshal(payload.([]byte), &p); err != nil {
		r.t.Fatal(err)
	}
	// The production clock enforces one-second gaps; the in-memory fixture
	// skips gaps to test validation and correlation without wall-clock delay.
	r.f.lastSend = time.Time{}
	reply := func(cid, cn, kind string, status int, data any) {
		b, _ := json.Marshal(map[string]any{"cid": cid, "cn": cn, "type": kind, "status": status, "data": data})
		r.f.messages <- relayMessage{"ncp", b}
	}
	statusPort, controlPort := "Status", "Control"
	if r.family == venus2 {
		statusPort, controlPort = "venusaf_s", "venusaf_c"
	}
	switch p.CN {
	case "getAllPorts":
		if r.sleeping {
			if r.silentNCP {
				return doneToken{}
			}
			reply(p.CID, p.CN, "response", 8, nil)
			if r.shadowAfterNCP {
				r.reportShadowOff()
			}
			return doneToken{}
		}
		ports := []map[string]string{{"portName": statusPort, "direction": "read"}}
		if !r.noPort {
			ports = append(ports, map[string]string{"portName": controlPort, "direction": "write"})
		}
		if r.venus || r.family == venus1 {
			ports = append(ports, map[string]string{"portName": "devcurst_s", "direction": "read"})
		}
		reply(p.CID, p.CN, "response", 0, ports)
	case "getPort":
		if p.Data.Port == "devcurst_s" {
			aux := map[string]any{}
			if r.drawer != nil {
				aux["drw_opn"] = *r.drawer
			}
			if r.probe != nil {
				aux["probe_rqrd"] = *r.probe
			}
			reply(p.CID, p.CN, "response", 0, map[string]any{"portName": p.Data.Port, "properties": aux})
			return doneToken{}
		}
		if p.Data.Port != statusPort {
			r.t.Fatal("unexpected status port")
		}
		props := map[string]any{"status": r.status, "temp": r.temp, "time": r.duration, "cur_time": 300, "temp_unit": false}
		if r.family.venus() {
			delete(props, "time")
			delete(props, "cur_time")
			props["total_time"] = r.duration
			props["disp_time"] = 300
			if r.probe != nil {
				props["probe_rqrd"] = *r.probe
			}
		}
		if r.unknownUnit || (r.unknownStandbyUnit && r.status == "standby") {
			delete(props, "temp_unit")
		}
		if r.drawer != nil {
			props["drw_opn"] = *r.drawer
		}
		reply(p.CID, p.CN, "response", 0, map[string]any{"portName": statusPort, "properties": props})
	case "setPort":
		if p.Data.Port != controlPort {
			r.t.Fatal("unexpected write port")
		}
		r.writes = append(r.writes, p.Data.Properties)
		// Unrelated response, same-CID event, wrong command and wrong port must not count.
		reply("other", p.CN, "response", 0, nil)
		reply(p.CID, p.CN, "event", 0, nil)
		reply(p.CID, "getPort", "response", 0, nil)
		reply(p.CID, p.CN, "response", 0, map[string]string{"portName": "Other"})
		if !r.noAck {
			reply(p.CID, p.CN, "response", r.ack, nil)
		}
		if r.ack == 0 && !r.noChange {
			r.status = p.Data.Properties["status"].(string)
			if v, ok := p.Data.Properties["temp"]; ok {
				r.temp = int(v.(float64))
			}
			if v, ok := p.Data.Properties["total_time"]; ok {
				r.duration = int(v.(float64))
			}
			if v, ok := p.Data.Properties["time"]; ok {
				r.duration = int(v.(float64))
			}
		}
	default:
		r.t.Fatal("unexpected NCP operation")
	}
	return doneToken{}
}

func (r *fusionCommandFixture) reportShadowOff() {
	body, _ := json.Marshal(map[string]any{"clientToken": r.shadowToken, "state": map[string]any{"reported": map[string]bool{"powerOn": false}}})
	r.f.messages <- relayMessage{"shadow", body}
}

func newCommandFixture(t *testing.T, status string) (*Fusion, *fusionCommandFixture) {
	t.Helper()
	closed := false
	f := &Fusion{cfg: config.Device{CloudThing: "fixture-thing", Model: "HD9285", AllowCommands: true, AllowStartCommands: true}, expiry: time.Now().Add(time.Hour), messages: make(chan relayMessage, 64)}
	r := &fusionCommandFixture{t: t, f: f, status: status, temp: 180, duration: 600, drawer: &closed}
	f.client = r
	return f, r
}

func TestFusionCommands(t *testing.T) {
	for _, tc := range []struct {
		name, value, before, after string
		props                      map[string]any
	}{
		{"pause", "", "cooking", "pause", map[string]any{"status": "pause"}},
		{"stop", "", "cooking", "standby", map[string]any{"status": "standby"}},
		{"set_temperature", "190", "idle", "setting", map[string]any{"status": "setting", "temp": float64(190), "temp_unit": false}},
		{"set_duration_seconds", "720", "setting", "setting", map[string]any{"status": "setting", "time": float64(720), "temp_unit": false}},
		{"start", "", "setting", "cooking", map[string]any{"status": "cooking"}},
		{"resume", "", "pause", "cooking", map[string]any{"status": "cooking"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, r := newCommandFixture(t, tc.before)
			if err := f.Command(context.Background(), tc.name, tc.value); err != nil {
				t.Fatal(err)
			}
			if len(r.writes) != 1 || !reflect.DeepEqual(r.writes[0], tc.props) || r.status != tc.after {
				t.Fatal("wrong write or status")
			}
		})
	}
}

func TestFusionCommandValidation(t *testing.T) {
	for _, tc := range []struct {
		name, value, status string
		change              func(*Fusion, *fusionCommandFixture)
	}{
		{"start", "", "setting", func(f *Fusion, _ *fusionCommandFixture) { f.cfg.AllowStartCommands = false }},
		{"pause", "", "cooking", func(f *Fusion, _ *fusionCommandFixture) { f.cfg.AllowCommands = false }},
		{"start", "", "idle", nil},
		{"start", "unexpected", "setting", nil},
		{"start", "", "setting", func(_ *Fusion, r *fusionCommandFixture) { r.drawer = nil }},
		{"start", "", "setting", func(_ *Fusion, r *fusionCommandFixture) { *r.drawer = true }},
		{"start", "", "setting", func(_ *Fusion, r *fusionCommandFixture) { r.temp = 201 }},
		{"resume", "", "pause", func(_ *Fusion, r *fusionCommandFixture) { r.duration = 60 }},
		{"set_temperature", "201", "idle", nil},
		{"set_duration_seconds", "61", "idle", nil},
		{"set_temperature", "180", "cooking", nil},
		{"pause", "", "idle", nil},
		{"stop", "", "standby", nil},
		{"start", "", "setting", func(_ *Fusion, r *fusionCommandFixture) { r.noPort = true }},
		{"start", "", "setting", func(_ *Fusion, r *fusionCommandFixture) { r.venus = true }},
		{"start", "", "setting", func(f *Fusion, _ *fusionCommandFixture) { f.cfg.Model = "AC1234" }},
		{"unknown", "credential-fixture", "setting", nil},
	} {
		t.Run(tc.name+tc.status, func(t *testing.T) {
			f, r := newCommandFixture(t, tc.status)
			if tc.change != nil {
				tc.change(f, r)
			}
			if err := f.Command(context.Background(), tc.name, tc.value); err == nil || len(r.writes) != 0 {
				t.Fatal("invalid command wrote to device")
			}
		})
	}
}

func TestFusionCommandAcknowledgement(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		ack                        int
		noAck, noChange, uncertain bool
	}{
		{"busy", 1, false, false, false},
		{"missing ack", 0, true, false, true},
		{"ack without state change", 0, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, r := newCommandFixture(t, "setting")
			r.ack, r.noAck, r.noChange = tc.ack, tc.noAck, tc.noChange
			ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
			defer cancel()
			err := f.Command(ctx, "start", "")
			if err == nil || errors.Is(err, ErrCommandUnconfirmed) != tc.uncertain || len(r.writes) != 1 {
				t.Fatalf("incorrect outcome %v, writes %d", err, len(r.writes))
			}
		})
	}
}

func TestFusionStandbySettings(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		want        map[string]any
	}{
		{"set_duration_seconds", "720", map[string]any{"status": "setting", "time": float64(720), "temp_unit": false}},
		{"set_temperature", "190", map[string]any{"status": "setting", "temp": float64(190), "temp_unit": false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, r := newCommandFixture(t, "standby")
			f.cfg.AllowStartCommands = false // wake does not require remote heating opt-in
			r.unknownStandbyUnit = true
			if err := f.Command(context.Background(), tc.name, tc.value); err != nil {
				t.Fatal(err)
			}
			if r.wakes != 1 || len(r.writes) != 2 || !reflect.DeepEqual(r.writes[0], map[string]any{"status": "idle"}) || !reflect.DeepEqual(r.writes[1], tc.want) || r.status != "setting" {
				t.Fatalf("incorrect wake/settings sequence: %v", r.writes)
			}
		})
	}
}

func TestFusionStandbyWakeFailure(t *testing.T) {
	for _, tc := range []struct {
		name      string
		change    func(*Fusion, *fusionCommandFixture)
		writes    int
		uncertain bool
	}{
		{"rejected", func(_ *Fusion, r *fusionCommandFixture) { r.ack = 1 }, 1, false},
		{"missing ack", func(_ *Fusion, r *fusionCommandFixture) { r.noAck = true }, 1, true},
		{"no idle state", func(_ *Fusion, r *fusionCommandFixture) { r.noChange = true }, 1, true},
		{"no control port and wake rejected", func(_ *Fusion, r *fusionCommandFixture) { r.noPort = true; r.rejectWake = true }, 0, false},
		{"unknown unit after wake", func(_ *Fusion, r *fusionCommandFixture) { r.unknownUnit = true }, 1, false},
		{"disabled", func(f *Fusion, _ *fusionCommandFixture) { f.cfg.AllowCommands = false }, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, r := newCommandFixture(t, "standby")
			tc.change(f, r)
			ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
			defer cancel()
			err := f.Command(ctx, "set_duration_seconds", "720")
			if err == nil || errors.Is(err, ErrCommandUnconfirmed) != tc.uncertain || len(r.writes) != tc.writes {
				t.Fatalf("incorrect outcome %v; writes %v", err, r.writes)
			}
			if len(r.writes) > 0 && !reflect.DeepEqual(r.writes[0], map[string]any{"status": "idle"}) {
				t.Fatal("unexpected write")
			}
		})
	}
}

func TestFusionStandbyInvalidCommandsDoNotWake(t *testing.T) {
	for _, tc := range []struct{ name, value string }{
		{"set_duration_seconds", "61"}, {"set_duration_seconds", "abc"}, {"set_temperature", "201"},
		{"start", ""}, {"resume", ""}, {"pause", ""}, {"stop", ""},
	} {
		t.Run(tc.name+tc.value, func(t *testing.T) {
			f, r := newCommandFixture(t, "standby")
			if err := f.Command(context.Background(), tc.name, tc.value); err == nil || r.wakes != 0 || len(r.writes) != 0 {
				t.Fatal("invalid command woke appliance")
			}
		})
	}
}

func TestFusionSleepingSettings(t *testing.T) {
	for _, tc := range []struct {
		name, wakeStatus                        string
		sleeping, noPort, shadowOff, lateShadow bool
		wantWrites                              int
	}{
		{"parked NCP", "idle", true, false, false, false, 1},
		{"late shadow reply", "idle", true, false, false, true, 1},
		{"missing control", "standby", false, true, false, false, 2},
		{"shadow off despite ports", "idle", false, false, true, false, 1},
		{"standby with advertised ports", "idle", false, false, false, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, r := newCommandFixture(t, "standby")
			f.cfg.AllowStartCommands = false
			r.sleeping, r.noPort, r.shadowOff, r.shadowAfterNCP = tc.sleeping, tc.noPort, tc.shadowOff, tc.lateShadow
			r.wakeStatus = tc.wakeStatus
			if err := f.Command(context.Background(), "set_duration_seconds", "720"); err != nil {
				t.Fatal(err)
			}
			if r.wakes != 1 || len(r.writes) != tc.wantWrites || r.duration != 720 || r.status != "setting" {
				t.Fatalf("unexpected wake sequence: %d %v", r.wakes, r.writes)
			}
			for _, p := range r.writes {
				if p["status"] == "cooking" {
					t.Fatal("wake started heating")
				}
			}
		})
	}
}

func TestFusionSleepingWakeFails(t *testing.T) {
	for _, tc := range []struct {
		name      string
		change    func(*fusionCommandFixture)
		uncertain bool
	}{
		{"rejected", func(r *fusionCommandFixture) { r.rejectWake = true }, false},
		{"missing correlated ack", func(r *fusionCommandFixture) { r.missingWakeAck = true }, true},
		{"ports not restored", func(r *fusionCommandFixture) { r.noRestore = true }, true},
		{"unexpected active state", func(r *fusionCommandFixture) { r.wakeStatus = "cooking" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, r := newCommandFixture(t, "standby")
			r.sleeping = true
			tc.change(r)
			ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
			defer cancel()
			err := f.Command(ctx, "set_duration_seconds", "720")
			if err == nil || errors.Is(err, ErrCommandUnconfirmed) != tc.uncertain || r.wakes != 1 || len(r.writes) != 0 {
				t.Fatalf("unexpected result: %v, wakes %d, writes %v", err, r.wakes, r.writes)
			}
		})
	}
}

func TestFusionSleepingNoUnrequestedWake(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		disabled    bool
	}{
		{"set_duration_seconds", "61", false},
		{"set_temperature", "393", false},
		{"start", "", false},
		{"resume", "", false},
		{"stop", "", false},
		{"pause", "", false},
		{"set_duration_seconds", "720", true},
	} {
		t.Run(tc.name+tc.value, func(t *testing.T) {
			f, r := newCommandFixture(t, "standby")
			r.sleeping = true
			f.cfg.AllowCommands = !tc.disabled
			if err := f.Command(context.Background(), tc.name, tc.value); err == nil || r.wakes != 0 || len(r.writes) != 0 {
				t.Fatal("unexpected wake or write")
			}
		})
	}
}

func TestFusionSleepingPollNeverWakes(t *testing.T) {
	f, r := newCommandFixture(t, "standby")
	r.sleeping = true
	s, err := f.Read(context.Background())
	if err != nil || !s.Available || s.Status != "standby" || f.lastNCPRead || r.wakes != 0 || len(r.writes) != 0 {
		t.Fatal("poll must be read only")
	}
}

func TestFusionIncompatiblePortsNeverWake(t *testing.T) {
	f, r := newCommandFixture(t, "standby")
	r.venus = true
	if err := f.Command(context.Background(), "set_duration_seconds", "720"); err == nil || r.wakes != 0 || len(r.writes) != 0 {
		t.Fatal("unsupported appliance woke")
	}
}

func TestFusionSleepingSilentNCP(t *testing.T) {
	f, r := newCommandFixture(t, "standby")
	r.sleeping, r.silentNCP = true, true
	r.wakeStatus = "idle"
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := f.Command(ctx, "set_temperature", "190"); err != nil {
		t.Fatal(err)
	}
	if r.wakes != 1 || len(r.writes) != 1 || r.temp != 190 || r.status != "setting" {
		t.Fatal("sleep wake did not restore operations")
	}
}

func TestFusionDetectedVenus(t *testing.T) {
	for _, profile := range []family{venus1, venus2} {
		t.Run(string(profile), func(t *testing.T) {
			f, r := newCommandFixture(t, "standby")
			f.cfg.Model = "" // observed ports and fields, not model whitelist
			r.family = profile
			noProbe := false
			r.probe = &noProbe
			r.wakeStatus = "mainmenu"
			if err := f.Command(context.Background(), "set_duration_seconds", "480"); err != nil {
				t.Fatal(err)
			}
			want := map[string]any{"status": "precook", "total_time": float64(480), "probe_rqrd": false}
			if r.wakes != 1 || len(r.writes) != 1 || !reflect.DeepEqual(r.writes[0], want) {
				t.Fatalf("bad Venus settings: %v", r.writes)
			}
			if err := f.Command(context.Background(), "set_temperature", "190"); err != nil {
				t.Fatal(err)
			}
			if err := f.Command(context.Background(), "start", ""); err != nil {
				t.Fatal(err)
			}
			if err := f.Command(context.Background(), "stop", ""); err != nil {
				t.Fatal(err)
			}
			if r.status != "mainmenu" || len(r.writes) != 5 || r.writes[3]["status"] != "pause" || r.writes[4]["status"] != "mainmenu" {
				t.Fatalf("bad Venus sequence %v", r.writes)
			}
			state, err := f.Read(context.Background())
			if err != nil || state.Protocol != "fusion/"+string(profile) || len(state.Capabilities) != 7 {
				t.Fatalf("bad capabilities: %+v %v", state, err)
			}
		})
	}
}

func TestFusionAutoDetectSpectre(t *testing.T) {
	f, r := newCommandFixture(t, "idle")
	f.cfg.Model = ""
	if err := f.Command(context.Background(), "set_temperature", "190"); err != nil || len(r.writes) != 1 {
		t.Fatalf("automatic SPECTRE detection failed: %v", err)
	}
}
func TestVenusHeatingRequiresProbeAndDrawer(t *testing.T) {
	for _, probe := range []*bool{nil, func() *bool { v := true; return &v }()} {
		f, r := newCommandFixture(t, "precook")
		f.cfg.Model = "HD9880"
		r.family = venus2
		r.probe = probe
		if err := f.Command(context.Background(), "start", ""); err == nil || len(r.writes) != 0 {
			t.Fatal("unsafe Venus heating")
		}
	}
}
