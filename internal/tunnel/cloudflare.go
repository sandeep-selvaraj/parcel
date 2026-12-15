package tunnel

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Token is a remotely-managed tunnel's token, decoded. It's what the
// Cloudflare dashboard shows when you create a tunnel ("cloudflared
// service install <token>").
type Token struct {
	AccountTag string `json:"a"`
	TunnelID   string `json:"t"`
	Secret     string `json:"s"`
}

// ParseToken decodes a tunnel token.
func ParseToken(tok string) (Token, error) {
	tok = strings.TrimSpace(tok)
	var raw []byte
	var err error
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if raw, err = enc.DecodeString(tok); err == nil {
			break
		}
	}
	if err != nil {
		return Token{}, errors.New("tunnel token isn't valid base64; copy it from the Cloudflare dashboard (the long string after --token)")
	}
	var t Token
	if err := json.Unmarshal(raw, &t); err != nil || t.AccountTag == "" || t.TunnelID == "" || t.Secret == "" {
		return Token{}, errors.New("tunnel token doesn't contain an account, tunnel ID and secret")
	}
	return t, nil
}

// Cloudflare is a minimal client for the Cloudflare API.
type Cloudflare struct {
	API   string // e.g. https://api.cloudflare.com/client/v4
	Token string // API token with Tunnel:Edit, DNS:Edit and Zone:Read
	HTTP  *http.Client
}

// APIError is an error Cloudflare reported.
type APIError struct {
	Status   int
	Messages []string
}

func (e *APIError) Error() string {
	if len(e.Messages) == 0 {
		return fmt.Sprintf("cloudflare API: HTTP %d", e.Status)
	}
	return "cloudflare API: " + strings.Join(e.Messages, "; ")
}

func (c *Cloudflare) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

type envelope struct {
	Success bool `json:"success"`
	Errors  []struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"errors"`
	Result     json.RawMessage `json:"result"`
	ResultInfo struct {
		Page       int `json:"page"`
		TotalPages int `json:"total_pages"`
	} `json:"result_info"`
}

func (c *Cloudflare) do(ctx context.Context, method, path string, query url.Values, body, out any) (envelope, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	u := strings.TrimSuffix(c.API, "/") + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return envelope{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client().Do(req)
	if err != nil {
		return envelope{}, err
	}
	defer resp.Body.Close()
	var env envelope
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err := json.Unmarshal(raw, &env); err != nil {
		return envelope{}, &APIError{Status: resp.StatusCode, Messages: []string{strings.TrimSpace(string(raw))}}
	}
	if !env.Success || resp.StatusCode/100 != 2 {
		e := &APIError{Status: resp.StatusCode}
		for _, m := range env.Errors {
			e.Messages = append(e.Messages, fmt.Sprintf("%s (code %d)", m.Message, m.Code))
		}
		return env, e
	}
	if out != nil && len(env.Result) > 0 {
		if err := json.Unmarshal(env.Result, out); err != nil {
			return env, err
		}
	}
	return env, nil
}

// SetCatchAll routes everything reaching the tunnel to origin.
func (c *Cloudflare) SetCatchAll(ctx context.Context, t Token, origin string) error {
	body := map[string]any{"config": map[string]any{
		"ingress": []any{map[string]any{"service": origin}},
	}}
	_, err := c.do(ctx, http.MethodPut, "/accounts/"+t.AccountTag+"/cfd_tunnel/"+t.TunnelID+"/configurations", nil, body, nil)
	return err
}

// TunnelInfo is a tunnel's state at Cloudflare.
type TunnelInfo struct {
	Name        string `json:"name"`
	Status      string `json:"status"` // healthy, degraded, down, inactive
	Connections []struct {
		ColoName string `json:"colo_name"`
	} `json:"connections"`
}

// Tunnel returns the tunnel's state.
func (c *Cloudflare) Tunnel(ctx context.Context, t Token) (TunnelInfo, error) {
	var info TunnelInfo
	_, err := c.do(ctx, http.MethodGet, "/accounts/"+t.AccountTag+"/cfd_tunnel/"+t.TunnelID, nil, nil, &info)
	return info, err
}

// Zone is a domain in the account.
type Zone struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Zones lists the account's zones.
func (c *Cloudflare) Zones(ctx context.Context, account string) ([]Zone, error) {
	var all []Zone
	for page := 1; ; page++ {
		var zs []Zone
		q := url.Values{"account.id": {account}, "per_page": {"50"}, "page": {fmt.Sprint(page)}}
		env, err := c.do(ctx, http.MethodGet, "/zones", q, nil, &zs)
		if err != nil {
			return nil, err
		}
		all = append(all, zs...)
		if env.ResultInfo.TotalPages <= page || len(zs) == 0 {
			return all, nil
		}
	}
}

// Record is a DNS record.
type Record struct {
	ID      string `json:"id,omitempty"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	Proxied bool   `json:"proxied"`
	TTL     int    `json:"ttl,omitempty"`
	Comment string `json:"comment,omitempty"`
}

// Records lists a zone's records matching the query (e.g. name=… or
// comment.exact=…).
func (c *Cloudflare) Records(ctx context.Context, zoneID string, q url.Values) ([]Record, error) {
	var all []Record
	for page := 1; ; page++ {
		var rs []Record
		qq := url.Values{"per_page": {"100"}, "page": {fmt.Sprint(page)}}
		for k, v := range q {
			qq[k] = v
		}
		env, err := c.do(ctx, http.MethodGet, "/zones/"+zoneID+"/dns_records", qq, nil, &rs)
		if err != nil {
			return nil, err
		}
		all = append(all, rs...)
		if env.ResultInfo.TotalPages <= page || len(rs) == 0 {
			return all, nil
		}
	}
}

// CreateRecord adds a record.
func (c *Cloudflare) CreateRecord(ctx context.Context, zoneID string, r Record) error {
	if r.TTL == 0 {
		r.TTL = 1 // automatic
	}
	_, err := c.do(ctx, http.MethodPost, "/zones/"+zoneID+"/dns_records", nil, r, nil)
	return err
}

// DeleteRecord removes a record.
func (c *Cloudflare) DeleteRecord(ctx context.Context, zoneID, id string) error {
	_, err := c.do(ctx, http.MethodDelete, "/zones/"+zoneID+"/dns_records/"+id, nil, nil, nil)
	return err
}
