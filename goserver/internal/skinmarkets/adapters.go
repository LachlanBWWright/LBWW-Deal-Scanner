package skinmarkets

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func minor(value float64) (int64, error) {
	if math.IsNaN(value) || math.IsInf(value, 0) || value <= 0 || value > 1_000_000 {
		return 0, fmt.Errorf("invalid market price")
	}
	return int64(math.Round(value * 100)), nil
}
func optionalFloat(value string) *float64 {
	if value == "" {
		return nil
	}
	v, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return &v
}
func validListing(l Listing) bool {
	return validMarket(l.Market) && l.ID != "" && len(l.ID) <= 200 && l.Name != "" && len(l.Name) <= 300 && l.PriceMinor > 0 && l.PriceMinor <= 100_000_000
}
func safeLink(raw string, host string, fallback string) string {
	u, err := url.Parse(raw)
	if err == nil && u.Scheme == "https" && (u.Hostname() == host || u.Hostname() == "www."+host) && u.User == nil {
		return u.String()
	}
	return fallback
}
func (c *Client) Listings(ctx context.Context, m Market, r Rule) ([]Listing, error) {
	if err := c.Ready(m); err != nil {
		return nil, err
	}
	switch m {
	case CSFloat:
		return c.csfloat(ctx, r)
	case DMarket:
		return c.dmarket(ctx, r)
	case SkinBaron:
		return c.skinbaron(ctx, r)
	}
	return nil, fmt.Errorf("%s uses its live feed", m)
}
func (c *Client) csfloat(ctx context.Context, r Rule) ([]Listing, error) {
	type row struct {
		ID    string `json:"id"`
		Type  string `json:"type"`
		State string `json:"state"`
		Price int64  `json:"price"`
		Item  struct {
			Name       string     `json:"market_hash_name"`
			Float      *float64   `json:"float_value"`
			Seed       *int       `json:"paint_seed"`
			PaintIndex int        `json:"paint_index"`
			TradableAt *time.Time `json:"tradable_at"`
			Stickers   []struct {
				Name string `json:"name"`
			} `json:"stickers"`
		} `json:"item"`
	}
	var result []Listing
	cursor := ""
	for page := 0; page < 3; page++ {
		q := url.Values{"limit": {"50"}, "sort_by": {"most_recent"}, "type": {"buy_now"}, "market_hash_name": {r.Name}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var raw json.RawMessage
		if err := c.request(ctx, CSFloat, http.MethodGet, "/api/v1/listings?"+q.Encode(), nil, &raw); err != nil {
			return nil, err
		}
		var rows []row
		next := ""
		if len(raw) > 0 && raw[0] == '[' {
			if err := json.Unmarshal(raw, &rows); err != nil {
				return nil, fmt.Errorf("CSFloat listing shape changed")
			}
		} else {
			var response struct {
				Data   []row  `json:"data"`
				Cursor string `json:"cursor"`
			}
			if err := json.Unmarshal(raw, &response); err != nil || response.Data == nil {
				return nil, fmt.Errorf("CSFloat listing shape changed")
			}
			rows = response.Data
			next = response.Cursor
		}
		for _, v := range rows {
			if v.Type != "buy_now" || (v.State != "listed" && v.State != "") {
				continue
			}
			l := Listing{Market: CSFloat, ID: v.ID, Name: v.Item.Name, Currency: "USD", PriceMinor: v.Price, Float: v.Item.Float, Seed: v.Item.Seed, Phase: phase(v.Item.PaintIndex), At: c.now(), URL: "https://csfloat.com/item/" + url.PathEscape(v.ID)}
			if v.Item.TradableAt != nil {
				hours := math.Max(0, v.Item.TradableAt.Sub(c.now()).Hours())
				l.TradeLockHours = &hours
			}
			for _, s := range v.Item.Stickers {
				l.Stickers = append(l.Stickers, s.Name)
			}
			if validListing(l) {
				result = append(result, l)
			}
		}
		if next == "" || next == cursor {
			break
		}
		cursor = next
	}
	return result, nil
}
func (c *Client) dmarket(ctx context.Context, r Rule) ([]Listing, error) {
	var result []Listing
	cursor := ""
	for page := 0; page < 3; page++ {
		q := url.Values{"gameId": {"a8db"}, "title": {r.Name}, "limit": {"100"}, "orderBy": {"createdAt"}, "orderDir": {"desc"}, "offerType": {"all"}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var response struct {
			Items []struct {
				ID         string `json:"offerId"`
				Price      string `json:"priceCents"`
				Locked     bool   `json:"locked"`
				Attributes struct {
					Name            string   `json:"title"`
					Game            string   `json:"gameId"`
					SaleRestricted  bool     `json:"saleRestricted"`
					SellUnavailable bool     `json:"sellUnavailable"`
					TradeLockDays   *float64 `json:"tradeLockDays"`
					CS2             struct {
						Float      string `json:"float"`
						Seed       *int   `json:"paintSeed"`
						PaintIndex int    `json:"paintIndex"`
						Phase      string `json:"phase"`
						Stickers   []struct {
							Name string `json:"name"`
						} `json:"stickers"`
					} `json:"cs2"`
				} `json:"attributes"`
			} `json:"items"`
			Cursor string `json:"cursor"`
		}
		if err := c.request(ctx, DMarket, http.MethodGet, "/marketplace-api/v2/offers?"+q.Encode(), nil, &response); err != nil {
			return nil, err
		}
		if response.Items == nil {
			return nil, fmt.Errorf("DMarket listing shape changed")
		}
		for _, v := range response.Items {
			if v.Locked || v.Attributes.Game != "a8db" || v.Attributes.SaleRestricted || v.Attributes.SellUnavailable {
				continue
			}
			p, err := strconv.ParseInt(v.Price, 10, 64)
			if err != nil {
				continue
			}
			l := Listing{Market: DMarket, ID: v.ID, Name: v.Attributes.Name, Currency: "USD", PriceMinor: p, Float: optionalFloat(v.Attributes.CS2.Float), Seed: v.Attributes.CS2.Seed, Phase: phase(v.Attributes.CS2.PaintIndex), At: c.now(), URL: "https://dmarket.com/ingame-items/item-list/csgo-skins?title=" + url.QueryEscape(v.Attributes.Name)}
			if v.Attributes.TradeLockDays != nil {
				hours := *v.Attributes.TradeLockDays * 24
				l.TradeLockHours = &hours
			}
			for _, s := range v.Attributes.CS2.Stickers {
				l.Stickers = append(l.Stickers, s.Name)
			}
			if validListing(l) {
				result = append(result, l)
			}
		}
		if response.Cursor == "" || response.Cursor == cursor {
			break
		}
		cursor = response.Cursor
	}
	return result, nil
}
func (c *Client) skinbaron(ctx context.Context, r Rule) ([]Listing, error) {
	var result []Listing
	cursor := ""
	for page := 0; page < 3; page++ {
		body, err := json.Marshal(struct {
			Key    string `json:"apikey"`
			AppID  int    `json:"appid"`
			Name   string `json:"search_item"`
			Size   int    `json:"items_per_page"`
			Cursor string `json:"after_saleid,omitempty"`
		}{c.credentials.SkinBaronKey, 730, r.Name, 100, cursor})
		if err != nil {
			return nil, fmt.Errorf("SkinBaron request encoding failed")
		}
		var response struct {
			Sales []struct {
				ID    string   `json:"id"`
				Price float64  `json:"price"`
				Name  string   `json:"market_name"`
				Wear  *float64 `json:"wear"`
				AppID int      `json:"appid"`
				URL   string   `json:"sbinspect"`
			} `json:"sales"`
		}
		if err = c.request(ctx, SkinBaron, http.MethodPost, "/Search", body, &response); err != nil {
			return nil, err
		}
		if response.Sales == nil {
			return nil, fmt.Errorf("SkinBaron listing shape changed or API access was denied")
		}
		for _, v := range response.Sales {
			if v.AppID != 730 {
				continue
			}
			p, err := minor(v.Price)
			if err != nil {
				continue
			}
			l := Listing{Market: SkinBaron, ID: v.ID, Name: v.Name, Currency: "EUR", PriceMinor: p, Float: v.Wear, At: c.now(), URL: safeLink(v.URL, "skinbaron.de", "https://skinbaron.de/en/csgo?search="+url.QueryEscape(v.Name))}
			if validListing(l) {
				result = append(result, l)
			}
		}
		if len(response.Sales) < 100 {
			break
		}
		next := response.Sales[len(response.Sales)-1].ID
		if next == "" || next == cursor {
			break
		}
		cursor = next
	}
	return result, nil
}

// Match exact market names locally even when a provider treats its filter as a
// substring search. No currencies or Steam wallet prices are silently converted.
func ordinaryName(name string) bool {
	lower := strings.ToLower(name)
	return !strings.Contains(lower, "doppler") && !strings.Contains(lower, "case hardened") && !strings.Contains(lower, "fade")
}
