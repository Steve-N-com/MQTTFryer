package homeid

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProvisioning(t *testing.T) {
	var logs bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}})))
	defer slog.SetDefault(before)

	var state, challenge string
	var mismatch bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case strings.HasSuffix(p, "sendCode"):
			fmt.Fprint(w, `{"errorCode":0,"vToken":"fixture-token"}`)
		case strings.HasSuffix(p, "email.login"):
			if err := r.ParseForm(); err != nil || r.Form.Get("vToken") != "fixture-token" || r.Form.Get("code") != "123456" {
				t.Error("incorrect OTP verification form")
			}
			// Simulate the API's environment-specific response formats.
			if r.Form.Get("targetEnv") == "browser" {
				fmt.Fprint(w, `{"errorCode":0,"sessionInfo":{"cookieValue":"fixture-session"}}`)
			} else {
				fmt.Fprint(w, `{"errorCode":0,"sessionInfo":{"sessionToken":"fixture-mobile","sessionSecret":"fixture-secret"}}`)
			}
		case strings.HasSuffix(p, "/authorize"):
			state = r.URL.Query().Get("state")
			challenge = r.URL.Query().Get("code_challenge")
			w.Header().Set("Location", "/login?context=fixture-context")
			w.WriteHeader(302)
		case strings.HasSuffix(p, "getIDs"):
			fmt.Fprint(w, `{"gmidTicket":"fixture-ticket"}`)
		case strings.HasSuffix(p, "/authorize/continue"):
			if q := r.URL.Query(); q.Get("login_token") != "fixture-session" || q.Get("gmidTicket") != "fixture-ticket" || q.Get("context") != "fixture-context" {
				t.Error("incorrect browser session or authorization context")
			}
			if mismatch {
				state = "wrong"
			}
			w.Header().Set("Location", redirectURI+"?code=fixture-code&state="+state)
			w.WriteHeader(302)
		case strings.HasSuffix(p, "/token"):
			r.ParseForm()
			h := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			if base64.RawURLEncoding.EncodeToString(h[:]) != challenge {
				t.Error("wrong PKCE verifier")
			}
			fmt.Fprint(w, `{"access_token":"fixture-access","refresh_token":"fixture-refresh"}`)
		case p == "/.well-known/tenant/oneka":
			fmt.Fprint(w, `{"profileUrl":"/profile"}`)
		case p == "/api/profile":
			if r.Header.Get("Authorization") != "Bearer fixture-access" {
				t.Error("missing access token")
			}
			fmt.Fprint(w, `{"_embedded":{"userAppliances":{"_embedded":{"item":[{"name":"Fixture HD9285","externalDeviceId":"fixture-device","clientId":"aWQ=","clientSecret":"c2VjcmV0"}]}}}}`)
		case strings.HasSuffix(p, "/user/self/device"):
			fmt.Fprint(w, `[{"ctn":"HD9285","id":"fixture-device","thingName":"fixture-thing","localCredentials":"{\"client_id\":\"aWQ=\",\"client_secret\":\"c2VjcmV0\"}"},{"ctn":"AC1234"}]`)
		default:
			t.Errorf("unexpected path %s", p)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	for _, m := range []bool{false, true} {
		mismatch = m
		c := New()
		c.auth, c.backend, c.iot = srv.URL, srv.URL, srv.URL
		if e := c.Start(context.Background(), "fixture@example.invalid"); e != nil {
			t.Fatal(e)
		}
		list, e := c.Finish(context.Background(), "123456")
		if mismatch {
			if e == nil {
				t.Fatal("accepted incorrect state")
			}
		} else if e != nil || len(list) != 2 || list[0].Credentials().ID != "aWQ=" || list[1].Credentials().Secret != "c2VjcmV0" {
			t.Fatalf("unexpected result: length %d error %v", len(list), e)
		}
		if !mismatch {
			thing, refresh, e := c.CloudProvision(list[0])
			if e != nil || thing != "fixture-thing" || refresh != "fixture-refresh" {
				t.Fatal("cloud identity was not resolved")
			}
		}
		if _, e := c.backendLink("https://example.invalid/x"); e == nil {
			t.Fatal("accepted foreign credential destination")
		}
		c.Close()
		if c.token != "" || c.email != "" || c.vtoken != "" || c.refresh != "" {
			t.Fatal("session not discarded")
		}
	}
	for _, secret := range []string{"fixture@example.invalid", "123456", "fixture-token", "fixture-session", "fixture-ticket", "fixture-context", "fixture-code", "fixture-access", "fixture-refresh", "fixture-thing", "fixture-device", "aWQ=", "c2VjcmV0", "login_token="} {
		if strings.Contains(logs.String(), secret) {
			t.Fatal("HomeID credential leaked")
		}
	}
	for _, event := range []string{"HomeID verification code requested", "HomeID code verified", "OIDC continue", "HomeID OAuth authorization completed", "HomeID setup verified", "HomeID setup failed"} {
		if !strings.Contains(logs.String(), event) {
			t.Errorf("missing event %q", event)
		}
	}
}

func TestMigrationCredentialLookup(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/user/self/device-migration" || r.URL.Query().Get("ctn") != "HD9285" || r.Header.Get("Authorization") != "Bearer fixture-token" {
			t.Error("wrong migration request")
		}
		var body struct {
			IDs []string `json:"deviceIds"`
			App string   `json:"sourceAppId"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.IDs) != 1 || body.IDs[0] != "fixture-id" || body.App != "com.philips.ka.oneka.app" {
			t.Error("wrong request selection")
		}
		fmt.Fprint(w, `[{"id":"other","localCredentials":{"client_id":"d3Jvbmc=","client_secret":"d3Jvbmc="}},{"id":"fixture-id","localCredentials":{"client_id":"aWQ=","client_secret":"c2VjcmV0"}}]`)
	}))
	defer srv.Close()
	c := New()
	defer c.Close()
	c.iot = srv.URL
	c.token = "fixture-token"
	a := Appliance{ID: "fixture-id", Model: "HD9285", IoT: true}
	result, e := c.MigrationCredentials(context.Background(), a)
	if e != nil || result.ID != "aWQ=" {
		t.Fatalf("invalid result %v", e)
	}
	a.IoT = false
	if _, e = c.MigrationCredentials(context.Background(), a); e == nil {
		t.Fatal("accepted non-IoT appliance")
	}
}

func TestOTPVerificationDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name, reply, want string
	}{
		{"registration pending", `{"errorCode":206001,"errorMessage":"fixture-private-value"}`, "error 206001"},
		{"verification pending", `{"errorCode":206002,"errorMessage":"fixture-private-value"}`, "error 206002"},
		{"unknown rejection", `{"errorCode":403123,"errorMessage":"fixture-private-value"}`, "error 403123"},
		{"success without session", `{"errorCode":0,"errorMessage":"fixture-private-value"}`, "sessionInfo present: false; mobile session token present: false"},
		{"mobile session", `{"errorCode":0,"sessionInfo":{"sessionToken":"fixture-private-value","sessionSecret":"fixture-private-value"}}`, "sessionInfo present: true; mobile session token present: true"},
		{"top-level mobile token", `{"errorCode":0,"sessionToken":"fixture-private-value"}`, "sessionInfo present: false; mobile session token present: true"},
		{"empty browser session", `{"errorCode":0,"sessionInfo":{"cookieValue":""}}`, "sessionInfo present: true; mobile session token present: false"},
		{"missing status", `{"errorMessage":"fixture-private-value"}`, "did not include an error code"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/accounts.auth.otp.email.login" {
					t.Error("failed OTP must not continue to authorization")
					w.WriteHeader(404)
					return
				}
				fmt.Fprint(w, tc.reply)
			}))
			defer srv.Close()
			c := New()
			defer c.Close()
			c.auth, c.email, c.vtoken = srv.URL, "fixture@example.invalid", "fixture-token"
			_, err := c.Finish(context.Background(), "012345")
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "fixture-private-value") {
				t.Fatalf("unexpected verification diagnostic: %v", err)
			}
		})
	}
}

func TestRelayAuthorizationAndRefresh(t *testing.T) {
	var gotRefresh, gotSignature, gotID bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/token"):
			r.ParseForm()
			gotRefresh = r.Form.Get("refresh_token") == "fixture-refresh" && r.Form.Get("grant_type") == "refresh_token" && r.Form.Get("client_id") == clientID
			fmt.Fprint(w, `{"access_token":"fixture-access","id_token":"fixture-id-token","refresh_token":"fixture-rotated","expires_in":3600}`)
		case strings.HasSuffix(r.URL.Path, "/signature"):
			gotSignature = r.Header.Get("Authorization") == "Bearer fixture-access"
			fmt.Fprint(w, `{"signature":"fixture-signature"}`)
		case strings.HasSuffix(r.URL.Path, "/get-id"):
			var p map[string]string
			json.NewDecoder(r.Body).Decode(&p)
			gotID = p["idToken"] == "fixture-id-token" && r.Header.Get("Authorization") == "Bearer fixture-access"
			fmt.Fprint(w, `{"userId":"fixture-user"}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	c := New()
	defer c.Close()
	c.auth, c.iot = srv.URL, srv.URL
	tok, e := c.RefreshRelay(context.Background(), "fixture-refresh")
	if e != nil || tok.Refresh != "fixture-rotated" {
		t.Fatal("refresh failed")
	}
	sig, user, e := c.RelayAuthorization(context.Background(), tok)
	if e != nil || sig != "fixture-signature" || user != "fixture-user" || !gotRefresh || !gotSignature || !gotID {
		t.Fatal("relay authorization failed")
	}
}

func TestExpandedAirfryerCandidates(t *testing.T) {
	for _, model := range []string{"HD9200", "HD9255", "HD928X", "HD9875/90", "HD9880", "NA350", "HD9650"} {
		a := Appliance{Model: model}
		if !a.Supported() || a.DetectedModel() == "" {
			t.Fatalf("missing model %s", model)
		}
	}
	for _, model := range []string{"AC1234", "HD92850", "NX0950"} {
		a := Appliance{Model: model}
		if a.Supported() {
			t.Fatalf("non-Airfryer accepted %s", model)
		}
	}
	a := Appliance{Name: "Fixture HD9285"}
	if !a.Supported() || a.DetectedModel() != "" {
		t.Fatal("friendly name must not be stored as model")
	}
}
