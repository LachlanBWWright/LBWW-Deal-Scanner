package skinmarkets

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/andybalholm/brotli"
)

type Credentials struct{ CSFloatKey, DMarketPublicKey, DMarketPrivateKey, SkinBaronKey string }
type Client struct {
	http        *http.Client
	credentials Credentials
	base        map[Market]string
	skinportAPI string
	now         func() time.Time
	onSaleEvent func(saleEvent)
	cooldownMu  sync.Mutex
	cooldown    map[Market]time.Time
}

func NewClient(credentials Credentials) *Client {
	return &Client{http: &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}, credentials: credentials,
		base: map[Market]string{CSFloat: "https://csfloat.com", DMarket: "https://api.dmarket.com", SkinBaron: "https://api.skinbaron.de"}, skinportAPI: "https://api.skinport.com", now: time.Now, cooldown: map[Market]time.Time{}}
}
func (c *Client) Ready(m Market) error {
	switch m {
	case Skinport:
		return nil
	case CSFloat:
		if strings.TrimSpace(c.credentials.CSFloatKey) != "" {
			return nil
		}
	case SkinBaron:
		if strings.TrimSpace(c.credentials.SkinBaronKey) != "" {
			return nil
		}
	case DMarket:
		public, err := hex.DecodeString(c.credentials.DMarketPublicKey)
		if err != nil || len(public) != ed25519.PublicKeySize {
			return fmt.Errorf("DMarket public key must be 32-byte hex")
		}
		private, err := c.dmarketPrivateKey()
		if err != nil {
			return err
		}
		if !bytes.Equal(public, private[32:]) {
			return fmt.Errorf("DMarket public and private keys do not match")
		}
		return nil
	}
	return fmt.Errorf("%s API key is not configured", m)
}
func (c *Client) dmarketPrivateKey() (ed25519.PrivateKey, error) {
	key, err := hex.DecodeString(c.credentials.DMarketPrivateKey)
	if err != nil {
		return nil, fmt.Errorf("DMarket secret must be hex")
	}
	switch len(key) {
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(key), nil
	case ed25519.PrivateKeySize:
		return ed25519.PrivateKey(key), nil
	}
	return nil, fmt.Errorf("DMarket secret must be a 32-byte seed or 64-byte key")
}

type HTTPError struct {
	Market     Market
	Status     int
	RetryAfter time.Duration
}

func (e *HTTPError) Error() string { return fmt.Sprintf("%s API returned HTTP %d", e.Market, e.Status) }
func retryDelay(value string, now time.Time) time.Duration {
	if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil && at.After(now) {
		return at.Sub(now)
	}
	return time.Minute
}
func (c *Client) request(ctx context.Context, m Market, method, path string, body []byte, out interface{}) error {
	c.cooldownMu.Lock()
	until := c.cooldown[m]
	c.cooldownMu.Unlock()
	if c.now().Before(until) {
		return &HTTPError{Market: m, Status: 429, RetryAfter: until.Sub(c.now())}
	}
	base := c.base[m]
	if m == Skinport {
		base = c.skinportAPI
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%s: invalid API request", m)
	}
	req.Header.Set("User-Agent", "DealScanner/1.0 (read-only skin watchlists)")
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	switch m {
	case Skinport:
		req.Header.Set("Accept-Encoding", "br")
	case CSFloat:
		req.Header.Set("Authorization", c.credentials.CSFloatKey)
	case SkinBaron:
		req.Header.Set("X-Requested-With", "XMLHttpRequest")
	case DMarket:
		key, err := c.dmarketPrivateKey()
		if err != nil {
			return err
		}
		stamp := strconv.FormatInt(c.now().Unix(), 10)
		signature := ed25519.Sign(key, []byte(method+req.URL.RequestURI()+string(body)+stamp))
		req.Header.Set("X-Api-Key", c.credentials.DMarketPublicKey)
		req.Header.Set("X-Sign-Date", stamp)
		req.Header.Set("X-Request-Sign", "dmar ed25519 "+hex.EncodeToString(signature))
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%s API transport failed", m)
	}
	if resp == nil || resp.Body == nil {
		return fmt.Errorf("%s API returned no response body", m)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		c.cooldownMu.Lock()
		c.cooldown[m] = c.now().Add(retryDelay(resp.Header.Get("Retry-After"), c.now()))
		c.cooldownMu.Unlock()
	}
	if resp.Header.Get("X-RateLimit-Remaining") == "0" {
		until := c.now().Add(time.Minute)
		if reset, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil && reset > c.now().Unix() {
			until = time.Unix(reset, 0)
		}
		c.cooldownMu.Lock()
		c.cooldown[m] = until
		c.cooldownMu.Unlock()
	}
	if resp.StatusCode != http.StatusOK {
		return &HTTPError{m, resp.StatusCode, retryDelay(resp.Header.Get("Retry-After"), c.now())}
	}
	var reader io.Reader = resp.Body
	if resp.Header.Get("Content-Encoding") == "br" {
		reader = brotli.NewReader(reader)
	}
	data, err := io.ReadAll(io.LimitReader(reader, 16<<20+1))
	if err != nil {
		return fmt.Errorf("%s response read failed", m)
	}
	if len(data) > 16<<20 {
		return fmt.Errorf("%s response exceeds size limit", m)
	}
	if err = json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%s returned an invalid response", m)
	}
	return nil
}
func (c *Client) Baselines(ctx context.Context, currency string, names []string) (map[string]Baseline, error) {
	var rows []struct {
		Name     string `json:"market_hash_name"`
		Currency string `json:"currency"`
		Week     struct {
			Median *float64 `json:"median"`
			Volume int      `json:"volume"`
		} `json:"last_7_days"`
	}
	if err := c.request(ctx, Skinport, http.MethodGet, "/v1/sales/history?app_id=730&currency="+url.QueryEscape(currency)+"&market_hash_name="+url.QueryEscape(strings.Join(names, ",")), nil, &rows); err != nil {
		return nil, err
	}
	result := map[string]Baseline{}
	for _, r := range rows {
		if r.Currency != currency || r.Week.Median == nil {
			continue
		}
		p, err := minor(*r.Week.Median)
		if err == nil && r.Week.Volume > 0 {
			result[r.Name] = Baseline{p, r.Week.Volume}
		}
	}
	return result, nil
}
func errorBackoff(err error) time.Duration {
	var api *HTTPError
	if errors.As(err, &api) {
		if api.Status == 401 || api.Status == 403 {
			return 15 * time.Minute
		}
		if api.Status == 429 {
			return api.RetryAfter
		}
	}
	return time.Minute
}
