// Package ozbargain collects public RSS vote observations in its own database.
package ozbargain

import (
	"encoding/xml"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Deal represents a vote observation, not a verified retailer price/availability.
type Deal struct {
	ID            string `gorm:"primaryKey"`
	URL           string
	Title         string
	Category      string
	Merchant      string
	PublishedAt   time.Time `gorm:"index"`
	MomentumGap   bool
	RecentNet     int
	RecentSeconds float64
	Positive      int
	Negative      int
	ExpiresAt     *time.Time
	StartsAt      *time.Time
	Upcoming      bool
	Unavailable   bool
	FromNew       bool
	UpdatedAt     time.Time `gorm:"index;autoUpdateTime:false"`
}

func parseFeed(reader io.Reader) ([]Deal, error) {
	var document struct {
		XMLName xml.Name `xml:"rss"`
		Channel *struct {
			Items []struct {
				Title      string `xml:"title"`
				Link       string `xml:"link"`
				Published  string `xml:"pubDate"`
				Categories []struct {
					Domain string `xml:"domain,attr"`
					Name   string `xml:",chardata"`
				} `xml:"category"`
				Meta struct {
					Positive string `xml:"votes-pos,attr"`
					Negative string `xml:"votes-neg,attr"`
					URL      string `xml:"url,attr"`
					Expiry   string `xml:"expiry,attr"`
					Starting string `xml:"starting,attr"`
				} `xml:"https://www.ozbargain.com.au meta"`
				Flags []struct {
					Type string `xml:"type,attr"`
				} `xml:"https://www.ozbargain.com.au title-msg"`
			} `xml:"item"`
		} `xml:"channel"`
	}
	if err := xml.NewDecoder(reader).Decode(&document); err != nil {
		return nil, fmt.Errorf("decode OzBargain RSS: %w", err)
	}
	if document.Channel == nil {
		return nil, fmt.Errorf("OzBargain RSS is missing its channel")
	}
	deals := make([]Deal, 0, len(document.Channel.Items))
	for _, item := range document.Channel.Items {
		link, err := url.Parse(item.Link)
		if err != nil || link.Scheme != "https" || link.Host != "www.ozbargain.com.au" {
			continue
		}
		id := strings.TrimPrefix(link.Path, "/node/")
		number, err := strconv.ParseUint(id, 10, 64)
		if err != nil || number == 0 || !strings.HasPrefix(link.Path, "/node/") {
			continue
		}
		positive, e1 := strconv.Atoi(item.Meta.Positive)
		negative, e2 := strconv.Atoi(item.Meta.Negative)
		published, e3 := time.Parse(time.RFC1123Z, item.Published)
		if e3 != nil {
			published, e3 = time.Parse(time.RFC1123, item.Published)
		}
		if e1 != nil || e2 != nil || e3 != nil || positive < 0 || negative < 0 || positive > 100000000 || negative > 100000000 || strings.TrimSpace(item.Title) == "" {
			continue
		}
		deal := Deal{ID: id, URL: "https://www.ozbargain.com.au/node/" + id, Title: item.Title, PublishedAt: published.UTC(), Positive: positive, Negative: negative, Category: "Other"}
		invalid := false
		for _, pair := range []struct {
			value  string
			target **time.Time
		}{{item.Meta.Expiry, &deal.ExpiresAt}, {item.Meta.Starting, &deal.StartsAt}} {
			if pair.value == "" {
				continue
			}
			parsed, err := time.Parse(time.RFC3339, pair.value)
			if err != nil {
				invalid = true
				break
			}
			*pair.target = &parsed
		}
		if invalid {
			continue
		}
		for _, category := range item.Categories {
			if strings.HasPrefix(category.Domain, "https://www.ozbargain.com.au/cat/") {
				deal.Category = strings.TrimSpace(category.Name)
				break
			}
		}
		if merchant, err := url.Parse(item.Meta.URL); err == nil {
			deal.Merchant = strings.TrimPrefix(strings.ToLower(merchant.Hostname()), "www.")
		}
		for _, flag := range item.Flags {
			switch flag.Type {
			case "upcoming":
				deal.Upcoming = true
			case "expired", "outofstock", "out-of-stock", "soldout", "unpublished":
				deal.Unavailable = true
			}
		}
		deals = append(deals, deal)
	}
	if len(document.Channel.Items) > 0 && len(deals) == 0 {
		return nil, fmt.Errorf("OzBargain RSS contains no usable vote observations")
	}
	return deals, nil
}
