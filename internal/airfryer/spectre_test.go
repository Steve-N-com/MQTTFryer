package airfryer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/Steve-N-com/MQTTFryer/internal/config"
)

func fixtureConfig(t *testing.T, server *httptest.Server) config.Device {
	t.Helper()
	u, _ := url.Parse(server.URL)
	port, _ := strconv.Atoi(u.Port())
	d := config.Device{Host: u.Hostname(), Scheme: u.Scheme, Port: port, ClientID: base64.StdEncoding.EncodeToString([]byte("fixture-id")), ClientSecret: base64.StdEncoding.EncodeToString([]byte("fixture-secret")), EncryptionKey: "00112233445566778899aabbccddeeff"}
	if server.TLS != nil {
		digest := sha256.Sum256(server.Certificate().Raw)
		d.CertificateSHA256 = hex.EncodeToString(digest[:])
	}
	return d
}
func TestCondorChallenge(t *testing.T) {
	c, e := credentials("PhilipsCondor MTIzNDU2Nzg=", "aWQ=", "c2VjcmV0")
	wantHash := sha256.Sum256([]byte("12345678idsecret"))
	want := "PhilipsCondor " + base64.StdEncoding.EncodeToString(append([]byte("id"), wantHash[:]...))
	if e != nil || c != want {
		t.Fatal("incorrect challenge response")
	}
	if _, e = credentials("Basic MTIzNDU2Nzg=", "aWQ=", "c2VjcmV0"); e == nil {
		t.Fatal("accepted wrong scheme")
	}
}
func TestEncryptedReadAndStop(t *testing.T) {
	var logs bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(before)

	key, _ := parseKey("00112233445566778899aabbccddeeff")
	var writes int
	expected, _ := credentials("PhilipsCondor MTIzNDU2Nzg=", "Zml4dHVyZS1pZA==", "Zml4dHVyZS1zZWNyZXQ=")
	svr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/di/v1/products/1/airfryer" {
			t.Error("wrong endpoint")
			w.WriteHeader(404)
			return
		}
		if r.Header.Get("Authorization") != expected {
			w.Header().Set("WWW-Authenticate", "PhilipsCondor MTIzNDU2Nzg=")
			w.WriteHeader(401)
			return
		}
		if r.Method == "PUT" {
			writes++
			b, _ := io.ReadAll(r.Body)
			raw, e := crypt(b, key, false)
			if e != nil || string(raw) != `{"status":"standby"}` {
				t.Error("incorrect stop command")
			}
		}
		data, _ := crypt([]byte(`{"status":"cooking","temp":180,"time":1200,"cur_time":0,"temp_unit":false,"drawer_open":false}`), key, true)
		w.Write(data)
	}))
	defer svr.Close()
	d := fixtureConfig(t, svr)
	a, e := NewSpectre(d)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	state, e := a.Read(context.Background())
	if e != nil || state.RemainingSeconds == nil || *state.RemainingSeconds != 0 || state.Fahrenheit == nil || *state.Fahrenheit {
		t.Fatalf("invalid state %+v %v", state, e)
	}
	if e = a.Command(context.Background(), "stop", ""); e == nil {
		t.Fatal("commands must be disabled by default")
	}
	a.cfg.AllowCommands = true
	if e = a.Command(context.Background(), "start", ""); e == nil {
		t.Fatal("start must be disabled")
	}
	if e = a.Command(context.Background(), "stop", ""); e != nil {
		t.Fatal(e)
	}
	if writes != 1 {
		t.Fatalf("expected one write, got %d", writes)
	}
	if e = a.Command(context.Background(), "fixture-private-command", "fixture-private-payload"); e == nil {
		t.Fatal("unknown command accepted")
	}
	for _, secret := range []string{d.ClientID, d.ClientSecret, d.EncryptionKey, expected, "MTIzNDU2Nzg=", "fixture-private-command", "fixture-private-payload"} {
		if strings.Contains(logs.String(), secret) {
			t.Fatal("device secret leaked")
		}
	}
	for _, event := range []string{"device HTTP request", "device HTTP response", "status=401", "device authentication challenge received", "device state read", "device command rejected", "device command accepted"} {
		if !strings.Contains(logs.String(), event) {
			t.Errorf("missing event %q", event)
		}
	}

}
func TestTLSCertificatePin(t *testing.T) {
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"status":"idle"}`) }))
	defer s.Close()
	d := fixtureConfig(t, s)
	d.EncryptionKey = ""
	a, e := NewSpectre(d)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = a.Read(context.Background()); e != nil {
		t.Fatal(e)
	}
	a.Close()
	d.CertificateSHA256 = fmt.Sprintf("%064x", 0)
	a, _ = NewSpectre(d)
	defer a.Close()
	if _, e = a.Read(context.Background()); e == nil {
		t.Fatal("wrong pin accepted")
	}
}
func TestMalformedCiphertext(t *testing.T) {
	key, _ := parseKey("00112233445566778899aabbccddeeff")
	if _, e := crypt([]byte("not base64"), key, false); e == nil {
		t.Fatal("bad data accepted")
	}
}

func TestSettingCommands(t *testing.T) {
	var writes []string
	status := "idle"
	svr := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PUT" {
			b, _ := io.ReadAll(r.Body)
			writes = append(writes, string(b))
		}
		fmt.Fprintf(w, `{"status":%q,"temp_unit":false}`, status)
	}))
	defer svr.Close()
	d := fixtureConfig(t, svr)
	d.AllowCommands = true
	d.EncryptionKey = ""
	a, e := NewSpectre(d)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	for _, x := range []struct{ name, value string }{{"set_temperature", "180"}, {"set_duration_seconds", "600"}} {
		if e = a.Command(context.Background(), x.name, x.value); e != nil {
			t.Fatal(e)
		}
	}
	if len(writes) != 2 || writes[0] != `{"status":"setting","temp":180,"temp_unit":false}` || writes[1] != `{"status":"setting","temp_unit":false,"time":600}` {
		t.Fatalf("unexpected writes: %v", writes)
	}
	for _, x := range []struct{ name, value string }{{"set_temperature", "201"}, {"set_duration_seconds", "61"}, {"start", ""}, {"resume", ""}} {
		if e = a.Command(context.Background(), x.name, x.value); e == nil {
			t.Fatal("unsafe or malformed command accepted")
		}
	}
	status = "cooking"
	if a.Command(context.Background(), "set_temperature", "180") == nil {
		t.Fatal("settings changed during cooking")
	}
	if len(writes) != 2 {
		t.Fatal("unexpected write")
	}
}

func TestLocalWriteFailureIsUnconfirmed(t *testing.T) {
	svr := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		fmt.Fprint(w, `{"status":"idle","temp_unit":false}`)
	}))
	defer svr.Close()
	d := fixtureConfig(t, svr)
	d.AllowCommands = true
	d.EncryptionKey = ""
	a, err := NewSpectre(d)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := a.Command(context.Background(), "set_temperature", "180"); !errors.Is(err, ErrCommandUnconfirmed) {
		t.Fatalf("possibly applied PUT must not be replayed: %v", err)
	}
}

func TestLocalVenusDetectionAndCommands(t *testing.T) {
	status, temp, duration := "mainmenu", 180, 600
	var paths, writes []string
	svr := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		if !strings.HasSuffix(r.URL.Path, "/venusaf") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Method == http.MethodPut {
			body, _ := io.ReadAll(r.Body)
			writes = append(writes, string(body))
			var p map[string]any
			if json.Unmarshal(body, &p) != nil {
				t.Error("invalid write")
			}
			status = p["status"].(string)
			if v, ok := p["total_time"]; ok {
				duration = int(v.(float64))
			}
			if v, ok := p["temp"]; ok {
				temp = int(v.(float64))
			}
		}
		fmt.Fprintf(w, `{"status":%q,"temp":%d,"total_time":%d,"disp_time":300,"temp_unit":false,"drw_opn":false,"probe_rqrd":false}`, status, temp, duration)
	}))
	defer svr.Close()
	d := fixtureConfig(t, svr)
	d.AllowCommands = true
	d.EncryptionKey = ""
	a, err := NewSpectre(d)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	state, err := a.Read(context.Background())
	if err != nil || state.Protocol != "local/venus2" || len(paths) != 2 || !strings.HasSuffix(paths[0], "/airfryer") {
		t.Fatalf("detection %v %v %v", state, err, paths)
	}
	if err := a.Command(context.Background(), "set_duration_seconds", "480"); err != nil {
		t.Fatal(err)
	}
	if len(writes) != 1 || writes[0] != `{"probe_rqrd":false,"status":"precook","total_time":480}` {
		t.Fatalf("bad local write %v", writes)
	}
	if err := a.Command(context.Background(), "start", ""); err == nil {
		t.Fatal("local heating enabled")
	}
	status = "cooking"
	if err := a.Command(context.Background(), "stop", ""); err != nil {
		t.Fatal(err)
	}
	if len(writes) != 3 || writes[1] != `{"status":"pause"}` || writes[2] != `{"status":"mainmenu"}` {
		t.Fatalf("bad local stop %v", writes)
	}
}

func TestLocalDetectionDoesNotProbeAfterAuthenticationFailure(t *testing.T) {
	n := 0
	svr := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { n++; w.WriteHeader(http.StatusForbidden) }))
	defer svr.Close()
	d := fixtureConfig(t, svr)
	d.EncryptionKey = ""
	a, err := NewSpectre(d)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if _, err := a.Read(context.Background()); err == nil || n != 1 {
		t.Fatal("detection probed after authentication failure")
	}
}
