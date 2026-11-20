package config

import "testing"

func TestOzBargainConfiguration(t *testing.T) {
	for _, key := range []string{"OZBARGAIN_RULES_FILE", "OZBARGAIN", "OZBARGAIN_NOTIFY", "OZBARGAIN_CHANNEL_ID", "OZBARGAIN_ROLE_ID", "OZBARGAIN_POLL_SECONDS", "OZBARGAIN_FEED_PAGES", "OZBARGAIN_MIN_VOTES", "OZBARGAIN_PERCENTILE", "OZBARGAIN_MIN_SAMPLES", "OZBARGAIN_MAX_AGE_MINUTES", "OZBARGAIN_HISTORY_DAYS", "OZBARGAIN_CATEGORIES", "OZBARGAIN_EXCLUDED_STORES"} {
		t.Setenv(key, "")
	}
	cfg := LoadConfig().OzBargain
	if cfg.Enabled || cfg.Notify || cfg.IntervalSeconds != 60 || cfg.Percentile != 90 {
		t.Fatalf("unsafe defaults: %+v", cfg)
	}
	t.Setenv("OZBARGAIN_RULES_FILE", "/persistent/ozbargain-rules.json")
	t.Setenv("OZBARGAIN", "true")
	t.Setenv("OZBARGAIN_CHANNEL_ID", "123")
	t.Setenv("OZBARGAIN_CATEGORIES", "Computing, Gaming, ")
	cfg = LoadConfig().OzBargain
	if cfg.RulesFile != "/persistent/ozbargain-rules.json" || !cfg.Enabled || cfg.Notify || cfg.ChannelID != "123" || len(cfg.Categories) != 2 || cfg.Categories[1] != "Gaming" {
		t.Fatalf("configuration not loaded: %+v", cfg)
	}
}
