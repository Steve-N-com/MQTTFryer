package homeid

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"
)

// RelayTokens are private, in-memory OAuth material. Never log this struct.
type RelayTokens struct {
	Access  string `json:"access_token"`
	ID      string `json:"id_token"`
	Refresh string `json:"refresh_token"`
	Expires int    `json:"expires_in"`
}

// RefreshRelay exchanges a persisted refresh token for fresh OAuth material
// and keeps the previous refresh token when the vendor does not rotate it.
// The caller is responsible for persisting an actual rotation.
func (c *Client) RefreshRelay(ctx context.Context, refresh string) (RelayTokens, error) {
	var t RelayTokens
	if refresh == "" {
		return t, errors.New("HomeID setup required")
	}
	q := url.Values{"client_id": {clientID}, "grant_type": {"refresh_token"}, "refresh_token": {refresh}}
	b, _, err := c.request(ctx, "OIDC refresh", "POST", c.auth+"/oidc/op/v1.0/"+apiKey+"/token", "application/x-www-form-urlencoded", strings.NewReader(q.Encode()), false)
	if err != nil {
		return t, err
	}
	if json.Unmarshal(b, &t) != nil || t.Access == "" {
		return RelayTokens{}, errors.New("HomeID refresh refused; sign in again if it persists")
	}
	if t.Refresh == "" {
		t.Refresh = refresh
	}
	c.token = t.Access
	return t, nil
}

// Lifetime returns the advertised token lifetime capped at one hour,
// with a one-hour fallback when the vendor omits it.
func (t RelayTokens) Lifetime() time.Duration {
	n := t.Expires
	if n <= 0 || n > 3600 {
		n = 3600
	}
	return time.Duration(n) * time.Second
}

// RelayAuthorization obtains the cloud MQTT signature and account-scoped
// user identifier from the vendor. Never log the returned values.
func (c *Client) RelayAuthorization(ctx context.Context, t RelayTokens) (signature, user string, err error) {
	var sig struct {
		Signature string `json:"signature"`
	}
	b, _, e := c.request(ctx, "IoT MQTT signature", "GET", c.iot+"/user/self/signature", "", nil, true)
	if e != nil {
		return "", "", e
	}
	if json.Unmarshal(b, &sig) != nil || sig.Signature == "" {
		return "", "", errors.New("HomeID MQTT signature missing")
	}
	// Do not guess the account identifier from JWT or the appliance identifier.
	if t.ID == "" {
		return "", "", errors.New("HomeID refresh returned no ID token")
	}
	body, _ := json.Marshal(map[string]string{"idToken": t.ID})
	b, _, e = c.request(ctx, "IoT MQTT user ID", "POST", c.iot+"/user/self/get-id", "application/json", strings.NewReader(string(body)), true)
	if e != nil {
		return "", "", e
	}
	var u struct {
		User string `json:"userId"`
	}
	if json.Unmarshal(b, &u) != nil || u.User == "" {
		return "", "", errors.New("HomeID MQTT user ID missing")
	}
	return sig.Signature, u.User, nil
}
