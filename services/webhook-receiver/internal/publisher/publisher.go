// Package publisher forwards received webhook payloads to the hub's event
// ingest API as platform events.
package publisher

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	ainselapishared "github.com/ainsel-project/ainsel/shared/api"
)

// HTTPPublisher publishes webhook events to the hub's ingest API.
type HTTPPublisher struct {
	hubURL string
	secret string
	client *http.Client
}

// New creates an HTTPPublisher that POSTs events to the hub.
func New(hubURL, internalSecret string) *HTTPPublisher {
	return &HTTPPublisher{
		hubURL: strings.TrimRight(hubURL, "/"),
		secret: internalSecret,
		client: &http.Client{Timeout: 10 * time.Second},
	}
}

// maxDeliveryIDLen bounds the part of an event id taken from a sender's
// delivery header; real ids (UUIDs) are far shorter.
const maxDeliveryIDLen = 128

// EventID is the id of the event for one delivery. With a delivery id it is
// deterministic — evt_<connector>_d_<delivery id> — so a redelivery of the same
// webhook gets the same id and the hub's insert (ON CONFLICT (id) DO NOTHING)
// drops it instead of routing it to agents a second time. Without one, or when
// the id has no usable characters, it falls back to a fresh time-based id.
func EventID(connector, deliveryID string, now time.Time) string {
	if d := sanitizeDeliveryID(deliveryID); d != "" {
		return fmt.Sprintf("evt_%s_d_%s", connector, d)
	}
	return fmt.Sprintf("evt_%s_%d", connector, now.UnixNano())
}

// sanitizeDeliveryID keeps the characters that are safe in an id ([A-Za-z0-9._-]),
// drops the rest and caps the length. The header value is sender-controlled, so
// it must not smuggle separators or control characters into the id.
func sanitizeDeliveryID(v string) string {
	var b strings.Builder
	for _, r := range v {
		if b.Len() >= maxDeliveryIDLen {
			break
		}
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Publish builds an Event and POSTs it to the hub's ingest endpoint.
func (p *HTTPPublisher) Publish(logger *slog.Logger, connector, deliveryID string, headers map[string]string, body []byte) error {
	evt := ainselapishared.Event{
		ID:        EventID(connector, deliveryID, time.Now()),
		Version:   "1",
		Connector: connector,
		Timestamp: time.Now().UTC(),
		Headers:   headers,
		Data:      ainselapishared.RawJSON(body),
		Raw:       string(body),
	}

	data, err := json.Marshal(evt)
	if err != nil {
		return fmt.Errorf("marshal event: %w", err)
	}

	url := p.hubURL + "/api/internal/events"
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if p.secret != "" {
		req.Header.Set("X-Internal-Token", p.secret)
	}

	logger.Debug("publishing to hub", "url", url, "event_id", evt.ID)
	resp, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("POST %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusAccepted {
		return fmt.Errorf("hub returned %d (expected 202)", resp.StatusCode)
	}

	return nil
}
