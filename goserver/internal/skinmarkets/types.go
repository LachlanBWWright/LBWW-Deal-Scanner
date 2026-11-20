// Package skinmarkets implements read-only CS2 marketplace watches. It never
// buys, sells, accepts trades, or requests Steam account credentials.
package skinmarkets

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"time"
)

type Market string

const (
	Skinport  Market = "skinport"
	CSFloat   Market = "csfloat"
	DMarket   Market = "dmarket"
	SkinBaron Market = "skinbaron"
)

func Markets() []Market { return []Market{Skinport, CSFloat, DMarket, SkinBaron} }
func validMarket(m Market) bool {
	for _, v := range Markets() {
		if m == v {
			return true
		}
	}
	return false
}

type Rule struct {
	ID                    string   `json:"id"`
	Markets               []Market `json:"markets"`
	Name                  string   `json:"marketHashName"`
	Currency              string   `json:"currency"`
	MaxPriceMinor         *int64   `json:"maxPriceMinor,omitempty"`
	MinFloat              *float64 `json:"minFloat,omitempty"`
	MaxFloat              *float64 `json:"maxFloat,omitempty"`
	PaintSeeds            []int    `json:"paintSeeds,omitempty"`
	Phase                 string   `json:"phase,omitempty"`
	RequiredStickers      []string `json:"requiredStickers,omitempty"`
	MaxTradeLockHours     *float64 `json:"maxTradeLockHours,omitempty"`
	MinDiscountPercent    *float64 `json:"minDiscountPercent,omitempty"`
	MinSales7Days         int      `json:"minSales7Days,omitempty"`
	PurchaseFeeBPS        int64    `json:"purchaseFeeBps,omitempty"`
	PurchaseFixedFeeMinor int64    `json:"purchaseFixedFeeMinor,omitempty"`
	NotifyExisting        bool     `json:"notifyExisting,omitempty"`
}

func (r Rule) Includes(m Market) bool {
	for _, v := range r.Markets {
		if v == m {
			return true
		}
	}
	return false
}
func LoadRules(path string) ([]Rule, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open skin market rules: %w", err)
	}
	defer f.Close()
	var rules []Rule
	d := json.NewDecoder(io.LimitReader(f, 1<<20))
	d.DisallowUnknownFields()
	if err = d.Decode(&rules); err != nil {
		return nil, fmt.Errorf("decode skin market rules: %w", err)
	}
	var trailing json.RawMessage
	if err = d.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("skin market rules contain trailing data")
	}
	if err = ValidateRules(rules); err != nil {
		return nil, err
	}
	return rules, nil
}
func ValidateRules(rules []Rule) error {
	if len(rules) == 0 || len(rules) > 100 {
		return fmt.Errorf("configure 1–100 skin market rules")
	}
	ids := map[string]bool{}
	for _, r := range rules {
		if r.ID == "" || len(r.ID) > 80 || ids[r.ID] || strings.TrimSpace(r.Name) == "" || len(r.Name) > 200 {
			return fmt.Errorf("rule IDs must be unique and nonempty; each rule needs an exact marketHashName")
		}
		ids[r.ID] = true
		if r.Currency != "USD" && r.Currency != "EUR" && r.Currency != "AUD" {
			return fmt.Errorf("rule %s: currency must be USD, EUR or AUD", r.ID)
		}
		if len(r.Markets) == 0 {
			return fmt.Errorf("rule %s: markets required", r.ID)
		}
		seen := map[Market]bool{}
		for _, m := range r.Markets {
			if !validMarket(m) || seen[m] {
				return fmt.Errorf("rule %s: unsupported or duplicate market %s", r.ID, m)
			}
			seen[m] = true
			if (m == CSFloat || m == DMarket) && r.Currency != "USD" {
				return fmt.Errorf("rule %s: %s prices are USD", r.ID, m)
			}
			if m == SkinBaron && r.Currency != "EUR" {
				return fmt.Errorf("rule %s: SkinBaron prices are EUR", r.ID)
			}
			if m == SkinBaron && (len(r.PaintSeeds) > 0 || r.Phase != "" || len(r.RequiredStickers) > 0 || r.MaxTradeLockHours != nil) {
				return fmt.Errorf("rule %s: SkinBaron Search does not provide reliable seed, phase, sticker or trade-lock data", r.ID)
			}
		}
		if r.MaxPriceMinor == nil && r.MinDiscountPercent == nil {
			return fmt.Errorf("rule %s: maxPriceMinor or minDiscountPercent required", r.ID)
		}
		if r.MaxPriceMinor != nil && (*r.MaxPriceMinor <= 0 || *r.MaxPriceMinor > 100_000_000) {
			return fmt.Errorf("rule %s: invalid price cap", r.ID)
		}
		for _, v := range []*float64{r.MinFloat, r.MaxFloat} {
			if v != nil && (math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0 || *v > 1) {
				return fmt.Errorf("rule %s: float must be in [0,1]", r.ID)
			}
		}
		if r.MinFloat != nil && r.MaxFloat != nil && *r.MinFloat > *r.MaxFloat {
			return fmt.Errorf("rule %s: reversed float range", r.ID)
		}
		if r.MaxTradeLockHours != nil && (*r.MaxTradeLockHours < 0 || math.IsNaN(*r.MaxTradeLockHours) || math.IsInf(*r.MaxTradeLockHours, 0)) {
			return fmt.Errorf("rule %s: invalid trade lock", r.ID)
		}
		if r.MinDiscountPercent != nil && (*r.MinDiscountPercent <= 0 || *r.MinDiscountPercent >= 100 || math.IsNaN(*r.MinDiscountPercent)) {
			return fmt.Errorf("rule %s: invalid discount", r.ID)
		}
		if r.MinDiscountPercent != nil && (!ordinaryName(r.Name) || r.MinSales7Days < 5 || r.Phase != "" || len(r.PaintSeeds) > 0 || len(r.RequiredStickers) > 0) {
			return fmt.Errorf("rule %s: relative pricing requires >=5 sales and ordinary skins; premium patterns/stickers need explicit price caps", r.ID)
		}
		if r.PurchaseFeeBPS < 0 || r.PurchaseFeeBPS > 10000 || r.PurchaseFixedFeeMinor < 0 || r.PurchaseFixedFeeMinor > 100_000_000 {
			return fmt.Errorf("rule %s: invalid purchase fees", r.ID)
		}
		for _, seed := range r.PaintSeeds {
			if seed < 0 || seed > 1000 {
				return fmt.Errorf("rule %s: invalid paint seed", r.ID)
			}
		}
	}
	return nil
}

type Listing struct {
	Market                  Market
	ID, Name, Currency, URL string
	PriceMinor              int64
	Float                   *float64
	Seed                    *int
	Phase                   string
	Stickers                []string
	TradeLockHours          *float64
	At                      time.Time
}
type Baseline struct {
	MedianMinor int64
	Volume      int
}

func Match(r Rule, l Listing, b Baseline) bool {
	if !r.Includes(l.Market) || l.Name != r.Name || l.Currency != r.Currency || l.PriceMinor <= 0 || l.PriceMinor > 100_000_000 {
		return false
	}
	cost := l.PriceMinor + (l.PriceMinor*r.PurchaseFeeBPS+9999)/10000 + r.PurchaseFixedFeeMinor
	if r.MaxPriceMinor != nil && cost > *r.MaxPriceMinor {
		return false
	}
	if r.MinFloat != nil && (l.Float == nil || *l.Float < *r.MinFloat) {
		return false
	}
	if r.MaxFloat != nil && (l.Float == nil || *l.Float > *r.MaxFloat) {
		return false
	}
	if l.Float != nil && (math.IsNaN(*l.Float) || math.IsInf(*l.Float, 0) || *l.Float < 0 || *l.Float > 1) {
		return false
	}
	if r.Phase != "" && !strings.EqualFold(r.Phase, l.Phase) {
		return false
	}
	if len(r.PaintSeeds) > 0 {
		found := false
		for _, s := range r.PaintSeeds {
			if l.Seed != nil && s == *l.Seed {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	for _, wanted := range r.RequiredStickers {
		found := false
		for _, s := range l.Stickers {
			if s == wanted {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	if l.TradeLockHours != nil && (math.IsNaN(*l.TradeLockHours) || math.IsInf(*l.TradeLockHours, 0) || *l.TradeLockHours < 0) {
		return false
	}
	if r.MaxTradeLockHours != nil && (l.TradeLockHours == nil || *l.TradeLockHours > *r.MaxTradeLockHours) {
		return false
	}
	if r.MinDiscountPercent != nil && (b.MedianMinor <= 0 || b.Volume < r.MinSales7Days || float64(cost) > float64(b.MedianMinor)*(1-*r.MinDiscountPercent/100)) {
		return false
	}
	return true
}
func phase(index int) string {
	return map[int]string{415: "Phase 1", 416: "Phase 2", 417: "Phase 3", 418: "Phase 4", 419: "Ruby", 420: "Sapphire", 421: "Black Pearl", 568: "Emerald", 569: "Phase 1", 570: "Phase 2", 571: "Phase 3", 572: "Phase 4"}[index]
}
