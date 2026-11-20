package ozbargain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"gorm.io/gorm"
)

// Rule combines selectors (AND between fields, OR within a list) with one trigger.
// An empty selector matches every deal; all rules share delivery and deduplication.
type Rule struct {
	Name          string   `json:"name"`
	Categories    []string `json:"categories,omitempty"`
	Merchants     []string `json:"merchants,omitempty"`
	TitleContains []string `json:"title_contains,omitempty"`
	TitleExcludes []string `json:"title_excludes,omitempty"`
	Trigger       string   `json:"trigger"`
	MinVotes      int      `json:"min_votes,omitempty"`
	Percentile    int      `json:"percentile,omitempty"`
	MinAgeMinutes int      `json:"min_age_minutes,omitempty"`
	MaxAgeMinutes int      `json:"max_age_minutes,omitempty"`
}

// Match describes one currently satisfied notification rule.
type Match struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// RecommendedRules rank young deals by relative vote arrival rates. Lowering
// the category percentile changes sensitivity, not a required vote count.
func RecommendedRules() []Rule {
	return []Rule{
		{Name: "Promising deals everywhere", Trigger: "momentum", Percentile: 90, MinAgeMinutes: 1, MaxAgeMinutes: 120},
		{Name: "Computing and gaming momentum", Categories: []string{"Computing", "Gaming"}, Trigger: "momentum", Percentile: 80, MinAgeMinutes: 1, MaxAgeMinutes: 120},
	}
}

// LoadRules rejects unknown fields and ambiguous/empty configurations rather than
// silently falling back to broader notification defaults.
func LoadRules(path string) ([]Rule, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open OzBargain rules: %w", err)
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, 65537))
	if err != nil {
		return nil, err
	}
	if len(body) > 65536 {
		return nil, fmt.Errorf("OzBargain rules exceed 64 KiB")
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var rules []Rule
	if err := decoder.Decode(&rules); err != nil {
		return nil, fmt.Errorf("decode OzBargain rules: %w", err)
	}
	var extra interface{}
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("OzBargain rules must contain one JSON array")
	}
	if len(rules) == 0 {
		return nil, fmt.Errorf("OzBargain rules must not be empty")
	}
	return rules, nil
}

func (o Options) validateRules() error {
	if len(o.Rules) > 32 {
		return fmt.Errorf("at most 32 OzBargain rules are supported")
	}
	names := make(map[string]bool)
	for _, rule := range o.Rules {
		name := strings.TrimSpace(rule.Name)
		if name == "" || len(name) > 80 || names[strings.ToLower(name)] {
			return fmt.Errorf("OzBargain rule names must be unique, nonempty and <= 80 bytes")
		}
		names[strings.ToLower(name)] = true
		if rule.Trigger != "momentum" && rule.Trigger != "percentile" && rule.Trigger != "votes" && rule.Trigger != "all" {
			return fmt.Errorf("OzBargain rule %q: trigger must be momentum, percentile, votes or all", name)
		}
		if rule.MinVotes < 0 || rule.MinVotes > 100000000 || ((rule.Trigger == "votes" || rule.Trigger == "percentile") && rule.MinVotes < 1) || (rule.Trigger == "momentum" && rule.MinVotes != 0) || rule.Percentile < 0 || rule.Percentile > 99 || (rule.Trigger != "percentile" && rule.Trigger != "momentum" && rule.Percentile != 0) {
			return fmt.Errorf("OzBargain rule %q: invalid vote/percentile threshold", name)
		}
		for _, merchant := range rule.Merchants {
			host := strings.TrimSpace(merchant)
			parsed, err := url.Parse("https://" + host)
			if err != nil || parsed.Hostname() == "" || parsed.Hostname() != host || parsed.Path != "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
				return fmt.Errorf("OzBargain rule %q: merchant must be a hostname, not a URL, port or path", name)
			}
		}
		minAge, maxAge := rule.ages(o)
		if rule.MinAgeMinutes < 0 || rule.MinAgeMinutes > int(o.MaxAge/time.Minute) || rule.MaxAgeMinutes < 0 || rule.MaxAgeMinutes > int(o.MaxAge/time.Minute) || minAge < 0 || maxAge < minAge || maxAge > o.MaxAge {
			return fmt.Errorf("OzBargain rule %q: ages must fit within the scanner maximum age", name)
		}
		for _, values := range [][]string{rule.Categories, rule.Merchants, rule.TitleContains, rule.TitleExcludes} {
			if len(values) > 32 {
				return fmt.Errorf("OzBargain rule %q: at most 32 values per selector", name)
			}
			for _, value := range values {
				if strings.TrimSpace(value) == "" || len(value) > 256 {
					return fmt.Errorf("OzBargain rule %q: selectors must be nonempty and <= 256 bytes", name)
				}
			}
		}
	}
	return nil
}

func (r Rule) ages(o Options) (time.Duration, time.Duration) {
	maxAge := o.MaxAge
	if r.MaxAgeMinutes > 0 {
		maxAge = time.Duration(r.MaxAgeMinutes) * time.Minute
	}
	return time.Duration(r.MinAgeMinutes) * time.Minute, maxAge
}
func (r Rule) matches(d Deal) bool {
	if len(r.Categories) > 0 {
		found := false
		for _, category := range r.Categories {
			found = found || strings.EqualFold(strings.TrimSpace(category), d.Category)
		}
		if !found {
			return false
		}
	}
	if len(r.Merchants) > 0 {
		found := false
		for _, merchant := range r.Merchants {
			found = found || matchesMerchant(d.Merchant, merchant)
		}
		if !found {
			return false
		}
	}
	title := strings.ToLower(d.Title)
	if len(r.TitleContains) > 0 {
		found := false
		for _, term := range r.TitleContains {
			found = found || strings.Contains(title, strings.ToLower(strings.TrimSpace(term)))
		}
		if !found {
			return false
		}
	}
	for _, term := range r.TitleExcludes {
		if strings.Contains(title, strings.ToLower(strings.TrimSpace(term))) {
			return false
		}
	}
	return true
}
func matchesMerchant(host, pattern string) bool {
	pattern = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(pattern)), "www.")
	return pattern != "" && (strings.EqualFold(host, pattern) || strings.HasSuffix(strings.ToLower(host), "."+pattern))
}

func qualify(db *gorm.DB, deal Deal, now time.Time, options Options) (string, error) {
	matches, err := evaluate(db, deal, now, options)
	if err != nil {
		return "", err
	}
	var reasons []string
	for _, match := range matches {
		if match.Name == "" {
			reasons = append(reasons, match.Reason)
		} else {
			reasons = append(reasons, match.Name+": "+match.Reason)
		}
	}
	return strings.Join(reasons, "\n"), nil
}

func evaluate(db *gorm.DB, deal Deal, now time.Time, options Options) ([]Match, error) {
	if len(options.Rules) == 0 {
		if !eligible(deal, now, options) {
			return nil, nil
		}
		reason, err := score(db, deal, int(now.Sub(deal.PublishedAt)/(15*time.Minute)), now, options)
		if err != nil {
			return nil, err
		}
		if reason == "" {
			return nil, nil
		}
		return []Match{{Reason: reason}}, nil
	}
	// Category selection belongs to each rule. Global store exclusions and status
	// gates still apply, including to universal rules.
	scoped := options
	scoped.Categories = nil
	if !available(deal, now, scoped, 0) {
		return nil, nil
	}
	var matches []Match
	for _, rule := range options.Rules {
		minAge, maxAge := rule.ages(options)
		age := now.Sub(deal.PublishedAt)
		if age < minAge || age > maxAge || !rule.matches(deal) {
			continue
		}
		if rule.Trigger == "momentum" {
			if !supportedVotes(deal, Options{}) {
				continue
			}
			assessment, err := assessMomentumRule(db, rule, deal, now, options)
			if err != nil {
				return nil, err
			}
			if assessment.Qualifies {
				matches = append(matches, Match{Name: strings.TrimSpace(rule.Name), Reason: assessment.reason()})
			}
			continue
		}
		scoped.MinVotes = rule.MinVotes
		if !supportedVotes(deal, scoped) {
			continue
		}
		reason := fmt.Sprintf("+%d / −%d · %s old", deal.Positive, deal.Negative, age.Round(time.Minute))
		if rule.Trigger == "percentile" {
			scoped.Percentile = options.Percentile
			if rule.Percentile > 0 {
				scoped.Percentile = rule.Percentile
			}
			var err error
			reason, err = score(db, deal, int(age/(15*time.Minute)), now, scoped)
			if err != nil {
				return nil, err
			}
			if reason == "" {
				continue
			}
		}
		matches = append(matches, Match{Name: strings.TrimSpace(rule.Name), Reason: reason})
	}
	return matches, nil
}

func assessMomentumRule(db *gorm.DB, rule Rule, deal Deal, now time.Time, options Options) (Momentum, error) {
	percentile := options.Percentile
	if rule.Percentile > 0 {
		percentile = rule.Percentile
	}
	return momentum(db, deal, now, options, percentile)
}
