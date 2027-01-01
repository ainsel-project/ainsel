package publisher_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ainsel-project/ainsel/services/webhook-receiver/internal/publisher"
)

func TestEventIDFromDeliveryIsDeterministic(t *testing.T) {
	a := publisher.EventID("c-1", "72d3162e-cc78-11e3-81ab-4c9367dc0958", time.Unix(1, 0))
	b := publisher.EventID("c-1", "72d3162e-cc78-11e3-81ab-4c9367dc0958", time.Unix(2, 0))
	if a != b {
		t.Fatalf("same delivery gave two ids: %q and %q", a, b)
	}
	if want := "evt_c-1_d_9514e6751b793abb198c32e333740b61b580a65d749f15221ae766d020e698c4"; a != want {
		t.Fatalf("EventID = %q, want %q", a, want)
	}
	if other := publisher.EventID("c-2", "72d3162e-cc78-11e3-81ab-4c9367dc0958", time.Unix(1, 0)); other == a {
		t.Fatalf("two connectors share one event id %q", a)
	}
}

func TestEventIDFallsBackWithoutDelivery(t *testing.T) {
	a := publisher.EventID("c-1", "", time.Unix(0, 1))
	b := publisher.EventID("c-1", "", time.Unix(0, 2))
	if a == b {
		t.Fatalf("fallback ids must differ per delivery, both %q", a)
	}
	if strings.Contains(a, "_d_") {
		t.Fatalf("fallback id %q looks delivery-derived", a)
	}
}

// Ids that stripping or truncating would make equal must stay distinct, or the
// hub would drop a new delivery as a duplicate.
func TestEventIDKeepsDistinctDeliveriesDistinct(t *testing.T) {
	long := strings.Repeat("x", 128)
	for _, pair := range [][2]string{{"a/b", "ab"}, {long + "1", long + "2"}, {"///", "//"}} {
		a := publisher.EventID("c-1", pair[0], time.Unix(0, 0))
		b := publisher.EventID("c-1", pair[1], time.Unix(0, 0))
		if a == b {
			t.Errorf("deliveries %q and %q share event id %q", pair[0], pair[1], a)
		}
	}
}

// Any non-empty delivery id, however odd, gives a stable, bounded, safe id.
func TestEventIDIsSafeForAnyDelivery(t *testing.T) {
	safe := regexp.MustCompile(`^evt_c-1_d_[0-9a-f]{64}$`)
	for _, d := range []string{"///", "ab/c\r\nd e", strings.Repeat("x", 5000), "\u00fc"} {
		a := publisher.EventID("c-1", d, time.Unix(1, 0))
		if b := publisher.EventID("c-1", d, time.Unix(2, 0)); a != b {
			t.Errorf("delivery %q gave two ids: %q and %q", d, a, b)
		}
		if !safe.MatchString(a) {
			t.Errorf("delivery %q: unsafe event id %q", d, a)
		}
	}
}

// TestRedeliveryIsANoOp posts the same delivery twice to a stand-in hub that
// behaves like the real ingest (insert ON CONFLICT (id) DO NOTHING): the
// second publish carries the same event id, so it adds nothing.
func TestRedeliveryIsANoOp(t *testing.T) {
	var mu sync.Mutex
	events := map[string]int{}
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var evt struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &evt); err != nil || evt.ID == "" {
			http.Error(w, "bad event", http.StatusBadRequest)
			return
		}
		mu.Lock()
		events[evt.ID]++
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	defer hub.Close()

	p := publisher.New(hub.URL, "")
	body := []byte(`{"action":"opened"}`)
	for i := 0; i < 2; i++ {
		if err := p.Publish(slog.Default(), "c-1", "delivery-42", nil, body); err != nil {
			t.Fatalf("publish %d: %v", i, err)
		}
	}
	if err := p.Publish(slog.Default(), "c-1", "delivery-43", nil, body); err != nil {
		t.Fatalf("publish other: %v", err)
	}

	if len(events) != 2 {
		t.Fatalf("hub saw %d distinct events, want 2 (one per delivery): %v", len(events), events)
	}
	if events[publisher.EventID("c-1", "delivery-42", time.Time{})] != 2 {
		t.Fatalf("redelivery must reuse the first event id: %v", events)
	}
}
