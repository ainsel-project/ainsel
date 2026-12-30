package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ainsel-project/ainsel/services/hub/internal/api"
	"github.com/ainsel-project/ainsel/services/hub/internal/eventqueue"
	"github.com/ainsel-project/ainsel/services/hub/internal/invocations"
	_ "github.com/ainsel-project/ainsel/services/hub/internal/metrics"
	"github.com/ainsel-project/ainsel/services/hub/internal/signin"
	"github.com/ainsel-project/ainsel/services/hub/internal/tasklogs"
	"github.com/ainsel-project/ainsel/services/hub/pkg/version"
	ainselv1alpha1 "github.com/ainsel-project/ainsel/shared/api/api/v1alpha1"

	"golang.org/x/sync/errgroup"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
)

var scheme = runtime.NewScheme()

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(ainselv1alpha1.AddToScheme(scheme))
}

// retentionOrDefault turns a configured retention in days into a duration,
// clamping a non-positive value back to def: for the raw stores a 0 must never
// mean "delete everything now".
func retentionOrDefault(days int, def time.Duration) time.Duration {
	if days <= 0 {
		return def
	}
	return time.Duration(days) * 24 * time.Hour
}

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))

	// One-time operational subcommands dispatch before any container wiring, so
	// they need neither HUB_DB_URL nor a running manager (issue #263).
	if len(os.Args) > 1 && os.Args[1] == migrateSkillsShapeCmd {
		os.Exit(runMigrateSkillsShape(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == migrateLLMProviderCmd {
		os.Exit(runMigrateLLMProvider(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == migrateEnabledToolsCmd {
		os.Exit(runMigrateEnabledTools(os.Args[2:]))
	}

	slog.Info("starting hub", "version", version.Version, "commit", version.Commit)

	cfg := containerConfig{
		dbURL:                  envOrDefault("HUB_DB_URL", ""),
		namespace:              envOrDefault("HUB_NAMESPACE", "ainsel"),
		hubPort:                envOrDefault("HUB_PORT", "8080"),
		metricsPort:            envOrDefault("HUB_METRICS_PORT", "9090"),
		promURL:                envOrDefault("HUB_PROMETHEUS_URL", ""),
		metricsSource:          envOrDefault("HUB_METRICS_SOURCE", ""),
		taskStartTimeoutSecs:   envIntOrDefault("TASK_START_TIMEOUT_SECONDS", 900),
		taskExpirySecs:         envIntOrDefault("TASK_EXPIRY_SECONDS", 86400),
		authEventRetentionDays: envIntOrDefault("HUB_AUTH_EVENT_RETENTION_DAYS", 90),
		authEventMaxRows:       envIntOrDefault("HUB_AUTH_EVENT_MAX_ROWS", 100000),
		// Retention overrides for the hourly prune loop (issue #417). Raw
		// retentions default to today's 7-day behaviour; the rollup keeps
		// ~13 months and 0 means "never prune rollups".
		tokenRollupRetentionDays:  envRetentionDays("HUB_TOKEN_ROLLUP_RETENTION_DAYS", 400),
		conversationRetentionDays: envRetentionDays("HUB_CONVERSATION_RETENTION_DAYS", 7),
		invocationRetentionDays:   envRetentionDays("HUB_INVOCATION_RETENTION_DAYS", 7),
		taskLogRetentionDays:      envRetentionDays("HUB_TASK_LOG_RETENTION_DAYS", 7),
		eventRetentionDays:        envRetentionDays("HUB_EVENT_RETENTION_DAYS", 30),
		connectorCfg:              api.LoadConnectorConfig(),
		hubAllowInsecureNoAuth:    os.Getenv("HUB_ALLOW_INSECURE_NO_AUTH") == "true",
		defaultAgentImage:         os.Getenv("HUB_DEFAULT_AGENT_IMAGE"),
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	c, err := newContainer(ctx, cfg, containerDeps{})
	if err != nil {
		slog.Error("startup failed", "error", err)
		os.Exit(1)
	}
	defer c.Close()

	g, ctx := errgroup.WithContext(ctx)

	// Trigger sync loop (initial sync + 30s ticker).
	g.Go(runUntilCanceled(ctx, func(ctx context.Context) error {
		return runSyncLoop(ctx, c.triggerStore, c.idx, c.cronEmitter)
	}))

	// Channel registry sync: provision a channel per connector and per agent,
	// mark the orphans, and stamp the birth channel onto history that predates
	// the entity. Runs once the informer cache is in sync, then on a ticker —
	// non-fatal, because a missed round only delays a channel appearing.
	g.Go(runUntilCanceled(ctx, func(ctx context.Context) error {
		return runChannelSyncLoop(ctx, c.channelRecon, c.mgr)
	}))

	// Plugin MCP registry sync: a plugin that declares an MCP endpoint gets a
	// registry row pointing agents at the hub's own agent endpoint, and loses it
	// when the Plugin goes away. One pass at startup, then a ticker; non-fatal,
	// because a failed pass leaves the previous registration standing.
	g.Go(runUntilCanceled(ctx, func(ctx context.Context) error {
		return runPluginSyncLoop(ctx, c)
	}))

	// Platform registry sync: when the agent read plane is enabled, the hub
	// registers its own endpoint in the MCP registry, so an agent image can
	// attach the platform's own tools the same way it attaches a plugin's. One
	// pass at startup, then a ticker; non-fatal, because a failed pass leaves the
	// previous registration standing.
	g.Go(runUntilCanceled(ctx, func(ctx context.Context) error {
		return runSelfSyncLoop(ctx, c)
	}))

	// API HTTP server.
	g.Go(func() error {
		slog.Info("API server starting", "port", cfg.hubPort)
		if err := c.apiHTTPServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			return fmt.Errorf("API server: %w", err)
		}
		return nil
	})

	// Metrics HTTP server.
	g.Go(func() error {
		slog.Info("metrics server starting", "port", cfg.metricsPort)
		if err := c.metricsServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			return fmt.Errorf("metrics server: %w", err)
		}
		return nil
	})

	// Webhook-driven router.
	g.Go(runUntilCanceled(ctx, func(ctx context.Context) error {
		return c.rtr.Run(ctx)
	}))

	// Cron emitter.
	g.Go(runUntilCanceled(ctx, func(ctx context.Context) error {
		return c.cronEmitter.Run(ctx)
	}))

	// K8s manager (cache + informers).
	g.Go(runUntilCanceled(ctx, func(ctx context.Context) error {
		slog.Info("starting manager for cache and informers")
		return c.mgr.Start(ctx)
	}))

	// Ownership backfill (one-shot after cache sync; non-fatal).
	g.Go(func() error {
		if err := runBackfill(ctx, c); err != nil {
			slog.Error("backfill", "error", err)
		}
		return nil
	})

	// Built-in agent image (one-shot after cache sync; non-fatal): a failed
	// seed only means the image picker starts empty, as before issue #88.
	g.Go(func() error {
		if err := runDefaultImageSeed(ctx, c, cfg.defaultAgentImage); err != nil {
			slog.Error("default agent image", "error", err)
		}
		return nil
	})

	// Skill delivery: the shared skills ConfigMap mirrors the skills
	// agents have enabled, not the whole registry. This pass runs once at
	// startup to prune catalogue entries (which is what frees the object
	// after it filled) and then keeps retrying anything that did not fit.
	g.Go(runUntilCanceled(ctx, func(ctx context.Context) error {
		return runSkillsDelivery(ctx, c)
	}))

	// Periodic token rollup and pruning (hourly, non-fatal).
	//
	// The rollup step runs FIRST and conversation pruning only follows it:
	// token_rollups must capture every complete UTC day before its
	// conversation rows age out, and one goroutine keeps that ordering
	// structural (issue #417). A failed rollup skips only the conversation
	// prune for that tick — the raw rows stay until a later sweep rolls them
	// up. Retentions come from the env (issue #417); raw retentions clamp a
	// non-positive value back to their defaults so a bad value can never mean
	// "delete everything", and a rollup retention of 0 means "keep forever".
	g.Go(runUntilCanceled(ctx, func(ctx context.Context) error {
		sweep := func(ctx context.Context) {
			notBefore := time.Time{}
			if cfg.tokenRollupRetentionDays > 0 {
				notBefore = time.Now().AddDate(0, 0, -cfg.tokenRollupRetentionDays)
			}
			rn, err := c.taskLogStore.RollupCompletedDays(ctx, notBefore)
			rollupOK := true
			if err != nil {
				rollupOK = false
				slog.Error("token rollup failed", "error", err)
			} else if rn > 0 {
				slog.Info("rolled up token usage for completed days", "rows", rn)
			}
			if cfg.tokenRollupRetentionDays > 0 {
				pn, err := c.taskLogStore.PruneTokenRollups(ctx, time.Duration(cfg.tokenRollupRetentionDays)*24*time.Hour)
				if err != nil {
					slog.Error("token rollup prune failed", "error", err)
				} else if pn > 0 {
					slog.Info("pruned old token rollups", "count", pn)
				}
			}
			n, err := c.taskLogStore.Prune(ctx, retentionOrDefault(cfg.taskLogRetentionDays, tasklogs.DefaultRetention))
			if err != nil {
				slog.Error("task log prune failed", "error", err)
			} else if n > 0 {
				slog.Info("pruned old task log entries", "count", n)
			}
			if rollupOK {
				cn, err := c.taskLogStore.PruneConversations(ctx, retentionOrDefault(cfg.conversationRetentionDays, tasklogs.ConversationRetention))
				if err != nil {
					slog.Error("conversation prune failed", "error", err)
				} else if cn > 0 {
					slog.Info("pruned old conversation messages", "count", cn)
				}
			} else {
				slog.Warn("skipped conversation prune this sweep: token rollup failed")
			}
			inv, err := c.invStore.Prune(ctx, retentionOrDefault(cfg.invocationRetentionDays, invocations.Retention))
			if err != nil {
				slog.Error("invocation prune failed", "error", err)
			} else if inv > 0 {
				slog.Info("pruned old invocations", "count", inv)
			}
			eventRows, err := c.eventQueue.Prune(ctx, retentionOrDefault(cfg.eventRetentionDays, eventqueue.DefaultRetention))
			if err != nil {
				slog.Error("event queue prune failed", "error", err)
			} else if eventRows > 0 {
				slog.Info("pruned old event queue rows", "count", eventRows)
			}
			si, err := c.signInStore.Prune(ctx, time.Now().Add(-signin.Retention))
			if err != nil {
				slog.Error("sign-in session prune failed", "error", err)
			} else if si > 0 {
				slog.Info("pruned old sign-in sessions", "count", si)
			}
		}
		// One pass at startup: after an upgrade that adds the rollup table
		// (migration 0038) the first sweep should not be an hour late — the
		// complete days inside the retention window get folded immediately,
		// and a restart mid-day is a no-op (ON CONFLICT DO NOTHING).
		sweep(ctx)
		ticker := time.NewTicker(1 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
				sweep(ctx)
			}
		}
	}))

	// Auth-event audit-trail retention (issue #116): hourly, non-fatal, same
	// cadence as task-log pruning. Age first (the privacy/compliance lever),
	// then the row cap (burst protection between sweeps); the cap keeps the
	// newest rows.
	g.Go(runUntilCanceled(ctx, func(ctx context.Context) error {
		retention := time.Duration(cfg.authEventRetentionDays) * 24 * time.Hour
		ticker := time.NewTicker(1 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
				n, err := c.auditEventStore.Prune(ctx, retention)
				if err != nil {
					slog.Error("auth event prune failed", "error", err)
				} else if n > 0 {
					slog.Info("pruned old auth events", "count", n)
				}
				n, err = c.auditEventStore.TrimToMax(ctx, cfg.authEventMaxRows)
				if err != nil {
					slog.Error("auth event trim failed", "error", err)
				} else if n > 0 {
					slog.Info("trimmed auth events to row cap", "count", n)
				}
			}
		}
	}))

	// Agent queue signals: publishes queue depth on Agent status for the operator
	// to scale on (see internal/queuesignal).
	g.Go(runUntilCanceled(ctx, func(ctx context.Context) error {
		return c.queueSignals.Run(ctx)
	}))

	// Pickup-deadline reaper (every 5m, non-fatal): tasks still pending past
	// their expires_at become 'expired' and the sender is notified through the
	// same path a failed task uses, so a queue behind an agent whose dispatch is
	// stopped stops growing silently (issue #236).
	//
	// The same tick fails the tasks the operator retired because their pod never
	// started (issue #342). That half is not gated on the pickup deadline being
	// enabled: a task whose image cannot be pulled is stuck whatever the expiry
	// setting says, and leaving it 'queued' is exactly the dead end the operator
	// just stopped from blocking the queue behind it.
	g.Go(runUntilCanceled(ctx, func(ctx context.Context) error {
		expiry := cfg.taskExpirySecs > 0
		if !expiry {
			slog.Info("task expiry reaper disabled", "TASK_EXPIRY_SECONDS", cfg.taskExpirySecs)
		} else {
			slog.Info("task expiry reaper started", "timeout", time.Duration(cfg.taskExpirySecs)*time.Second, "interval", 5*time.Minute)
		}
		slog.Info("stalled task reaper started", "interval", 5*time.Minute)
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
				if expiry {
					n, err := c.apiServer.ExpireQueuedTasks(ctx)
					if err != nil {
						slog.Error("task expiry reap failed", "error", err)
					} else if n > 0 {
						slog.Warn("expired queued tasks", "count", n)
					}
				}
				n, err := c.apiServer.FailStalledTasks(ctx)
				if err != nil {
					slog.Error("stalled task reap failed", "error", err)
				} else if n > 0 {
					slog.Warn("failed tasks whose pod never started", "count", n)
				}
			}
		}
	}))

	// Graceful shutdown: on ctx cancellation, shut down HTTP servers.
	// Returns the first non-nil shutdown error so g.Wait() surfaces it.
	g.Go(func() error {
		<-ctx.Done()
		slog.Info("shutting down")
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutdownCancel()
		if err := c.apiHTTPServer.Shutdown(shutdownCtx); err != nil {
			slog.Error("API server shutdown error", "error", err)
			return fmt.Errorf("API server shutdown: %w", err)
		}
		if err := c.metricsServer.Shutdown(shutdownCtx); err != nil {
			slog.Error("metrics server shutdown error", "error", err)
			return fmt.Errorf("metrics server shutdown: %w", err)
		}
		return nil
	})

	if err := g.Wait(); err != nil {
		slog.Error("hub stopped with error", "error", err)
		os.Exit(1)
	}
	slog.Info("hub stopped")
}
