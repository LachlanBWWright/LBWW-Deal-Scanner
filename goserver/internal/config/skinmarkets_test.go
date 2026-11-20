package config

import "testing"

func TestSkinMarketConfiguration(t *testing.T) {
	for _, key := range []string{"SKIN_MARKETS", "SKIN_MARKETS_NOTIFY", "SKIN_MARKETS_CHANNEL_ID", "SKIN_MARKETS_ROLE_ID", "SKIN_MARKETS_RULES_FILE", "SKIN_MARKETS_DATABASE_PATH", "SKIN_MARKETS_POLL_SECONDS", "CSFLOAT_API_KEY", "DMARKET_PUBLIC_KEY", "DMARKET_PRIVATE_KEY", "SKINBARON_API_KEY", "CS_MARKET_CHANNEL_ID", "CS_MARKET_ROLE_ID", "CS_CHANNEL_ID", "CS_ROLE_ID"} {
		t.Setenv(key, "")
	}
	c := LoadConfig().SkinMarkets
	if len(c.Enabled) != 0 || c.Notify || c.PollSeconds != 60 {
		t.Fatal("market worker enabled by default")
	}
	t.Setenv("SKIN_MARKETS", "skinport, csfloat, dmarket, skinbaron")
	t.Setenv("CS_MARKET_CHANNEL_ID", "shared-channel")
	t.Setenv("CS_MARKET_ROLE_ID", "shared-role")
	t.Setenv("SKIN_MARKETS_RULES_FILE", "/persistent/rules.json")
	t.Setenv("CSFLOAT_API_KEY", "test-secret")
	c = LoadConfig().SkinMarkets
	if len(c.Enabled) != 4 || c.ChannelID != "shared-channel" || c.RoleID != "shared-role" || c.RulesFile != "/persistent/rules.json" || c.CSFloatKey != "test-secret" {
		t.Fatal("market configuration/fallback not loaded")
	}
	t.Setenv("SKIN_MARKETS_CHANNEL_ID", "dedicated-channel")
	if LoadConfig().SkinMarkets.ChannelID != "dedicated-channel" {
		t.Fatal("dedicated channel did not override fallback")
	}
}
