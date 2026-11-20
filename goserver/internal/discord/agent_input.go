package discord

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"

	"dealscanner/internal/db/query"
)

// agentQueryInput contains editable settings only. Decoding uses the narrower
// site schemas below so fields for another site cannot silently be ignored.
type agentQueryInput struct {
	Type              string   `json:"type"`
	DmOnly            bool     `json:"dmOnly"`
	Url               *string  `json:"url,omitempty"`
	Name              *string  `json:"name,omitempty"`
	DisplayUrl        *string  `json:"displayUrl,omitempty"`
	MaxPrice          *float64 `json:"maxPrice,omitempty"`
	MinPrice          *float64 `json:"minPrice,omitempty"`
	MinFloat          *float64 `json:"minFloat,omitempty"`
	MaxFloat          *float64 `json:"maxFloat,omitempty"`
	RequiredPhrases   *string  `json:"requiredPhrases,omitempty"`
	RequiredMatchMode *string  `json:"requiredMatchMode,omitempty"`
	ExcludePhrases    *string  `json:"excludePhrases,omitempty"`
	ExcludeMatchMode  *string  `json:"excludeMatchMode,omitempty"`
	ScanMode          *string  `json:"scanMode,omitempty"`
}

type agentCommonInput struct {
	Type     string   `json:"type"`
	DmOnly   bool     `json:"dmOnly"`
	MaxPrice *float64 `json:"maxPrice"`
}
type agentURLInput struct {
	agentCommonInput
	Url *string `json:"url"`
}
type agentEbayInput struct{ agentURLInput }
type agentGumtreeInput struct{ agentURLInput }
type agentNamedInput struct {
	agentCommonInput
	Name *string `json:"name"`
}
type agentSalvosInput struct {
	agentNamedInput
	MinPrice *float64 `json:"minPrice"`
}
type agentSteamInput struct {
	agentNamedInput
	DisplayUrl *string `json:"displayUrl"`
}
type agentCSMarketInput struct {
	agentURLInput
	DisplayUrl *string  `json:"displayUrl"`
	MaxFloat   *float64 `json:"maxFloat"`
}
type agentTradeInput struct {
	agentNamedInput
	MinFloat *float64 `json:"minFloat"`
	MaxFloat *float64 `json:"maxFloat"`
}
type agentCashInput struct {
	agentCommonInput
	Url               *string  `json:"url,omitempty"`
	MinPrice          *float64 `json:"minPrice"`
	RequiredPhrases   *string  `json:"requiredPhrases"`
	RequiredMatchMode *string  `json:"requiredMatchMode"`
	ExcludePhrases    *string  `json:"excludePhrases"`
	ExcludeMatchMode  *string  `json:"excludeMatchMode"`
	ScanMode          *string  `json:"scanMode"`
}

func decodeAgentObject(data []byte, target interface{}) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); err != io.EOF {
		return fmt.Errorf("expected exactly one JSON object")
	}
	return nil
}

func (input *agentQueryInput) UnmarshalJSON(data []byte) error {
	var discriminator struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &discriminator); err != nil {
		return err
	}
	var settings agentQueryInput
	switch discriminator.Type {
	case "ebay":
		var v agentEbayInput
		if err := decodeAgentObject(data, &v); err != nil {
			return err
		}
		settings = agentQueryInput{Type: v.Type, DmOnly: v.DmOnly, Url: v.Url, MaxPrice: v.MaxPrice}
	case "gumtree":
		var v agentGumtreeInput
		if err := decodeAgentObject(data, &v); err != nil {
			return err
		}
		settings = agentQueryInput{Type: v.Type, DmOnly: v.DmOnly, Url: v.Url, MaxPrice: v.MaxPrice}
	case "salvos":
		var v agentSalvosInput
		if err := decodeAgentObject(data, &v); err != nil {
			return err
		}
		settings = agentQueryInput{Type: v.Type, DmOnly: v.DmOnly, Name: v.Name, MaxPrice: v.MaxPrice, MinPrice: v.MinPrice}
	case "steamMarket":
		var v agentSteamInput
		if err := decodeAgentObject(data, &v); err != nil {
			return err
		}
		settings = agentQueryInput{Type: v.Type, DmOnly: v.DmOnly, Name: v.Name, MaxPrice: v.MaxPrice, DisplayUrl: v.DisplayUrl}
	case "csMarket":
		var v agentCSMarketInput
		if err := decodeAgentObject(data, &v); err != nil {
			return err
		}
		settings = agentQueryInput{Type: v.Type, DmOnly: v.DmOnly, Url: v.Url, MaxPrice: v.MaxPrice, DisplayUrl: v.DisplayUrl, MaxFloat: v.MaxFloat}
	case "csTradeBot":
		var v agentTradeInput
		if err := decodeAgentObject(data, &v); err != nil {
			return err
		}
		settings = agentQueryInput{Type: v.Type, DmOnly: v.DmOnly, Name: v.Name, MaxPrice: v.MaxPrice, MinFloat: v.MinFloat, MaxFloat: v.MaxFloat}
	case "cashConverters":
		var v agentCashInput
		if err := decodeAgentObject(data, &v); err != nil {
			return err
		}
		settings = agentQueryInput{Type: v.Type, DmOnly: v.DmOnly, Url: v.Url, MaxPrice: v.MaxPrice, MinPrice: v.MinPrice, RequiredPhrases: v.RequiredPhrases, RequiredMatchMode: v.RequiredMatchMode, ExcludePhrases: v.ExcludePhrases, ExcludeMatchMode: v.ExcludeMatchMode, ScanMode: v.ScanMode}
	default:
		return fmt.Errorf("unsupported query type %q", discriminator.Type)
	}
	*input = settings
	return nil
}

func agentInputFromItem(item query.QueryItem) agentQueryInput {
	return agentQueryInput{Type: item.Type, DmOnly: item.DmOnly, Url: item.Url, Name: item.Name, DisplayUrl: item.DisplayUrl, MaxPrice: item.MaxPrice, MinPrice: item.MinPrice, MinFloat: item.MinFloat, MaxFloat: item.MaxFloat, RequiredPhrases: item.RequiredPhrases, RequiredMatchMode: item.RequiredMatchMode, ExcludePhrases: item.ExcludePhrases, ExcludeMatchMode: item.ExcludeMatchMode, ScanMode: item.ScanMode}
}

// MarshalJSON emits exactly the selected site's editable schema, including
// explicit nullable bounds. Exported editable objects can round-trip as inputs.
func (input agentQueryInput) MarshalJSON() ([]byte, error) {
	input = effectiveAgentInput(agentChange{Query: input}, query.QueryItem{})
	common := agentCommonInput{Type: input.Type, DmOnly: input.DmOnly, MaxPrice: input.MaxPrice}
	url := agentURLInput{agentCommonInput: common, Url: input.Url}
	named := agentNamedInput{agentCommonInput: common, Name: input.Name}
	switch input.Type {
	case "ebay":
		return json.Marshal(agentEbayInput{agentURLInput: url})
	case "gumtree":
		return json.Marshal(agentGumtreeInput{agentURLInput: url})
	case "salvos":
		return json.Marshal(agentSalvosInput{agentNamedInput: named, MinPrice: input.MinPrice})
	case "steamMarket":
		return json.Marshal(agentSteamInput{agentNamedInput: named, DisplayUrl: input.DisplayUrl})
	case "csMarket":
		return json.Marshal(agentCSMarketInput{agentURLInput: url, DisplayUrl: input.DisplayUrl, MaxFloat: input.MaxFloat})
	case "csTradeBot":
		return json.Marshal(agentTradeInput{agentNamedInput: named, MinFloat: input.MinFloat, MaxFloat: input.MaxFloat})
	case "cashConverters":
		return json.Marshal(agentCashInput{agentCommonInput: common, Url: input.Url, MinPrice: input.MinPrice, RequiredPhrases: input.RequiredPhrases, RequiredMatchMode: input.RequiredMatchMode, ExcludePhrases: input.ExcludePhrases, ExcludeMatchMode: input.ExcludeMatchMode, ScanMode: input.ScanMode})
	default:
		return nil, fmt.Errorf("unsupported query type %q", input.Type)
	}
}
