// Package publisher forwards received webhook payloads to the hub's event
// ingest API as platform events.
package publisher

import (
	"bytes"
	"crypto/sha256"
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

// EventID is the id of the event for one delivery. With a delivery id it is
// deterministic — evt_<connector>_d_<SHA-256 of the delivery id, hex> — so a
// request that repeats the id gets the same event id and the hub's insert
// (ON CONFLICT (id) DO NOTHING) drops it instead of routing it to agents a
// second time. The id is hashed whole because the header is sender-controlled:
// the result is bounded and safe in an id, and, unlike stripping or truncating,
// keeps distinct deliveries distinct. Only without a delivery id does it fall
// back to a fresh time-based id.
func EventID(connector, deliveryID string, now time.Time) string {
	if deliveryID != "" {
		return fmt.Sprintf("evt_%s_d_%x", connector, sha256.Sum256([]byte(deliveryID)))
	}
	return fmt.Sprintf("evt_%s_%d", connector, now.UnixNano())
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
