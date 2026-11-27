package discord

import (
	"encoding/json"
	"strings"
	"testing"

	"dealscanner/internal/db/query"
)

func TestPromptSelectorOffersEveryPrompt(t *testing.T) {
	data, err := json.Marshal(promptSelector())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range agentPromptNames {
		if !strings.Contains(string(data), name) {
			t.Fatalf("missing prompt %s", name)
		}
		if _, err := agentPrompt(name); err != nil {
			t.Fatal(err)
		}
	}
}

func TestQueryEditFieldsPreserveOptionalCashPrices(t *testing.T) {
	fields := queryEditFields(query.QueryItem{Type: "cashConverters"})
	if len(fields) != 3 {
		t.Fatalf("expected URL and price bounds: %+v", fields)
	}
	for _, field := range fields {
		if field.required || field.value != "" {
			t.Fatalf("optional setting became required or nonempty: %+v", field)
		}
	}
}

func TestQueryEditFieldsPrefillSearchAndPrices(t *testing.T) {
	url := "https://www.ebay.com.au/sch/test"
	price := 125.50
	fields := queryEditFields(query.QueryItem{Type: "ebay", Url: &url, MaxPrice: &price})
	if len(fields) != 2 || fields[0].value != url || fields[1].value != "125.5" || !fields[1].required {
		t.Fatalf("incorrect prefilled fields: %+v", fields)
	}
}

func TestAgentPromptsRequireAnalysisSeparateFromImport(t *testing.T) {
	for _, name := range agentPromptNames {
		t.Run(name, func(t *testing.T) {
			prompt, err := agentPrompt(name)
			if err != nil {
				t.Fatal(err)
			}
			for _, required := range []string{"USER GOAL", "A readable report", "separate importable JSON artifact", "An unexplained empty changes array is not a completed review", "preserve unrelated settings", "1–50 changes", "256 KiB", "Each file is imported and approved separately", "empty changes arrays are rejected"} {
				if !strings.Contains(prompt, required) {
					t.Fatalf("handoff missing %q", required)
				}
			}
			if strings.Contains(prompt, "Return one JSON object and no Markdown") {
				t.Fatal("handoff suppresses the user's analysis report")
			}
		})
	}
}
