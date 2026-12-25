// SPDX-License-Identifier: GPL-3.0-only
// Protocol mappings adapted from Philips HomeID for Home Assistant
// (BSD-2-Clause; see THIRD_PARTY_NOTICES.md).

package airfryer

import (
	"encoding/json"
	"strings"

	"github.com/Steve-N-com/MQTTFryer/internal/config"
)

// family identifies a recognized appliance protocol, independently of
// whether the transport is local HTTP or the FUSION relay.
type family string

const (
	unknown family = ""
	spectre family = "spectre"
	venus1  family = "venus1"
	venus2  family = "venus2"
)

func (p family) venus() bool { return p == venus1 || p == venus2 }
func (p family) idle() string {
	if p.venus() {
		return "mainmenu"
	}
	return "idle"
}
func (p family) setting() string {
	if p.venus() {
		return "precook"
	}
	return "setting"
}

// modelFamily provides a conservative model-code hint; detected port and
// telemetry evidence must still agree before commands are enabled.
func modelFamily(model string) family {
	model = strings.ToUpper(strings.TrimSpace(model))
	switch {
	case strings.HasPrefix(model, "HD920"), strings.HasPrefix(model, "HD925"), strings.HasPrefix(model, "HD928"):
		return spectre
	case strings.HasPrefix(model, "HD987"):
		return venus1
	case strings.HasPrefix(model, "HD988"):
		return venus2
	default:
		return unknown
	}
}

// A model hint may disambiguate shared Status/Control ports, but it never
// overrides conflicting observed ports or telemetry.
type fusionPorts struct {
	status, control, auxiliary string
	ambiguous                  bool
}

// discoverFusionPorts extracts recognized read/write endpoints and records
// conflicting advertisements as ambiguous rather than guessing.
func discoverFusionPorts(data json.RawMessage) fusionPorts {
	var entries []struct {
		Name      string `json:"portName"`
		Direction string `json:"direction"`
	}
	if json.Unmarshal(data, &entries) != nil {
		return fusionPorts{ambiguous: true}
	}
	var p fusionPorts
	for _, e := range entries {
		switch {
		case e.Direction == "read" && (e.Name == "Status" || e.Name == "venusaf_s"):
			if p.status != "" && p.status != e.Name {
				p.ambiguous = true
			}
			p.status = e.Name
		case e.Direction == "write" && (e.Name == "Control" || e.Name == "venusaf_c"):
			if p.control != "" && p.control != e.Name {
				p.ambiguous = true
			}
			p.control = e.Name
		case e.Direction == "read" && e.Name == "devcurst_s":
			p.auxiliary = e.Name
		}
	}
	if (p.status == "Status" && p.control == "venusaf_c") || (p.status == "venusaf_s" && p.control == "Control") {
		p.ambiguous = true
	}
	return p
}

// family classifies a FUSION appliance from advertised ports, typed state
// and model evidence. Conflicting or insufficient evidence returns unknown.
func (p fusionPorts) family(model string, s State, raw json.RawMessage) family {
	if p.ambiguous {
		return unknown
	}
	hint := modelFamily(model)
	// Multicooker/other appliance architectures are not interchangeable.
	m := strings.ToUpper(strings.TrimSpace(model))
	if strings.HasPrefix(m, "NX") || strings.HasPrefix(m, "AC") || strings.HasPrefix(m, "EP") {
		return unknown
	}
	if p.status == "venusaf_s" {
		if (hint != unknown && hint != venus2) || s.Status == "idle" || s.Status == "setting" {
			return unknown
		}
		return venus2
	}
	if p.status != "Status" {
		return unknown
	}
	var data struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	_ = json.Unmarshal(raw, &data)
	_, total := data.Properties["total_time"]
	_, disp := data.Properties["disp_time"]
	_, method := data.Properties["method"]
	venusEvidence := p.auxiliary != "" || total || disp || method || s.Status == "mainmenu" || s.Status == "precook" || s.Status == "parasetting"
	spectreEvidence := s.Status == "idle" || s.Status == "setting"
	if venusEvidence {
		if hint == spectre || hint == venus2 || spectreEvidence || (hint == unknown && (s.Temperature == nil || s.DurationSeconds == nil)) {
			return unknown
		}
		return venus1
	}
	if hint == venus1 {
		if spectreEvidence {
			return unknown
		}
		return venus1
	}
	if hint == venus2 {
		return unknown
	}
	// A generic Status port is also used by other appliances. Require
	// an airfryer signature unless the known model gives us context.
	if (hint == spectre && (s.Status == "standby" || s.Temperature != nil || s.DurationSeconds != nil)) || (s.Temperature != nil && s.DurationSeconds != nil && s.Fahrenheit != nil) {
		return spectre
	}
	return unknown
}

// writable reports whether the detected family has its expected control port.
func (p fusionPorts) writable(f family) bool {
	if p.ambiguous {
		return false
	}
	switch f {
	case spectre, venus1:
		return p.status == "Status" && p.control == "Control"
	case venus2:
		return p.status == "venusaf_s" && p.control == "venusaf_c"
	default:
		return false
	}
}

// capabilities combines detected protocol, available telemetry and operator
// opt-in. The result advertises possible commands, not permission to bypass
// fresh state validation at execution time.
func capabilities(d config.Device, p family, writable bool, s State, cloud bool) []string {
	c := []string{"refresh"}
	if !d.AllowCommands || p == unknown || !writable {
		return c
	}
	c = append(c, "pause", "stop")
	if s.Fahrenheit != nil && (!p.venus() || s.ProbeRequired == nil || !*s.ProbeRequired) {
		c = append(c, "set_temperature", "set_duration_seconds")
	}
	if cloud && d.AllowStartCommands && s.DrawerOpen != nil && s.Fahrenheit != nil && s.Temperature != nil && s.DurationSeconds != nil && (!p.venus() || (s.ProbeRequired != nil && !*s.ProbeRequired)) {
		c = append(c, "start", "resume")
	}
	return c
}

// annotateState attaches transport/family and command capability metadata
// to a normalized, validated state.
func annotateState(s State, d config.Device, p family, writable, cloud bool) State {
	transport := "local"
	if cloud {
		transport = "fusion"
	}
	s.Protocol = transport + "/unknown"
	if p != unknown {
		s.Protocol = transport + "/" + string(p)
	}
	s.Capabilities = capabilities(d, p, writable, s, cloud)
	return s
}
