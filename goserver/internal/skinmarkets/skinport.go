package skinmarkets

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/vmihailenco/msgpack/v5"
)

type socketPacket struct {
	Type      int                `msgpack:"type"`
	Namespace string             `msgpack:"nsp"`
	Data      msgpack.RawMessage `msgpack:"data,omitempty"`
}
type sale struct {
	SaleID    *int64             `msgpack:"saleId"`
	ProductID int64              `msgpack:"productId"`
	AppID     int                `msgpack:"appid"`
	Name      string             `msgpack:"marketHashName"`
	Price     int64              `msgpack:"salePrice"`
	Currency  string             `msgpack:"currency"`
	Wear      *float64           `msgpack:"wear"`
	Pattern   *int               `msgpack:"pattern"`
	Finish    int                `msgpack:"finish"`
	Lock      msgpack.RawMessage `msgpack:"lock"`
	URL       string             `msgpack:"url"`
	Stickers  []struct {
		Name string `msgpack:"name"`
	} `msgpack:"stickers"`
}
type saleEvent struct {
	Type  string `msgpack:"eventType"`
	Sales []sale `msgpack:"sales"`
}

func joinPacket(currency string) ([]byte, error) {
	var b bytes.Buffer
	e := msgpack.NewEncoder(&b)
	if err := e.EncodeArrayLen(2); err != nil {
		return nil, err
	}
	if err := e.EncodeString("saleFeedJoin"); err != nil {
		return nil, err
	}
	if err := e.Encode(struct {
		Currency string `msgpack:"currency"`
		Locale   string `msgpack:"locale"`
		AppID    int    `msgpack:"appid"`
	}{currency, "en", 730}); err != nil {
		return nil, err
	}
	return msgpack.Marshal(socketPacket{Type: 2, Namespace: "/", Data: msgpack.RawMessage(b.Bytes())})
}
func decodeSalePacket(data []byte) (int, saleEvent, error) {
	var p socketPacket
	if err := msgpack.Unmarshal(data, &p); err != nil {
		return 0, saleEvent{}, fmt.Errorf("invalid Skinport socket packet")
	}
	if p.Type != 2 {
		return p.Type, saleEvent{}, nil
	}
	d := msgpack.NewDecoder(bytes.NewReader(p.Data))
	n, err := d.DecodeArrayLen()
	if err != nil || n != 2 {
		return p.Type, saleEvent{}, fmt.Errorf("invalid Skinport event array")
	}
	name, err := d.DecodeString()
	if err != nil {
		return p.Type, saleEvent{}, err
	}
	if name != "saleFeed" {
		return p.Type, saleEvent{}, nil
	}
	var event saleEvent
	if err = d.Decode(&event); err != nil {
		return p.Type, event, fmt.Errorf("invalid Skinport sale payload: %w", err)
	}
	return p.Type, event, nil
}
func lockTime(raw msgpack.RawMessage) *time.Time {
	if len(raw) == 0 || raw[0] == 0xc0 {
		return nil
	}
	var at time.Time
	if err := msgpack.Unmarshal(raw, &at); err == nil && !at.IsZero() {
		return &at
	}
	var value string
	if err := msgpack.Unmarshal(raw, &value); err == nil {
		if parsed, err := time.Parse(time.RFC3339, value); err == nil {
			return &parsed
		}
	}
	return nil
}
func saleListings(event saleEvent, currency string, now time.Time) []Listing {
	if event.Type != "listed" {
		return nil
	}
	var listings []Listing
	for _, s := range event.Sales {
		if s.AppID != 730 || s.Currency != currency || s.ProductID <= 0 {
			continue
		}
		// productId is the public URL identifier. saleId can be null in this feed.
		id := strconv.FormatInt(s.ProductID, 10)
		if s.SaleID != nil && *s.SaleID > 0 {
			id = strconv.FormatInt(*s.SaleID, 10)
		}
		l := Listing{Market: Skinport, ID: id, Name: s.Name, Currency: s.Currency, PriceMinor: s.Price, Float: s.Wear, Seed: s.Pattern, Phase: phase(s.Finish), At: now, URL: "https://skinport.com/item/" + strconv.FormatInt(s.ProductID, 10)}
		if at := lockTime(s.Lock); at != nil {
			hours := math.Max(0, at.Sub(now).Hours())
			l.TradeLockHours = &hours
		}
		for _, v := range s.Stickers {
			l.Stickers = append(l.Stickers, v.Name)
		}
		if validListing(l) {
			listings = append(listings, l)
		}
	}
	return listings
}

func (c *Client) stream(ctx context.Context, endpoint, currency string, consume func([]Listing) error) error {
	dialer := websocket.Dialer{HandshakeTimeout: 15 * time.Second}
	conn, resp, err := dialer.DialContext(ctx, endpoint, nil)
	if resp != nil && resp.Body != nil {
		resp.Body.Close()
	}
	if err != nil {
		return fmt.Errorf("Skinport live feed connection failed")
	}
	defer conn.Close()
	conn.SetReadLimit(2 << 20)
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			conn.Close()
		case <-done:
		}
	}()
	heartbeat := 60 * time.Second
	write := func(kind int, data []byte) error {
		if err := conn.SetWriteDeadline(time.Now().Add(10 * time.Second)); err != nil {
			return err
		}
		return conn.WriteMessage(kind, data)
	}
	for ctx.Err() == nil {
		if err = conn.SetReadDeadline(time.Now().Add(heartbeat)); err != nil {
			return err
		}
		kind, data, err := conn.ReadMessage()
		if err != nil {
			return fmt.Errorf("Skinport live feed disconnected")
		}
		if kind == websocket.TextMessage {
			switch {
			case len(data) > 0 && data[0] == '0':
				var handshake struct {
					PingInterval int64 `json:"pingInterval"`
					PingTimeout  int64 `json:"pingTimeout"`
				}
				if err = json.Unmarshal(data[1:], &handshake); err != nil {
					return fmt.Errorf("invalid Skinport handshake")
				}
				if handshake.PingInterval <= 0 || handshake.PingTimeout <= 0 || handshake.PingInterval+handshake.PingTimeout > 300000 {
					return fmt.Errorf("invalid Skinport heartbeat")
				}
				heartbeat = time.Duration(handshake.PingInterval+handshake.PingTimeout) * time.Millisecond
				packet, err := msgpack.Marshal(socketPacket{Type: 0, Namespace: "/"})
				if err != nil {
					return err
				}
				if err = write(websocket.BinaryMessage, packet); err != nil {
					return err
				}
			case string(data) == "2":
				if err = write(websocket.TextMessage, []byte("3")); err != nil {
					return err
				}
			case string(data) == "1":
				return fmt.Errorf("Skinport closed the live feed")
			}
			continue
		}
		if kind != websocket.BinaryMessage {
			continue
		}
		packetType, event, err := decodeSalePacket(data)
		if err != nil {
			return err
		}
		if packetType == 0 {
			join, err := joinPacket(currency)
			if err != nil {
				return err
			}
			if err = write(websocket.BinaryMessage, join); err != nil {
				return err
			}
		}
		if packetType == 1 || packetType == 4 {
			return fmt.Errorf("Skinport rejected the subscription")
		}
		if c.onSaleEvent != nil {
			c.onSaleEvent(event)
		}
		listings := saleListings(event, currency, c.now())
		if len(listings) > 0 {
			if err = consume(listings); err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}
func (w *Worker) runSkinport(ctx context.Context, rules []Rule) {
	// One socket per currency; all matching rules share the subscription.
	currencies := map[string][]Rule{}
	for _, r := range rules {
		currencies[r.Currency] = append(currencies[r.Currency], r)
	}
	var group sync.WaitGroup
	for currency, groupRules := range currencies {
		group.Add(1)
		go func(currency string, rules []Rule) {
			defer group.Done()
			delay := time.Second
			for ctx.Err() == nil {
				started := time.Now()
				err := w.client.stream(ctx, "wss://skinport.com/socket.io/?EIO=4&transport=websocket", currency, func(listings []Listing) error {
					for _, r := range rules {
						if err := w.Observe(ctx, r, listings, true); err != nil {
							return err
						}
					}
					return nil
				})
				if ctx.Err() != nil {
					return
				}
				log.Printf("Skinport %s live feed: %v", currency, err)
				if time.Since(started) > time.Minute {
					delay = time.Second
				}
				if !wait(ctx, delay) {
					return
				}
				delay = min(delay*2, time.Minute)
			}
		}(currency, groupRules)
	}
	group.Wait()
}
