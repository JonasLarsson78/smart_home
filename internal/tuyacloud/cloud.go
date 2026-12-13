// Package tuyacloud is a minimal client for the Tuya IoT cloud API (openapi.tuya*.com): device
// ids, names and local keys for the sync, sensor values, and commands to IR devices.
package tuyacloud

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Endpoints per data center ("Western America" = us, "Central Europe" = eu, ...).
var Endpoints = map[string]string{
	"us":   "https://openapi.tuyaus.com",      // Western America
	"us-e": "https://openapi-ueaz.tuyaus.com", // Eastern America
	"eu":   "https://openapi.tuyaeu.com",      // Central Europe
	"eu-w": "https://openapi-weaz.tuyaeu.com", // Western Europe
	"cn":   "https://openapi.tuyacn.com",
	"in":   "https://openapi.tuyain.com",
}

type Client struct {
	BaseURL  string
	ID       string // Access ID / Client ID
	Secret   string // Access Secret / Client Secret
	HTTP     *http.Client
	mu       sync.Mutex // guards token: the sync, the sensor poller and IR commands share the client
	token    string
	tokenExp time.Time
}

// New creates a client for a region key from Endpoints.
func New(region, id, secret string) (*Client, error) {
	base, ok := Endpoints[region]
	if !ok {
		return nil, fmt.Errorf("okänd region %q", region)
	}
	return &Client{BaseURL: base, ID: id, Secret: secret, HTTP: &http.Client{Timeout: 15 * time.Second}}, nil
}

// Device as returned by the cloud. IP is the public (WAN) address, not the LAN address.
type Device struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	LocalKey    string `json:"local_key"`
	Category    string `json:"category"`
	ProductName string `json:"product_name"`
	Online      bool   `json:"online"`
	UID         string `json:"uid"`
	Status      []DP   `json:"status"` // the latest values the device reported to the cloud
}

// DP is one data point, e.g. {"code":"va_temperature","value":234}.
type DP struct {
	Code  string `json:"code"`
	Value any    `json:"value"`
}

// Scales returns the decimal scale of each integer status code of a device
// (e.g. va_temperature: 1 means 234 → 23.4).
func (c *Client) Scales(ctx context.Context, deviceID string) (map[string]int, error) {
	var spec struct {
		Status []struct {
			Code   string `json:"code"`
			Type   string `json:"type"`
			Values string `json:"values"`
		} `json:"status"`
	}
	if err := c.get(ctx, "/v1.0/devices/"+url.PathEscape(deviceID)+"/specifications", nil, &spec); err != nil {
		return nil, err
	}
	out := map[string]int{}
	for _, st := range spec.Status {
		var v struct {
			Scale int `json:"scale"`
		}
		if st.Type == "Integer" && json.Unmarshal([]byte(st.Values), &v) == nil {
			out[st.Code] = v.Scale
		}
	}
	return out, nil
}

// Devices lists all devices linked to the project. If that endpoint isn't available,
// anyDeviceID (any one of your device ids) is used to look up the owning user instead.
func (c *Client) Devices(ctx context.Context, anyDeviceID string) ([]Device, error) {
	devs, err := c.associatedDevices(ctx)
	if err == nil {
		return devs, nil
	}
	if anyDeviceID == "" {
		return nil, err
	}
	var d Device
	if err2 := c.get(ctx, "/v1.0/devices/"+url.PathEscape(anyDeviceID), nil, &d); err2 != nil {
		return nil, fmt.Errorf("%v; %v", err, err2)
	}
	var list []Device
	if err := c.get(ctx, "/v1.0/users/"+url.PathEscape(d.UID)+"/devices", nil, &list); err != nil {
		return nil, err
	}
	return list, nil
}

// Command is one standard instruction, e.g. {"code":"switch","value":true}.
type Command struct {
	Code  string `json:"code"`
	Value any    `json:"value"`
}

// SendCommands sends standard instructions to a device. For IR devices added under an IR
// blaster in the app (infrared_tv, infrared_box, ...) "switch" sends the power code.
func (c *Client) SendCommands(ctx context.Context, deviceID string, cmds []Command) error {
	body, err := json.Marshal(map[string]any{"commands": cmds})
	if err != nil {
		return err
	}
	if err := c.ensureToken(ctx); err != nil {
		return err
	}
	var ok bool
	return c.do(ctx, http.MethodPost, "/v1.0/devices/"+url.PathEscape(deviceID)+"/commands", nil, body, true, &ok)
}

func (c *Client) associatedDevices(ctx context.Context) ([]Device, error) {
	var all []Device
	lastRowKey := ""
	for range 50 {
		q := url.Values{"size": {"100"}}
		if lastRowKey != "" {
			q.Set("last_row_key", lastRowKey)
		}
		var page struct {
			Devices    []Device `json:"devices"`
			HasMore    bool     `json:"has_more"`
			LastRowKey string   `json:"last_row_key"`
		}
		if err := c.get(ctx, "/v1.0/iot-01/associated-users/devices", q, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Devices...)
		if !page.HasMore || page.LastRowKey == "" {
			break
		}
		lastRowKey = page.LastRowKey
	}
	return all, nil
}

func (c *Client) ensureToken(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && time.Now().Before(c.tokenExp) {
		return nil
	}
	var tok struct {
		AccessToken string `json:"access_token"`
		ExpireTime  int    `json:"expire_time"` // seconds
	}
	if err := c.do(ctx, http.MethodGet, "/v1.0/token", url.Values{"grant_type": {"1"}}, nil, false, &tok); err != nil {
		return fmt.Errorf("kunde inte logga in mot Tuya (kolla Access ID/Secret och region): %w", err)
	}
	c.token = tok.AccessToken
	c.tokenExp = time.Now().Add(time.Duration(tok.ExpireTime-60) * time.Second)
	return nil
}

func (c *Client) get(ctx context.Context, path string, q url.Values, out any) error {
	if err := c.ensureToken(ctx); err != nil {
		return err
	}
	return c.do(ctx, http.MethodGet, path, q, nil, true, out)
}

func (c *Client) do(ctx context.Context, method, path string, q url.Values, body []byte, withToken bool, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.URL.RawQuery = q.Encode()

	t := strconv.FormatInt(time.Now().UnixMilli(), 10)
	token := ""
	if withToken {
		c.mu.Lock()
		token = c.token
		c.mu.Unlock()
		req.Header.Set("access_token", token)
	}
	req.Header.Set("client_id", c.ID)
	req.Header.Set("t", t)
	req.Header.Set("sign_method", "HMAC-SHA256")
	req.Header.Set("sign", Sign(c.ID, c.Secret, token, t, method, path, q, body))

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	var env struct {
		Success bool            `json:"success"`
		Code    int             `json:"code"`
		Msg     string          `json:"msg"`
		Result  json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(respBody, &env); err != nil {
		return fmt.Errorf("tuya %s: HTTP %d: oväntat svar", path, resp.StatusCode)
	}
	if !env.Success {
		return fmt.Errorf("tuya %s: %s (kod %d)", path, env.Msg, env.Code)
	}
	return json.Unmarshal(env.Result, out)
}

// Sign implements Tuya's request signature:
//
//	sign = HMAC-SHA256(secret, clientID + accessToken + t + nonce + stringToSign), upper-case hex
//	stringToSign = METHOD \n SHA256(body) \n signedHeaders \n path?sortedQuery
func Sign(clientID, secret, accessToken, t, method, path string, q url.Values, body []byte) string {
	bodyHash := sha256.Sum256(body)
	u := path
	if len(q) > 0 {
		keys := make([]string, 0, len(q))
		for k := range q {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, k+"="+q.Get(k))
		}
		u += "?" + strings.Join(parts, "&")
	}
	stringToSign := method + "\n" + hex.EncodeToString(bodyHash[:]) + "\n" + "\n" + u
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(clientID + accessToken + t + stringToSign))
	return strings.ToUpper(hex.EncodeToString(m.Sum(nil)))
}
