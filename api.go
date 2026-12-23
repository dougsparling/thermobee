package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const apiBase = "https://api.ecobee.com/1/"

// obj is a loosely typed JSON object. The API is large and partly undocumented,
// and the program object must be sent back whole, so unknown fields are kept.
type obj = map[string]any

func str(o obj, k string) string { s, _ := o[k].(string); return s }
func num(o obj, k string) int    { f, _ := o[k].(float64); return int(f) }
func flagOn(o obj, k string) bool {
	b, _ := o[k].(bool)
	return b
}
func sub(o obj, k string) obj { m, _ := o[k].(obj); return m }
func list(o obj, k string) []obj {
	raw, _ := o[k].([]any)
	out := make([]obj, 0, len(raw))
	for _, v := range raw {
		if m, ok := v.(obj); ok {
			out = append(out, m)
		}
	}
	return out
}

func clone(o obj) obj {
	b, _ := json.Marshal(o)
	var c obj
	_ = json.Unmarshal(b, &c)
	return c
}

type client struct {
	http *http.Client
	base string
	auth *authStore
}

// call performs one API request, refreshing an expired token once.
func (c *client) call(method, endpoint string, query url.Values, body any) (obj, error) {
	for attempt := 0; ; attempt++ {
		token, err := c.auth.accessToken(attempt > 0)
		if err != nil {
			return nil, err
		}
		out, expired, err := c.once(method, endpoint, query, body, token)
		if expired && attempt == 0 {
			continue
		}
		return out, err
	}
}

func (c *client) once(method, endpoint string, query url.Values, body any, token string) (out obj, expired bool, err error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, false, err
		}
		rd = bytes.NewReader(b)
	}
	u := c.base + endpoint
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequest(method, u, rd)
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json;charset=UTF-8")
	req.Header.Set("User-Agent", "thermobee/"+version)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, false, fail(exitFailure, "network", "Could not reach ecobee: "+err.Error(), "")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, false, fail(exitFailure, "network", "Reading ecobee's response failed: "+err.Error(), "")
	}
	_ = json.Unmarshal(raw, &out)
	st := sub(out, "status")
	code := num(st, "code")
	if resp.StatusCode == http.StatusOK && st != nil && code == 0 {
		return out, false, nil
	}
	// ecobee reports auth problems as HTTP 500 with a status code in the body:
	// 1 authentication failed, 14 token expired, 16 token deauthorized.
	expired = resp.StatusCode == http.StatusUnauthorized || code == 1 || code == 14 || code == 16
	if expired {
		return nil, true, fail(exitAuth, "auth_required", "ecobee rejected the saved login.", loginHint)
	}
	msg := str(st, "message")
	if msg == "" {
		msg = "no message"
	}
	return nil, false, fail(exitFailure, "api_error",
		fmt.Sprintf("ecobee returned HTTP %d, status %d: %s", resp.StatusCode, code, msg), "")
}

// thermostats fetches every thermostat matching the selection, following pages.
func (c *client) thermostats(ids []string, include ...string) ([]obj, error) {
	sel := obj{"selectionType": "registered", "selectionMatch": ""}
	if len(ids) > 0 {
		sel = obj{"selectionType": "thermostats", "selectionMatch": strings.Join(ids, ",")}
	}
	for _, i := range include {
		sel["include"+i] = true
	}
	var all []obj
	for page := 1; ; page++ {
		b, _ := json.Marshal(obj{"selection": sel, "page": obj{"page": page}})
		out, err := c.call("GET", "thermostat", url.Values{"json": {string(b)}}, nil)
		if err != nil {
			return nil, err
		}
		all = append(all, list(out, "thermostatList")...)
		if page >= num(sub(out, "page"), "totalPages") {
			return all, nil
		}
	}
}

func (c *client) update(id string, body obj) error {
	req := obj{"selection": obj{"selectionType": "thermostats", "selectionMatch": id}}
	for k, v := range body {
		req[k] = v
	}
	_, err := c.call("POST", "thermostat", nil, req)
	return err
}

func function(kind string, params obj) obj {
	return obj{"functions": []any{obj{"type": kind, "params": params}}}
}

func newHTTPClient() *http.Client { return &http.Client{Timeout: 45 * time.Second} }
