package config

import (
	"bufio"
	"os"
	"strconv"
	"strings"
)

type OzBargainConfig struct {
	RulesFile       string
	Enabled         bool
	Notify          bool
	ChannelID       string
	RoleID          string
	DatabasePath    string
	IntervalSeconds int
	FeedPages       int
	Percentile      int
	MinSamples      int
	MaxAgeMinutes   int
	HistoryDays     int
	Categories      []string
	ExcludedStores  []string
}

type SkinMarketsConfig struct {
	Enabled           []string
	RulesFile         string
	DatabasePath      string
	Notify            bool
	ChannelID         string
	RoleID            string
	PollSeconds       int
	CSFloatKey        string
	DMarketPublicKey  string
	DMarketPrivateKey string
	SkinBaronKey      string
}

type Config struct {
	SkinMarkets              SkinMarketsConfig
	OzBargain                OzBargainConfig
	ApiHost                  string
	ApiPort                  int
	ApiSecret                string
	DatabaseUrl              string
	TursoDatabaseUrl         string
	TursoAuthToken           string
	ScheduledMode            bool
	ScheduledDurationMs      int
	EnableTestingApi         bool
	RetentionEnabled         bool
	RetentionPruneHours      int
	RetentionObservationDays int
	RetentionListingDays     int
	RetentionTtlDays         int
	// DiskMinFreeMB is the free space the database volume must keep. Below it,
	// between-pass maintenance prunes and reclaims space, and scan passes are skipped.
	DiskMinFreeMB int

	// Discord / Globals defaults
	BotClientId    string
	DiscordGuildId string
	DiscordToken   string

	// Feature flags / Channels
	CashConverters          bool
	CashConvertersChannelId string
	CashConvertersRoleId    string
	CommandPermissionRoleId string
	CsChannelId             string
	CsItems                 bool
	CsMarketChannelId       string
	CsMarketRoleId          string
	CsRoleId                string
	Ebay                    bool
	EbayChannelId           string
	EbayRoleId              string
	ErrorChannelId          string
	VerboseLogChannelId     string
	Gumtree                 bool
	GumtreeChannelId        string
	GumtreeRoleId           string
	Salvos                  bool
	SalvosChannelId         string
	SalvosRoleId            string
	SteamQuery              bool
	SteamQueryChannelId     string
	SteamQueryRoleId        string
}

// LoadEnv loads environment variables from a .env file relative to the working directory.
func LoadEnv(filepath string) {
	file, err := os.Open(filepath)
	if err != nil {
		return // Ignore if file doesn't exist
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		val := strings.TrimSpace(parts[1])
		// Strip quotes if any
		if (strings.HasPrefix(val, "\"") && strings.HasSuffix(val, "\"")) ||
			(strings.HasPrefix(val, "'") && strings.HasSuffix(val, "'")) {
			val = val[1 : len(val)-1]
		}
		if os.Getenv(key) == "" {
			os.Setenv(key, val)
		}
	}
}

func getEnv(key, defaultValue string) string {
	if val := os.Getenv(key); val != "" {
		return val
	}
	return defaultValue
}

func getEnvBool(key string, defaultValue bool) bool {
	val := os.Getenv(key)
	if val == "" {
		return defaultValue
	}
	val = strings.ToLower(strings.TrimSpace(val))
	return val == "true" || val == "1" || val == "yes" || val == "on"
}

func getEnvInt(key string, defaultValue int) int {
	val := os.Getenv(key)
	if val == "" {
		return defaultValue
	}
	parsed, err := strconv.Atoi(strings.TrimSpace(val))
	if err != nil {
		return defaultValue
	}
	return parsed
}

func getEnvList(key string) []string {
	var values []string
	for _, value := range strings.Split(os.Getenv(key), ",") {
		if value = strings.TrimSpace(value); value != "" {
			values = append(values, value)
		}
	}
	return values
}

func LoadConfig() *Config {
	// Load the single project-level environment file.
	LoadEnv(".env")

	return &Config{
		SkinMarkets: SkinMarketsConfig{
			Enabled: getEnvList("SKIN_MARKETS"), RulesFile: os.Getenv("SKIN_MARKETS_RULES_FILE"), DatabasePath: os.Getenv("SKIN_MARKETS_DATABASE_PATH"),
			Notify: getEnvBool("SKIN_MARKETS_NOTIFY", false), ChannelID: getEnv("SKIN_MARKETS_CHANNEL_ID", getEnv("CS_MARKET_CHANNEL_ID", os.Getenv("CS_CHANNEL_ID"))),
			RoleID: getEnv("SKIN_MARKETS_ROLE_ID", getEnv("CS_MARKET_ROLE_ID", os.Getenv("CS_ROLE_ID"))), PollSeconds: getEnvInt("SKIN_MARKETS_POLL_SECONDS", 60),
			CSFloatKey: os.Getenv("CSFLOAT_API_KEY"), DMarketPublicKey: os.Getenv("DMARKET_PUBLIC_KEY"), DMarketPrivateKey: os.Getenv("DMARKET_PRIVATE_KEY"), SkinBaronKey: os.Getenv("SKINBARON_API_KEY"),
		},
		OzBargain: OzBargainConfig{
			RulesFile: os.Getenv("OZBARGAIN_RULES_FILE"),
			Enabled:   getEnvBool("OZBARGAIN", false), Notify: getEnvBool("OZBARGAIN_NOTIFY", false),
			ChannelID: os.Getenv("OZBARGAIN_CHANNEL_ID"), RoleID: os.Getenv("OZBARGAIN_ROLE_ID"), DatabasePath: os.Getenv("OZBARGAIN_DATABASE_PATH"),
			IntervalSeconds: getEnvInt("OZBARGAIN_POLL_SECONDS", 60), FeedPages: getEnvInt("OZBARGAIN_FEED_PAGES", 3),
			Percentile: getEnvInt("OZBARGAIN_PERCENTILE", 90), MinSamples: getEnvInt("OZBARGAIN_MIN_SAMPLES", 20),
			MaxAgeMinutes: getEnvInt("OZBARGAIN_MAX_AGE_MINUTES", 1440), HistoryDays: getEnvInt("OZBARGAIN_HISTORY_DAYS", 28),
			Categories: getEnvList("OZBARGAIN_CATEGORIES"), ExcludedStores: getEnvList("OZBARGAIN_EXCLUDED_STORES"),
		},
		ApiHost:                  getEnv("API_HOST", "0.0.0.0"),
		ApiPort:                  getEnvInt("API_PORT", getEnvInt("PORT", 3000)),
		ApiSecret:                os.Getenv("API_SECRET"),
		DatabaseUrl:              os.Getenv("DATABASE_URL"),
		TursoDatabaseUrl:         os.Getenv("TURSO_DATABASE_URL"),
		TursoAuthToken:           os.Getenv("TURSO_AUTH_TOKEN"),
		ScheduledMode:            getEnvBool("SCHEDULED_SCANNER_MODE", false),
		ScheduledDurationMs:      getEnvInt("SCHEDULED_SCANNER_DURATION_MS", 300000),
		EnableTestingApi:         getEnvBool("ENABLE_TESTING_API", true),
		RetentionEnabled:         getEnvBool("RETENTION_ENABLED", true),
		RetentionPruneHours:      getEnvInt("RETENTION_PRUNE_INTERVAL_HOURS", 24),
		RetentionObservationDays: getEnvInt("RETENTION_OBSERVATION_DAYS", 7),
		RetentionListingDays:     getEnvInt("RETENTION_LISTING_DAYS", 7),
		RetentionTtlDays:         getEnvInt("RETENTION_TTL_DAYS", 7),
		DiskMinFreeMB:            getEnvInt("DISK_MIN_FREE_MB", 2048),

		BotClientId:    os.Getenv("BOT_CLIENT_ID"),
		DiscordGuildId: os.Getenv("DISCORD_GUILD_ID"),
		DiscordToken:   os.Getenv("DISCORD_TOKEN"),

		CashConverters:          getEnvBool("CASH_CONVERTERS", false),
		CashConvertersChannelId: os.Getenv("CASH_CONVERTERS_CHANNEL_ID"),
		CashConvertersRoleId:    os.Getenv("CASH_CONVERTERS_ROLE_ID"),
		CommandPermissionRoleId: os.Getenv("COMMAND_PERMISSION_ROLE_ID"),
		CsChannelId:             os.Getenv("CS_CHANNEL_ID"),
		CsItems:                 getEnvBool("CS_ITEMS", false),
		CsMarketChannelId:       os.Getenv("CS_MARKET_CHANNEL_ID"),
		CsMarketRoleId:          os.Getenv("CS_MARKET_ROLE_ID"),
		CsRoleId:                os.Getenv("CS_ROLE_ID"),
		Ebay:                    getEnvBool("EBAY", false),
		EbayChannelId:           os.Getenv("EBAY_CHANNEL_ID"),
		EbayRoleId:              os.Getenv("EBAY_ROLE_ID"),
		ErrorChannelId:          os.Getenv("ERROR_CHANNEL_ID"),
		VerboseLogChannelId:     os.Getenv("VERBOSE_LOG_CHANNEL_ID"),
		Gumtree:                 getEnvBool("GUMTREE", false),
		GumtreeChannelId:        os.Getenv("GUMTREE_CHANNEL_ID"),
		GumtreeRoleId:           os.Getenv("GUMTREE_ROLE_ID"),
		Salvos:                  getEnvBool("SALVOS", false),
		SalvosChannelId:         os.Getenv("SALVOS_CHANNEL_ID"),
		SalvosRoleId:            os.Getenv("SALVOS_ROLE_ID"),
		SteamQuery:              getEnvBool("STEAM_QUERY", false),
		SteamQueryChannelId:     os.Getenv("STEAM_QUERY_CHANNEL_ID"),
		SteamQueryRoleId:        os.Getenv("STEAM_QUERY_ROLE_ID"),
	}
}
