package main

import (
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/ainsel-project/ainsel/services/webhook-receiver/internal/publisher"
	"github.com/ainsel-project/ainsel/services/webhook-receiver/internal/webhook"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// listenAddr is the fixed listen address of the webhook receiver. It must
// match the value the rest of the system pins it to: the event-gateway
// operator's container port {Name: "http", ContainerPort: 8080} in
// operators/event-gateway/internal/controller/webhookconnector_controller.go
// (the connector Service and liveness probe target that port by name) and the
// EXPOSE 8080 in services/webhook-receiver/Dockerfile. There is deliberately no
// CONNECTOR_PORT env knob: nothing sets it, and a non-8080 value would desync
// the listener from the named "http" port, breaking the probe and the Service.
const listenAddr = ":8080"

func main() {
	connectorName := requireEnv("CONNECTOR_NAME")
	secret := requireEnv("WEBHOOK_SECRET")
	signatureHeader := requireEnv("SIGNATURE_HEADER")
	hubURL := requireEnv("HUB_URL")
	internalSecret := os.Getenv("HUB_INTERNAL_SECRET")
	// Optional: the header a generic sender puts its per-delivery id in. The
	// well-known ones (X-GitHub-Delivery, X-Forgejo-Delivery, ...) are always read.
	deliveryHeader := os.Getenv("DELIVERY_HEADER")

	slog.Info("starting webhook-receiver",
		"connector", connectorName,
		"signatureHeader", signatureHeader,
		"deliveryHeader", deliveryHeader,
		"hubURL", hubURL,
		"listenAddr", listenAddr,
	)

	pub := publisher.New(hubURL, internalSecret)

	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.Handler())
	mux.Handle("/", webhook.New(connectorName, secret, signatureHeader, deliveryHeader, pub))

	slog.Info("listening", "listenAddr", listenAddr)
	srv := &http.Server{
		Addr:              listenAddr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       90 * time.Second,
	}
	if err := srv.ListenAndServe(); err != nil {
		slog.Error("server error", "error", err)
		os.Exit(1)
	}
}

func requireEnv(key string) string {
	v := os.Getenv(key)
	if v == "" {
		slog.Error("required env var not set", "key", key)
		os.Exit(1)
	}
	return v
}
