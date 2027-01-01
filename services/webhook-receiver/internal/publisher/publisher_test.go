package publisher_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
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
	if want := "evt_c-1_d_72d3162e-cc78-11e3-81ab-4c9367dc0958"; a != want {
		t.Fatalf("EventID = %q, want %q", a, want)
	}
	if other := publisher.EventID("c-2", "72d3162e-cc78-11e3-81ab-4c9367dc0958", time.Unix(1, 0)); other == a {
		t.Fatalf("two connectors share one event id %q", a)
	}
}

func TestEventIDFallsBackWithoutDelivery(t *testing.T) {
	for _, d := range []string{"", "/// \n\t"} {
		a := publisher.EventID("c-1", d, time.Unix(0, 1))
		b := publisher.EventID("c-1", d, time.Unix(0, 2))
		if a == b {
			t.Fatalf("delivery %q: fallback ids must differ per delivery, both %q", d, a)
		}
		if strings.Contains(a, "_d_") {
			t.Fatalf("delivery %q: fallback id %q looks delivery-derived", d, a)
		}
	}
}

func TestEventIDSanitizesDelivery(t *testing.T) {
	got := publisher.EventID("c-1", "ab/c\r\nd e"+strings.Repeat("x", 500), time.Unix(0, 0))
	prefix := "evt_c-1_d_"
	if !strings.HasPrefix(got, prefix) {
		t.Fatalf("EventID = %q", got)
	}
	rest := strings.TrimPrefix(got, prefix)
	if !strings.HasPrefix(rest, "abcde") || len(rest) > 128 || strings.ContainsAny(rest, "/\r\n ") {
		t.Fatalf("delivery part not sanitized: %q", rest)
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
	if events["evt_c-1_d_delivery-42"] != 2 {
		t.Fatalf("redelivery must reuse the first event id: %v", events)
	}
}
