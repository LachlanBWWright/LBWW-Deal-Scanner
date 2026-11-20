package discord

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"dealscanner/internal/db/query"
	"dealscanner/internal/models"
	"github.com/bwmarrin/discordgo"
)

func TestCommandPermissionsFailClosed(t *testing.T) {
	for _, test := range []struct {
		name    string
		globals *models.Globals
		err     error
		member  *discordgo.Member
		allow   bool
	}{
		{name: "read failed", globals: &models.Globals{}, err: errors.New("unavailable")},
		{name: "missing settings"},
		{name: "explicit unrestricted", globals: &models.Globals{}, allow: true},
		{name: "missing member", globals: &models.Globals{CommandPermissionRoleId: "admin"}},
		{name: "wrong role", globals: &models.Globals{CommandPermissionRoleId: "admin"}, member: &discordgo.Member{Roles: []string{"viewer"}}},
		{name: "authorized", globals: &models.Globals{CommandPermissionRoleId: "admin"}, member: &discordgo.Member{Roles: []string{"admin"}}, allow: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := checkCommandPermission(test.globals, test.err, test.member)
			if (err == nil) != test.allow {
				t.Fatalf("allow=%v error=%v", test.allow, err)
			}
		})
	}
}

func TestAgentImportRejectsExportAndWrongSiteFields(t *testing.T) {
	base := `{"format":"dealscanner.query-changes","version":1,"changes":[{"operation":"create","query":{"type":"ebay","url":"https://www.ebay.com.au/item","maxPrice":25,"dmOnly":true}}]}`
	for _, field := range []string{`"id":"exported"`, `"queryId":"exported"`, `"lastPrice":10`, `"requiredInDescription":"legacy"`, `"maxFloat":0.1`, `"minPrice":1`} {
		input := strings.Replace(base, `"maxPrice":25`, `"maxPrice":25,`+field, 1)
		if _, err := parseAgentChanges(input); err == nil {
			t.Fatalf("accepted irrelevant field %s", field)
		}
	}
	if _, err := parseAgentChanges(strings.Repeat(" ", maxAgentImportBytes+1)); err == nil {
		t.Fatal("oversized pasted JSON accepted")
	}
}

func TestAgentPreviewShowsFieldsIdentityRationaleAndRouting(t *testing.T) {
	url := "https://www.ebay.com.au/item"
	oldPrice, newPrice := 25.0, 30.0
	old := query.QueryItem{QueryId: "query-123", Type: "ebay", Url: &url, MaxPrice: &oldPrice, DmOnly: true}
	change := agentChange{Operation: "update", QueryID: old.QueryId, Query: agentInputFromItem(old), Rationale: "Sold comparable evidence"}
	change.Query.DmOnly = false
	change.Query.MaxPrice = &newPrice
	review, err := agentChangeReview(change, old)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"query-123", "25 → 30", "true → false", "PUBLIC CHANNEL", "Sold comparable evidence"} {
		if !strings.Contains(review, expected) {
			t.Fatalf("missing %q in %s", expected, review)
		}
	}
}

type attachmentTransport struct {
	respond func(*http.Request) (*http.Response, error)
}

func (transport attachmentTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return transport.respond(request)
}

func TestAgentAttachmentImportsAreBoundedAndRestricted(t *testing.T) {
	attachment := &discordgo.MessageAttachment{ID: "file", Filename: "changes.json", URL: "https://cdn.discordapp.com/attachments/channel/file/changes.json", Size: 2}
	resolved := &discordgo.ApplicationCommandInteractionDataResolved{Attachments: map[string]*discordgo.MessageAttachment{"file": attachment}}
	options := map[string]*discordgo.ApplicationCommandInteractionDataOption{"file": {Type: discordgo.ApplicationCommandOptionAttachment, Value: "file"}}
	requests := 0
	body := "{}"
	status := http.StatusOK
	client := &http.Client{Transport: attachmentTransport{respond: func(request *http.Request) (*http.Response, error) {
		requests++
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header), Request: request}, nil
	}}}
	input, err := loadAgentImport(context.Background(), resolved, options, client)
	if err != nil || input != "{}" {
		t.Fatalf("input=%q error=%v", input, err)
	}
	options["json"] = &discordgo.ApplicationCommandInteractionDataOption{Type: discordgo.ApplicationCommandOptionString, Value: "{}"}
	if _, err := loadAgentImport(context.Background(), resolved, options, client); err == nil {
		t.Fatal("ambiguous input accepted")
	}
	delete(options, "json")
	for _, location := range []string{"http://cdn.discordapp.com/attachments/a", "https://localhost/attachments/a", "https://cdn.discordapp.com:443/attachments/a", "https://cdn.discordapp.com/elsewhere"} {
		attachment.URL = location
		before := requests
		if _, err := loadAgentImport(context.Background(), resolved, options, client); err == nil {
			t.Fatalf("accepted URL %s", location)
		}
		if requests != before {
			t.Fatal("untrusted URL requested")
		}
	}
	attachment.URL = "https://cdn.discordapp.com/attachments/a"
	body = strings.Repeat("x", maxAgentImportBytes+1)
	if _, err := loadAgentImport(context.Background(), resolved, options, client); err == nil {
		t.Fatal("oversized body accepted")
	}
	attachment.Size = maxAgentImportBytes + 1
	before := requests
	if _, err := loadAgentImport(context.Background(), resolved, options, client); err == nil {
		t.Fatal("oversized declared attachment accepted")
	}
	if requests != before {
		t.Fatal("oversized attachment fetched")
	}
	attachment.Size = 2
	body = "{}"
	status = http.StatusForbidden
	if _, err := loadAgentImport(context.Background(), resolved, options, client); err == nil {
		t.Fatal("HTTP failure accepted")
	}
}

func TestAgentSiteSchemasAndEditableRoundTrips(t *testing.T) {
	for _, settings := range []string{
		`{"type":"ebay","dmOnly":true,"url":"https://www.ebay.com.au/item","maxPrice":25}`,
		`{"type":"gumtree","dmOnly":true,"url":"https://www.gumtree.com.au/item","maxPrice":25}`,
		`{"type":"salvos","dmOnly":true,"name":"switch","minPrice":5,"maxPrice":25}`,
		`{"type":"steamMarket","dmOnly":true,"name":"item","maxPrice":25}`,
		`{"type":"csMarket","dmOnly":true,"url":"https://steamcommunity.com/market/listings/730/item","maxPrice":25,"maxFloat":0.1}`,
		`{"type":"csTradeBot","dmOnly":true,"name":"item","maxPrice":25,"minFloat":0,"maxFloat":0.1}`,
		`{"type":"cashConverters","dmOnly":true,"requiredPhrases":"switch","maxPrice":null}`,
	} {
		input := `{"format":"dealscanner.query-changes","version":1,"changes":[{"operation":"create","query":` + settings + `}]}`
		changes, err := parseAgentChanges(input)
		if err != nil {
			t.Fatalf("site schema %s: %v", settings, err)
		}
		data, err := json.Marshal(changes)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := parseAgentChanges(string(data)); err != nil {
			t.Fatalf("editable round trip %s: %v", data, err)
		}
	}
}
