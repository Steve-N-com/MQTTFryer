package homeid

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProvisioning(t *testing.T) {
	var state, challenge string
	var mismatch bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case strings.HasSuffix(p, "sendCode"):
			fmt.Fprint(w, `{"errorCode":0,"vToken":"fixture-token"}`)
		case strings.HasSuffix(p, "email.login"):
			fmt.Fprint(w, `{"errorCode":0,"sessionInfo":{"cookieValue":"fixture-session"}}`)
		case strings.HasSuffix(p, "/authorize"):
			state = r.URL.Query().Get("state")
			challenge = r.URL.Query().Get("code_challenge")
			w.Header().Set("Location", "/login?context=fixture-context")
			w.WriteHeader(302)
		case strings.HasSuffix(p, "getIDs"):
			fmt.Fprint(w, `{"gmidTicket":"fixture-ticket"}`)
		case strings.HasSuffix(p, "/authorize/continue"):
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
			fmt.Fprint(w, `{"access_token":"fixture-access"}`)
		case p == "/.well-known/tenant/oneka":
			fmt.Fprint(w, `{"profileUrl":"/profile"}`)
		case p == "/api/profile":
			if r.Header.Get("Authorization") != "Bearer fixture-access" {
				t.Error("missing access token")
			}
			fmt.Fprint(w, `{"_embedded":{"userAppliances":{"_embedded":{"item":[{"name":"Fixture HD9285","clientId":"aWQ=","clientSecret":"c2VjcmV0"}]}}}}`)
		case strings.HasSuffix(p, "/user/self/device"):
			fmt.Fprint(w, `[{"ctn":"HD9280","localCredentials":"{\"client_id\":\"aWQ=\",\"client_secret\":\"c2VjcmV0\"}"},{"ctn":"AC1234"}]`)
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
		if _, e := c.backendLink("https://example.invalid/x"); e == nil {
			t.Fatal("accepted foreign credential destination")
		}
		c.Close()
		if c.token != "" || c.email != "" || c.vtoken != "" {
			t.Fatal("session not discarded")
		}
	}
}
