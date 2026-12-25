// Package homeid implements experimental credential provisioning and cloud
// relay authorization for compatible Philips appliances.
// Public OAuth client parameters and protocol adapted from Philips HomeID for
// Home Assistant; see THIRD_PARTY_NOTICES.md.
package homeid

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const apiKey = "4_JGZWlP8eQHpEqkvQElolbA" // public mobile application identifier
const clientID = "-u6aTznrxp9_9e_0a57CpvEG"
const redirectURI = "com.philips.ka.oneka.app.prod://oauthredirect"
const scope = "openid profile email offline_access DI.Account.read DI.AccountProfile.read DI.AccountGeneralConsent.read DI.GeneralConsent.read subscriptions consent profile_extended DI.AccountSubscription.read"

var modelPattern = regexp.MustCompile(`(?i)\b(?:HD9[0-9]{2}[0-9X]|NA[0-9]{3})\b`)

// Client owns one HomeID session, its HTTP cookie jar and private tokens.
// Use a separate instance per provisioning session or cloud adapter.
// Calls are serialized by the owning session or device worker.
type Client struct {
	http                          *http.Client
	auth, backend, iot            string
	email, vtoken, token, refresh string
}

// Credentials contains private local appliance authentication material.
type Credentials struct {
	ID     string `json:"client_id"`
	Secret string `json:"client_secret"`
	Key    string `json:"encryption_key"`
}

// Appliance describes a HomeID registry entry including private identifiers
// and possible credentials. Only a deliberately selected, sanitized
// projection should be returned to the administration interface.
type Appliance struct {
	ID           string          `json:"id"`
	UUID         string          `json:"uuid"`
	Thing        string          `json:"thingName"`
	ExternalID   string          `json:"externalDeviceId"`
	MAC          string          `json:"macAddress"`
	Model        string          `json:"ctn"`
	Name         string          `json:"name"`
	FriendlyName string          `json:"friendlyName"`
	ModelName    string          `json:"model"`
	Firmware     string          `json:"firmwareVersion"`
	ClientID     string          `json:"clientId"`
	ClientSecret string          `json:"clientSecret"`
	Local        json.RawMessage `json:"localCredentials"`
	IoT          bool            `json:"-"`
}

// Credentials extracts available local client credentials, preferring the
// complete nested credential object when present.
func (a Appliance) Credentials() Credentials {
	c := Credentials{ID: a.ClientID, Secret: a.ClientSecret}
	if len(a.Local) > 0 {
		raw := a.Local
		if raw[0] == '"' {
			var s string
			if json.Unmarshal(raw, &s) == nil {
				raw = []byte(s)
			}
		}
		var parsed Credentials
		if json.Unmarshal(raw, &parsed) == nil && parsed.ID != "" && parsed.Secret != "" {
			c = parsed
		}
	}
	return c
}

// DetectedModel returns a recognized model code from model metadata, or
// an empty string. It excludes user-assigned appliance labels.
func (a Appliance) DetectedModel() string {
	return strings.ToUpper(modelPattern.FindString(strings.ReplaceAll(a.Model+" "+a.ModelName, "_", " ")))
}

// Supported reports whether a recognized Airfryer model pattern appears in
// the registry entry. This is a setup hint, not proof of device capabilities.
func (a Appliance) Supported() bool {
	return modelPattern.MatchString(strings.ReplaceAll(a.Model+" "+a.ModelName+" "+a.Name+" "+a.FriendlyName, "_", " "))
}

// New constructs an isolated HomeID HTTP session with bounded requests
// and explicit redirect handling.
func New() *Client {
	jar, _ := cookiejar.New(nil)
	return &Client{http: &http.Client{Timeout: 12 * time.Second, Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, auth: "https://cdc.accounts.home.id", backend: "https://www.backend.vbs.versuni.com", iot: "https://prod.eu-da.iot.versuni.com/api/da"}
}

// Nonce returns a cryptographically random, URL-safe session identifier.
// It panics if secure system randomness is unavailable.
func Nonce() string {
	b := make([]byte, 32)
	if _, e := rand.Read(b); e != nil {
		panic("secure randomness unavailable")
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// request performs a bounded vendor HTTP operation. Logs contain fixed
// operation names and status codes, not URLs, headers or response bodies.
func (c *Client) request(ctx context.Context, operation, method, endpoint, contentType string, body io.Reader, bearer bool) (data []byte, location string, err error) {
	// operation is a fixed caller-supplied label, never a URL (which may
	// contain credentials, account identifiers or OAuth query parameters).
	logger := slog.With("operation", operation, "method", method)
	started := time.Now()
	logger.Info("HomeID request")
	defer func() {
		if err != nil {
			logger.Warn("HomeID request failed", "reason", err.Error(), "duration_ms", time.Since(started).Milliseconds())
		}
	}()

	req, e := http.NewRequestWithContext(ctx, method, endpoint, body)
	if e != nil {
		return nil, "", errors.New("invalid HomeID request")
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Accept", "application/json")
	if bearer {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if strings.HasPrefix(endpoint, c.backend+"/") {
		req.Header.Set("Accept", "application/vnd.oneka.v2.0+json")
		req.Header.Set("Accept-Language", "en-GB")
		req.Header.Set("User-Agent", "HomeID/8.16.0 (com.philips.ka.oneka.app; build:8160001; Android 14)")
		req.Header.Set("X-USER-AGENT", "Android 14;8.16.0")
	}
	resp, e := c.http.Do(req)
	if e != nil {
		return nil, "", errors.New("HomeID request failed")
	}
	defer resp.Body.Close()
	logger.Info("HomeID response", "status", resp.StatusCode, "duration_ms", time.Since(started).Milliseconds())
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, resp.Header.Get("Location"), nil
	}
	if resp.StatusCode != 200 {
		return nil, "", fmt.Errorf("HomeID request returned HTTP %d", resp.StatusCode)
	}
	b, e := io.ReadAll(io.LimitReader(resp.Body, 2<<20+1))
	if e != nil || len(b) > 2<<20 {
		return nil, "", errors.New("invalid HomeID response")
	}
	return b, "", nil
}
func (c *Client) form(ctx context.Context, path string, vals url.Values, out any) error {
	vals.Set("apiKey", apiKey)
	vals.Set("format", "json")
	b, _, e := c.request(ctx, path, "POST", c.auth+path, "application/x-www-form-urlencoded", strings.NewReader(vals.Encode()), false)
	if e != nil {
		return e
	}
	if json.Unmarshal(b, out) != nil {
		return errors.New("invalid HomeID response")
	}
	return nil
}

// Start requests a verification code for an existing HomeID account and
// keeps the verification token in the temporary session.
func (c *Client) Start(ctx context.Context, email string) (err error) {
	slog.Info("HomeID verification code requested")
	defer func() {
		if err != nil {
			slog.Warn("HomeID code request failed", "reason", err.Error())
		} else {
			slog.Info("HomeID code request accepted")
		}
	}()

	if len(email) > 254 || !strings.Contains(email, "@") {
		return errors.New("enter an existing HomeID email address")
	}
	var res struct {
		ErrorCode *int   `json:"errorCode"`
		VToken    string `json:"vToken"`
	}
	if e := c.form(ctx, "/accounts.auth.otp.email.sendCode", url.Values{"email": {email}}, &res); e != nil {
		return e
	}
	if e := otpError("code request", res.ErrorCode); e != nil {
		return e
	}
	if res.VToken == "" {
		return errors.New("HomeID code request succeeded but returned no verification token")
	}
	c.email, c.vtoken = email, res.VToken
	return nil
}

// Only expose numeric vendor status codes and fixed guidance, never raw replies,
// which may contain personal data, verification tokens or session credentials.
func otpError(stage string, code *int) error {
	if code == nil {
		return fmt.Errorf("HomeID %s response did not include an error code", stage)
	}
	switch *code {
	case 0:
		return nil
	case 206001:
		return fmt.Errorf("HomeID %s: account registration or required consent is incomplete (error 206001); complete it in the official HomeID app", stage)
	case 206002:
		return fmt.Errorf("HomeID %s: account verification is pending (error 206002); complete verification in the official HomeID app", stage)
	default:
		return fmt.Errorf("HomeID %s failed (error %d); request a fresh code and report this error number if it persists", stage, *code)
	}
}

// Finish verifies an emailed code, completes the browser OIDC/PKCE exchange,
// and retrieves available appliance entries. It validates the redirect and
// state before exchanging the authorization code.
func (c *Client) Finish(ctx context.Context, code string) (appliances []Appliance, err error) {
	slog.Info("HomeID code verification started")
	defer func() {
		if err != nil {
			slog.Warn("HomeID setup failed", "reason", err.Error())
		} else {
			slog.Info("HomeID setup verified", "appliances", len(appliances))
		}
	}()

	var res struct {
		ErrorCode *int `json:"errorCode"`
		Session   *struct {
			Value string `json:"cookieValue"`
			Token string `json:"sessionToken"`
		} `json:"sessionInfo"`
		Token string `json:"sessionToken"`
	}
	if len(code) < 4 || len(code) > 12 || c.vtoken == "" {
		return nil, errors.New("invalid or expired verification code")
	}
	// The passive browser OIDC flow consumes a login cookie, not the mobile
	// SDK's sessionToken/sessionSecret pair. Request the matching environment.
	if e := c.form(ctx, "/accounts.auth.otp.email.login", url.Values{"email": {c.email}, "code": {code}, "vToken": {c.vtoken}, "targetEnv": {"browser"}}, &res); e != nil {
		return nil, e
	}
	if e := otpError("code verification", res.ErrorCode); e != nil {
		return nil, e
	}
	c.email, c.vtoken = "", ""
	if res.Session == nil || res.Session.Value == "" {
		// Report only fixed field-presence flags, never tokens or raw responses.
		mobile := res.Token != "" || (res.Session != nil && res.Session.Token != "")
		return nil, fmt.Errorf("HomeID accepted the code (error 0) but returned no browser session cookie (sessionInfo present: %t; mobile session token present: %t)", res.Session != nil, mobile)
	}
	slog.Info("HomeID code verified; browser session received")
	verifier, state := Nonce(), Nonce()
	hash := sha256.Sum256([]byte(verifier))
	issuer := c.auth + "/oidc/op/v1.0/" + apiKey
	q := url.Values{"client_id": {clientID}, "response_type": {"code"}, "redirect_uri": {redirectURI}, "scope": {scope}, "state": {state}, "code_challenge": {base64.RawURLEncoding.EncodeToString(hash[:])}, "code_challenge_method": {"S256"}, "prompt": {"none"}}
	_, loc, e := c.request(ctx, "OIDC authorize", "GET", issuer+"/authorize?"+q.Encode(), "", nil, false)
	if e != nil {
		return nil, e
	}
	u, e := url.Parse(loc)
	if e != nil || u.Query().Get("context") == "" {
		return nil, errors.New("HomeID authorization context missing")
	}
	var ticket struct {
		Value string `json:"gmidTicket"`
	}
	if e = c.form(ctx, "/socialize.getIDs", url.Values{"includeTicket": {"true"}}, &ticket); e != nil || ticket.Value == "" {
		return nil, errors.New("HomeID authorization ticket missing")
	}
	q = url.Values{"context": {u.Query().Get("context")}, "login_token": {res.Session.Value}, "gmidTicket": {ticket.Value}, "client_id": {clientID}}
	_, loc, e = c.request(ctx, "OIDC continue", "GET", issuer+"/authorize/continue?"+q.Encode(), "", nil, false)
	if e != nil {
		return nil, e
	}
	u, e = url.Parse(loc)
	if e != nil || u.Scheme != "com.philips.ka.oneka.app.prod" || u.Host != "oauthredirect" || u.Query().Get("state") != state || u.Query().Get("code") == "" {
		return nil, errors.New("HomeID authorization redirect did not match; use official app to complete consent")
	}
	q = url.Values{"client_id": {clientID}, "grant_type": {"authorization_code"}, "redirect_uri": {redirectURI}, "code": {u.Query().Get("code")}, "code_verifier": {verifier}}
	b, _, e := c.request(ctx, "OIDC token exchange", "POST", issuer+"/token", "application/x-www-form-urlencoded", strings.NewReader(q.Encode()), false)
	if e != nil {
		return nil, e
	}
	var tokens struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
	}
	if json.Unmarshal(b, &tokens) != nil || tokens.Access == "" {
		return nil, errors.New("HomeID access token unavailable")
	}
	c.token = tokens.Access
	c.refresh = tokens.Refresh
	slog.Info("HomeID OAuth authorization completed")
	return c.appliances(ctx)
}

// decodeList accepts known appliance registry response layouts.
func decodeList(b []byte) ([]Appliance, error) {
	var list []Appliance
	if json.Unmarshal(b, &list) == nil {
		return list, nil
	}
	var obj struct {
		Devices  []Appliance
		Data     []Appliance
		Items    []Appliance
		Embedded struct {
			Item []Appliance `json:"item"`
		} `json:"_embedded"`
	}
	if json.Unmarshal(b, &obj) != nil {
		return nil, errors.New("invalid device registry")
	}
	for _, v := range [][]Appliance{obj.Devices, obj.Data, obj.Items, obj.Embedded.Item} {
		if v != nil {
			return v, nil
		}
	}
	return nil, errors.New("device registry unavailable")
}

// Never send a bearer token to a URL on a different origin, even if a cloud
// response contains a link to it.
func (c *Client) backendLink(link string) (string, error) {
	base, _ := url.Parse(c.backend + "/api/")
	u, e := url.Parse(strings.Split(link, "{")[0])
	if e != nil || link == "" {
		return "", errors.New("invalid HomeID link")
	}
	if strings.HasPrefix(link, "/") && !strings.HasPrefix(link, "//") && !strings.HasPrefix(link, "/api/") {
		u, _ = url.Parse(c.backend + "/api" + link)
	}
	u = base.ResolveReference(u)
	if u.Scheme != base.Scheme || u.Host != base.Host || u.User != nil {
		return "", errors.New("unexpected HomeID link origin")
	}
	return u.String(), nil
}

// backendDevices retrieves device entries through the account backend.
func (c *Client) backendDevices(ctx context.Context) ([]Appliance, error) {
	b, _, e := c.request(ctx, "backend discovery", "GET", c.backend+"/.well-known/tenant/oneka", "", nil, false)
	if e != nil {
		return nil, e
	}
	var discovery struct {
		Profile string `json:"profileUrl"`
	}
	if json.Unmarshal(b, &discovery) != nil {
		return nil, errors.New("invalid HomeID discovery")
	}
	endpoint, e := c.backendLink(discovery.Profile)
	if e != nil {
		return nil, e
	}
	b, _, e = c.request(ctx, "backend profile", "GET", endpoint, "", nil, true)
	if e != nil {
		return nil, e
	}
	var profile struct {
		Embedded struct {
			Appliances struct {
				Embedded struct {
					Item []Appliance `json:"item"`
				} `json:"_embedded"`
			} `json:"userAppliances"`
		} `json:"_embedded"`
		Links struct {
			Appliances struct {
				Href string `json:"href"`
			} `json:"userAppliances"`
		} `json:"_links"`
	}
	if json.Unmarshal(b, &profile) != nil {
		return nil, errors.New("invalid HomeID profile")
	}
	if len(profile.Embedded.Appliances.Embedded.Item) > 0 {
		return profile.Embedded.Appliances.Embedded.Item, nil
	}
	endpoint, e = c.backendLink(profile.Links.Appliances.Href)
	if e != nil {
		return nil, e
	}
	u, _ := url.Parse(endpoint)
	q := u.Query()
	q.Set("includeSkippedPairing", "true")
	u.RawQuery = q.Encode()
	b, _, e = c.request(ctx, "backend appliance registry", "GET", u.String(), "", nil, true)
	if e != nil {
		return nil, e
	}
	return decodeList(b)
}

// appliances resolves the account's appliance entries and supported
// credential information through the vendor APIs.
func (c *Client) appliances(ctx context.Context) ([]Appliance, error) {
	list, e := c.backendDevices(ctx)
	if e != nil {
		slog.Warn("HomeID backend registry unavailable", "reason", e.Error())
	} else {
		slog.Info("HomeID backend registry read", "appliances", len(list))
	}
	b, _, iotErr := c.request(ctx, "IoT appliance registry", "GET", c.iot+"/user/self/device", "", nil, true)
	if iotErr == nil {
		var other []Appliance
		other, iotErr = decodeList(b)
		if iotErr == nil {
			for i := range other {
				other[i].IoT = true
			}
			slog.Info("HomeID IoT registry read", "appliances", len(other))
			list = append(list, other...)
		}
	}
	if iotErr != nil {
		slog.Warn("HomeID IoT registry unavailable", "reason", iotErr.Error())
	}
	if e != nil && iotErr != nil {
		return nil, errors.New("HomeID device registries unavailable; use manual local credentials")
	}
	// Resolve the HomeID record to the exact IoT thing by account registry ID
	// or MAC, never by model/name. An ambiguous match is not provisionable.
	for i := range list {
		if list[i].IoT {
			continue
		}
		list[i].Thing = ""
		var match string
		ambiguous := false
		for _, d := range list {
			if !d.IoT || d.Thing == "" {
				continue
			}
			if (list[i].ExternalID != "" && (strings.EqualFold(list[i].ExternalID, d.ID) || strings.EqualFold(list[i].ExternalID, d.UUID))) || (normalizeMAC(list[i].MAC) != "" && normalizeMAC(list[i].MAC) == normalizeMAC(d.MAC)) {
				if match != "" && match != d.Thing {
					ambiguous = true
				}
				match = d.Thing
			}
		}
		if !ambiguous {
			list[i].Thing = match
		}
	}
	filtered := []Appliance{}
	for _, a := range list {
		if a.Supported() || (a.Model == "" && a.ModelName == "" && a.Credentials().ID != "" && a.Credentials().Secret != "") {
			filtered = append(filtered, a)
		}
	}
	return filtered, nil
}

// MigrationCredentials requests local credentials through the vendor's migration
// endpoint. Call only after explicit user confirmation for the selected IoT device.
func (c *Client) MigrationCredentials(ctx context.Context, a Appliance) (result Credentials, err error) {
	slog.Info("HomeID migration credential lookup requested")
	defer func() {
		if err != nil {
			slog.Warn("HomeID migration lookup failed", "reason", err.Error())
		} else {
			slog.Info("HomeID migration credentials received")
		}
	}()

	if c.token == "" || !a.IoT || a.ID == "" || !a.Supported() {
		return Credentials{}, errors.New("migration lookup unavailable")
	}
	q := url.Values{}
	if a.Model != "" {
		q.Set("ctn", a.Model)
	}
	body, _ := json.Marshal(map[string]any{"sourceAppId": "com.philips.ka.oneka.app", "deviceIds": []string{a.ID}})
	b, _, e := c.request(ctx, "IoT migration credential lookup", "POST", c.iot+"/user/self/device-migration?"+q.Encode(), "application/json", strings.NewReader(string(body)), true)
	if e != nil {
		return Credentials{}, e
	}
	list, e := decodeList(b)
	if e != nil {
		return Credentials{}, e
	}
	for _, candidate := range list {
		if candidate.ID == a.ID {
			v := candidate.Credentials()
			if v.ID != "" && v.Secret != "" {
				return v, nil
			}
		}
	}
	return Credentials{}, errors.New("migration endpoint did not return matching local credentials")
}

// Close discards the temporary cloud session. No account tokens go to disk.
func (c *Client) Close() {
	c.token, c.email, c.vtoken, c.refresh = "", "", "", ""
	c.http.CloseIdleConnections()
	slog.Info("HomeID session closed")
}

func normalizeMAC(v string) string {
	v = strings.ToLower(strings.NewReplacer(":", "", "-", "").Replace(v))
	if len(v) != 12 {
		return ""
	}
	for _, r := range v {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return ""
		}
	}
	return v
}

// CloudOnly reports a firmware or registry hint that local migration may
// be unsuitable; the cloud relay may be needed.
func (a Appliance) CloudOnly() bool {
	return a.ExternalID != "" || strings.Contains(a.Firmware, "/")
}

// CloudAvailable requires an account-scoped, resolved thing and refresh token.
func (c *Client) CloudAvailable(a Appliance) bool {
	return a.Supported() && a.Thing != "" && c.refresh != ""
}

// CloudProvision returns the resolved thing and refresh token for the
// explicitly selected compatible appliance. Both values are private.
func (c *Client) CloudProvision(a Appliance) (thing, refresh string, err error) {
	if !c.CloudAvailable(a) {
		return "", "", errors.New("FUSION device or refresh token unavailable; sign in again")
	}
	return a.Thing, c.refresh, nil
}
