package scanners

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	qry "dealscanner/internal/db/query"
	"dealscanner/internal/models"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestBuildCcNewestPageURL(t *testing.T) {
	urlStr := buildCcCatalogPageURL(ccCatalogSortNewest, 2)
	expected := "https://www.cashconverters.com.au/c3api/search/results?Sort=newest&page=2&query="
	if urlStr != expected {
		t.Errorf("buildCcCatalogPageURL(newest, 2) = %s; expected %s", urlStr, expected)
	}
}

func TestPlanDiscoveryPagesContinuesCatalogSweep(t *testing.T) {
	scanner := &CashConvertersScanner{}
	state := &models.CashConvertersScanState{TailNextPage: 412}

	pages := scanner.planDiscoveryPages(state)
	if len(pages) != ccTailPagesPerPass {
		t.Fatalf("planned %d pages; expected %d", len(pages), ccTailPagesPerPass)
	}

	firstCatalog := pages[0]
	if firstCatalog.sort != ccCatalogSortPrice || firstCatalog.page != 412 {
		t.Fatalf("first catalog page was planned as %+v", firstCatalog)
	}
}

func TestNormalizeCcCanonicalURL(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{
			input:    "/shop/item/023500607432",
			expected: "https://www.cashconverters.com.au/shop/item/023500607432",
		},
		{
			input:    "https://www.cashconverters.com.au/shop/item/023500607432?utm_source=google&ref=123",
			expected: "https://www.cashconverters.com.au/shop/item/023500607432",
		},
	}

	for _, tc := range tests {
		t.Run(tc.input, func(t *testing.T) {
			res := normalizeCcCanonicalURL(tc.input)
			if res != tc.expected {
				t.Errorf("normalizeCcCanonicalURL(%q) = %s; expected %s", tc.input, res, tc.expected)
			}
		})
	}
}

func TestExtractCcExternalID(t *testing.T) {
	item := CcApiProductItem{Url: "/shop/item/023500607432"}
	canonical := "https://www.cashconverters.com.au/shop/item/023500607432"

	idPtr := extractCcExternalID(item, canonical)
	if idPtr == nil || *idPtr != "023500607432" {
		t.Fatalf("expected external ID '023500607432', got %v", idPtr)
	}
}

func TestCashConvertersFilterMatcher(t *testing.T) {
	matcher := CashConvertersFilterMatcher{
		Required:     []string{"snapdragon", "laptop"},
		RequiredMode: "all_words",
		Excluded:     []string{"broken", "damaged"},
		ExcludedMode: "any_words",
		MinPrice:     floatPtr(100),
		MaxPrice:     floatPtr(1000),
	}

	// 1. Matches cleanly
	res1 := matcher.Match("Snapdragon X Laptop", "Awesome 16GB RAM model in great condition", 500)
	if !res1.Matched {
		t.Errorf("expected clean match, got reject reason: %v", res1.RejectReason)
	}

	// 2. Fails missing phrase
	res2 := matcher.Match("Intel Core i7 Laptop", "Fast laptop", 500)
	if res2.Matched || res2.RejectReason == nil || *res2.RejectReason != "MissingRequiredPhrase" {
		t.Errorf("expected MissingRequiredPhrase, got %v", res2)
	}

	// 3. Fails excluded phrase
	res3 := matcher.Match("Snapdragon X Laptop", "Broken screen, for parts", 500)
	if res3.Matched || res3.RejectReason == nil || *res3.RejectReason != "ExcludedPhrase" {
		t.Errorf("expected ExcludedPhrase, got %v", res3)
	}

	// 4. Fails price range
	res4 := matcher.Match("Snapdragon X Laptop", "Good condition", 50)
	if res4.Matched || res4.RejectReason == nil || *res4.RejectReason != "BelowMinPrice" {
		t.Errorf("expected BelowMinPrice, got %v", res4)
	}
}

func TestCashConvertersPhraseMatchingCanUseWordsOrLetterSequences(t *testing.T) {
	searchable := "programming laptop with 16gb ram"

	if phrasesMatch(searchable, []string{"ram"}, "all_words") == false {
		t.Fatal("expected standalone word ram to match")
	}
	if phrasesMatch(searchable, []string{"gram"}, "all_words") {
		t.Fatal("did not expect gram inside programming to match as a whole word")
	}
	if !phrasesMatch(searchable, []string{"gram"}, "all_substring") {
		t.Fatal("expected gram to match as a letter sequence")
	}
	if !phrasesMatch("geforce rtx 4060-ti", []string{"rtx 4060"}, "all_words") {
		t.Fatal("expected a whole multi-word phrase followed by punctuation to match")
	}
}

func floatPtr(f float64) *float64 {
	return &f
}

func TestParseCcPrice(t *testing.T) {
	tests := []struct {
		input    string
		expected float64
	}{
		{"$123.45", 123.45},
		{"Price: $10.00", 10.00},
		{"15.5", 15.5},
		{"invalid", 0},
	}

	for _, tc := range tests {
		t.Run(tc.input, func(t *testing.T) {
			val := parseCcPrice(tc.input)
			diff := val - tc.expected
			if diff < 0 {
				diff = -diff
			}
			if diff > 0.001 {
				t.Errorf("parseCcPrice(%q) = %f; expected %f", tc.input, val, tc.expected)
			}
		})
	}
}

func TestParseCcShipping(t *testing.T) {
	tests := []struct {
		input    string
		expected float64
	}{
		{"FREE", 0},
		{"Free postage", 0},
		{"$5.00", 5.00},
		{"invalid", 0},
	}

	for _, tc := range tests {
		t.Run(tc.input, func(t *testing.T) {
			val := parseCcShipping(tc.input)
			diff := val - tc.expected
			if diff < 0 {
				diff = -diff
			}
			if diff > 0.001 {
				t.Errorf("parseCcShipping(%q) = %f; expected %f", tc.input, val, tc.expected)
			}
		})
	}
}

func TestParsePhrases(t *testing.T) {
	tests := []struct {
		input    string
		expected []string
	}{
		{" xbox, Series X ,, Controller ", []string{"xbox", "series x", "controller"}},
		{"a, b, c", []string{"a", "b", "c"}},
		{"", nil},
	}

	for _, tc := range tests {
		t.Run(tc.input, func(t *testing.T) {
			res := parsePhrases(tc.input)
			if len(res) == 0 && len(tc.expected) == 0 {
				return
			}
			if !reflect.DeepEqual(res, tc.expected) {
				t.Errorf("parsePhrases(%q) = %v; expected %v", tc.input, res, tc.expected)
			}
		})
	}
}

func TestCashConvertersFullScannerLoopWithMockHTTP(t *testing.T) {
	gdb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open memory db: %v", err)
	}

	err = gdb.AutoMigrate(
		&models.SearchQuery{},
		&models.UserQuery{},
		&models.CashConverters{},
		&models.CashConvertersFilter{},
		&models.Globals{},
		&models.Listing{},
		&models.ListingObservation{},
		&models.QueryListingState{},
		&models.CashConvertersScanState{},
		&models.CashConvertersListingMeta{},
		&models.CashConvertersDetailJob{},
		&models.CashConvertersSearchDoc{},
		&models.CashConvertersDeletedListing{},
	)
	if err != nil {
		t.Fatalf("auto migrate: %v", err)
	}

	dbClient := qry.Use(gdb)

	if err := gdb.Create(&models.Globals{ID: "1", CashConverters: true}).Error; err != nil {
		t.Fatalf("create globals: %v", err)
	}

	ctx := context.Background()
	_, err = dbClient.CreateCashConvertersQuery(ctx, false, qry.CashConvertersQueryInput{
		Url:             "snapdragon",
		RequiredPhrases: "snapdragon",
		MaxPrice:        floatPtr(800),
	})
	if err != nil {
		t.Fatalf("create query: %v", err)
	}

	// Mock server handling search results API and detail page fetches
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/c3api/search/results" {
			page := r.URL.Query().Get("page")
			w.Header().Set("Content-Type", "application/json")
			if page == "1" {
				fmt.Fprint(w, `{
					"WasSuccessful": true,
					"Value": {
						"ProductList": {
							"ProductListItems": [
								{
									"Title": "Snapdragon Laptop",
									"Sp": "$500.00",
									"ShippingCost": "$10.00",
									"AbsoluteImageUrl": "https://example.com/item1.jpg",
									"Url": "/shop/item/023500607432"
								}
							]
						}
					}
				}`)
			} else {
				fmt.Fprint(w, `{
					"WasSuccessful": true,
					"Value": {
						"ProductList": {
							"ProductListItems": []
						}
					}
				}`)
			}
			return
		}

		if r.URL.Path == "/shop/item/023500607432" {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<html>
				<head>
					<title>Snapdragon Laptop</title>
					<meta name="description" content="Features Qualcomm Snapdragon X Plus 16GB RAM">
				</head>
				<body>
					<h1 class="product-title">Snapdragon Laptop</h1>
				</body>
			</html>`)
			return
		}

		http.NotFound(w, r)
	}))
	defer server.Close()

	scanner := NewCashConvertersScanner(dbClient)
	scanner.baseURL = server.URL

	// Run scan pass 1
	notifs, err := scanner.Scan(ctx)
	if err != nil {
		t.Fatalf("scanner.Scan failed: %v", err)
	}

	// Verify listing persisted
	var lst models.Listing
	listingID := qry.StableListingId("cashConverters", "https://www.cashconverters.com.au/shop/item/023500607432")
	if err := gdb.Where("id = ?", listingID).First(&lst).Error; err != nil {
		t.Fatalf("expected listing %s to be persisted, error: %v", listingID, err)
	}

	if lst.Title != "Snapdragon Laptop" {
		t.Errorf("expected title 'Snapdragon Laptop', got %s", lst.Title)
	}

	// Verify search doc updated with description
	var searchDoc models.CashConvertersSearchDoc
	if err := gdb.Where("listingId = ?", listingID).First(&searchDoc).Error; err != nil {
		t.Fatalf("expected search doc for %s, error: %v", listingID, err)
	}

	if searchDoc.Description == "" {
		t.Errorf("expected description to be enriched from detail job")
	}

	// Verify notifications generated
	if len(notifs) != 1 {
		t.Fatalf("expected 1 notification generated for snapdragon laptop, got %d", len(notifs))
	}
}

func TestCashConvertersScannerAPIErrorResilience(t *testing.T) {
	gdb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open memory db: %v", err)
	}

	_ = gdb.AutoMigrate(
		&models.SearchQuery{},
		&models.UserQuery{},
		&models.CashConverters{},
		&models.CashConvertersFilter{},
		&models.Globals{},
		&models.Listing{},
		&models.ListingObservation{},
		&models.QueryListingState{},
		&models.CashConvertersScanState{},
		&models.CashConvertersListingMeta{},
		&models.CashConvertersDetailJob{},
		&models.CashConvertersSearchDoc{},
		&models.CashConvertersDeletedListing{},
	)

	dbClient := qry.Use(gdb)
	_ = gdb.Create(&models.Globals{ID: "1", CashConverters: true})

	// Server returning 500 internal server error
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "internal error", http.StatusInternalServerError)
	}))
	defer server.Close()

	scanner := NewCashConvertersScanner(dbClient)
	scanner.baseURL = server.URL

	ctx := context.Background()
	_, err = scanner.Scan(ctx)
	if err != nil {
		t.Fatalf("expected scanner to handle HTTP 500 error gracefully without crashing, got: %v", err)
	}

	state, err := dbClient.GetCashConvertersScanState(ctx)
	if err != nil {
		t.Fatalf("get scan state: %v", err)
	}

	if state.LastError == nil {
		t.Errorf("expected state.LastError to record API error")
	}
}

func TestCashConvertersResumesMissingMarkAfterCheckpointedSweep(t *testing.T) {
	db, err := models.Open("file:"+filepath.Join(t.TempDir(), "resume.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pool.Close(); err != nil {
			t.Error(err)
		}
	})
	client := qry.Use(db)
	if err := client.UpdateGlobals(context.Background(), &models.Globals{ID: "1", CashConverters: true}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	// Sweep completion was checkpointed by a previous invocation, but its missing
	// detection never finished. This invocation does not complete another sweep.
	state, err := client.GetCashConvertersScanState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	state.CurrentSweepID = 2
	state.LastSweepCompletedAt = &now
	if err := client.UpdateCashConvertersScanState(context.Background(), state); err != nil {
		t.Fatal(err)
	}
	for _, model := range []interface{}{
		&models.Listing{ID: "old", Source: "cashConverters", Title: "Old", CanonicalUrl: "https://example.test/old", FirstSeenAt: now, LastSeenAt: now},
		&models.CashConvertersListingMeta{ListingID: "old", LastSeenSweepID: 0, SourceStatus: "available", MissingVerificationCount: 1, UpdatedAt: now},
		&models.CashConvertersSearchDoc{ListingID: "old", Title: "Old", CanonicalURL: "https://example.test/old", Availability: "available", SourceStatus: "available", UpdatedAt: now},
	} {
		if err := db.Create(model).Error; err != nil {
			t.Fatal(err)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "catalogue temporarily unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	scanner := NewCashConvertersScanner(client)
	scanner.baseURL = server.URL
	if _, err := scanner.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"CashConvertersListingMeta", "CashConvertersSearchDoc"} {
		var count int64
		if err := db.Table(table).Where("listingId='old' AND sourceStatus='suspected_missing'").Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Fatalf("%s: unfinished missing detection was not resumed", table)
		}
	}
}

func TestFetchCcDetailPageAvailabilityIgnoresBodySoldSubstrings(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/shop/item/023500600001":
			fmt.Fprint(w, `<html>
				<head>
					<meta name="description" content="Sold as is with original charger, accessories sold separately">
				</head>
				<body>
					<h1 class="product-title">Nintendo Switch</h1>
					<p class="product-description">Sold as is in working order.</p>
					<button type="submit">Add to Cart</button>
					<script>var labels = { sold: "This item is sold" };</script>
				</body>
			</html>`)
		case "/shop/item/023500600002":
			fmt.Fprint(w, `<html>
				<head>
					<meta property="product:availability" content="OutOfStock">
				</head>
				<body>
					<h1 class="product-title">PlayStation 5</h1>
				</body>
			</html>`)
		case "/shop/item/023500600003":
			fmt.Fprint(w, `<html>
				<body>
					<h1 class="product-title">Xbox Series X</h1>
					<div class="product-detail__status">Sold</div>
				</body>
			</html>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	scanner := NewCashConvertersScanner(nil)
	scanner.baseURL = server.URL

	res1, err := scanner.fetchCcDetailPage(context.Background(), "https://www.cashconverters.com.au/shop/item/023500600001")
	if err != nil {
		t.Fatalf("fetch live item: %v", err)
	}
	if res1.Availability != "available" || res1.IsMissing {
		t.Fatalf("expected live item with 'sold as is' text to remain available, got availability=%q isMissing=%t", res1.Availability, res1.IsMissing)
	}

	res2, err := scanner.fetchCcDetailPage(context.Background(), "https://www.cashconverters.com.au/shop/item/023500600002")
	if err != nil {
		t.Fatalf("fetch out-of-stock item: %v", err)
	}
	if res2.Availability != "unavailable" || !res2.IsMissing {
		t.Fatalf("expected OutOfStock meta item to be unavailable, got availability=%q isMissing=%t", res2.Availability, res2.IsMissing)
	}

	res3, err := scanner.fetchCcDetailPage(context.Background(), "https://www.cashconverters.com.au/shop/item/023500600003")
	if err != nil {
		t.Fatalf("fetch sold-status item: %v", err)
	}
	if res3.Availability != "unavailable" || !res3.IsMissing {
		t.Fatalf("expected explicit Sold status item to be unavailable, got availability=%q isMissing=%t", res3.Availability, res3.IsMissing)
	}
}

func TestCashConvertersHeadScanContinuesWhenPageHasMixedNewAndSeenItems(t *testing.T) {
	gdb, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "head.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	if err := gdb.AutoMigrate(
		&models.SearchQuery{},
		&models.UserQuery{},
		&models.CashConverters{},
		&models.CashConvertersFilter{},
		&models.Globals{},
		&models.Listing{},
		&models.ListingObservation{},
		&models.QueryListingState{},
		&models.CashConvertersScanState{},
		&models.CashConvertersListingMeta{},
		&models.CashConvertersDetailJob{},
		&models.CashConvertersSearchDoc{},
		&models.CashConvertersDeletedListing{},
	); err != nil {
		t.Fatalf("auto migrate: %v", err)
	}

	dbClient := qry.Use(gdb)
	ctx := context.Background()
	if err := gdb.Create(&models.Globals{ID: "1", CashConverters: true}).Error; err != nil {
		t.Fatalf("create globals: %v", err)
	}

	// Pre-seed one item that will also appear on newest page 1.
	if _, err := dbClient.UpsertCashConvertersSummaries(ctx, []qry.CashConvertersDiscoveredSummary{{
		CanonicalURL: "https://www.cashconverters.com.au/shop/item/023500700001",
		Title:        "Already Seen Item",
		Price:        100,
		TotalPrice:   100,
	}}, 1, 1, time.Now().UTC()); err != nil {
		t.Fatalf("seed seen item: %v", err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/c3api/search/results" {
			w.Header().Set("Content-Type", "application/json")
			sort := r.URL.Query().Get("Sort")
			page := r.URL.Query().Get("page")
			if sort == "newest" && page == "1" {
				fmt.Fprint(w, `{"WasSuccessful":true,"Value":{"ProductList":{"ProductListItemCount":100,"ProductListItems":[
					{"Title":"Already Seen Item","Sp":"$100.00","ShippingCost":"FREE","Url":"/shop/item/023500700001"},
					{"Title":"New Page 1 Item","Sp":"$120.00","ShippingCost":"FREE","Url":"/shop/item/023500700002"}
				]}}}`)
				return
			}
			if sort == "newest" && page == "2" {
				fmt.Fprint(w, `{"WasSuccessful":true,"Value":{"ProductList":{"ProductListItemCount":100,"ProductListItems":[
					{"Title":"New Page 2 Item","Sp":"$130.00","ShippingCost":"FREE","Url":"/shop/item/023500700003"}
				]}}}`)
				return
			}
			fmt.Fprint(w, `{"WasSuccessful":true,"Value":{"ProductList":{"ProductListItemCount":100,"ProductListItems":[]}}}`)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<html><body><h1>Item</h1><button>Add to Cart</button></body></html>`)
	}))
	defer server.Close()

	scanner := NewCashConvertersScanner(dbClient)
	scanner.baseURL = server.URL
	if _, err := scanner.Scan(ctx); err != nil {
		t.Fatalf("scanner.Scan: %v", err)
	}

	page2ID := qry.StableListingId("cashConverters", "https://www.cashconverters.com.au/shop/item/023500700003")
	var listing models.Listing
	if err := gdb.Where("id = ?", page2ID).First(&listing).Error; err != nil {
		t.Fatalf("expected head scan to continue past mixed page 1 and discover page 2 item: %v", err)
	}
}

func TestCashConvertersTruncatedTailSweepDoesNotIncrementSweepID(t *testing.T) {
	gdb, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "truncated.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	if err := gdb.AutoMigrate(
		&models.SearchQuery{},
		&models.UserQuery{},
		&models.CashConverters{},
		&models.CashConvertersFilter{},
		&models.Globals{},
		&models.Listing{},
		&models.ListingObservation{},
		&models.QueryListingState{},
		&models.CashConvertersScanState{},
		&models.CashConvertersListingMeta{},
		&models.CashConvertersDetailJob{},
		&models.CashConvertersSearchDoc{},
		&models.CashConvertersDeletedListing{},
	); err != nil {
		t.Fatalf("auto migrate: %v", err)
	}

	dbClient := qry.Use(gdb)
	ctx := context.Background()
	if err := gdb.Create(&models.Globals{ID: "1", CashConverters: true}).Error; err != nil {
		t.Fatalf("create globals: %v", err)
	}

	// API reports 1000 total items (42 pages) but returns empty pages early (simulating pagination cap).
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"WasSuccessful":true,"Value":{"ProductList":{"ProductListItemCount":1000,"ProductListItems":[]}}}`)
	}))
	defer server.Close()

	scanner := NewCashConvertersScanner(dbClient)
	scanner.baseURL = server.URL
	if _, err := scanner.Scan(ctx); err != nil {
		t.Fatalf("scanner.Scan: %v", err)
	}

	state, err := dbClient.GetCashConvertersScanState(ctx)
	if err != nil {
		t.Fatalf("get scan state: %v", err)
	}
	if state.CurrentSweepID != 1 {
		t.Fatalf("expected truncated sweep not to increment CurrentSweepID, got %d", state.CurrentSweepID)
	}
	if state.TailNextPage != 1 {
		t.Fatalf("expected truncated sweep to reset TailNextPage to 1, got %d", state.TailNextPage)
	}
}
