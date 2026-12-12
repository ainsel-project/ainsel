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
		connectorCfg:           api.LoadConnectorConfig(),
		hubAllowInsecureNoAuth: os.Getenv("HUB_ALLOW_INSECURE_NO_AUTH") == "true",
		defaultAgentImage:      os.Getenv("HUB_DEFAULT_AGENT_IMAGE"),
		// Retention levers (issue #417). The raw retentions default to the
		// package constants they replace — today's 7-day behaviour — so the
		// defaults stay in one place; 0 is a valid explicit value for all
		// four (rollup 0 = keep forever), hence envIntNonNegative.
		tokenRollupRetentionDays:  envIntNonNegative("HUB_TOKEN_ROLLUP_RETENTION_DAYS", 400),
		conversationRetentionDays: envIntNonNegative("HUB_CONVERSATION_RETENTION_DAYS", int(tasklogs.ConversationRetention.Hours()/24)),
		invocationRetentionDays:   envIntNonNegative("HUB_INVOCATION_RETENTION_DAYS", int(invocations.Retention.Hours()/24)),
		taskLogRetentionDays:      envIntNonNegative("HUB_TASK_LOG_RETENTION_DAYS", int(tasklogs.DefaultRetention.Hours()/24)),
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

	// Periodic task log pruning (hourly, non-fatal). The token rollup runs
	// first and conversation pruning waits on it (issue #417): the rollup is
	// what keeps a day's token totals alive after its conversation rows are
	// deleted, so a sweep that fails to roll up must not prune — the next
	// hour's sweep retries, and the raw retention's slack absorbs the miss.
	// The rollup step also runs once at startup so an upgrade does not leave
	// the completed days before the first tick unrolled.
	g.Go(runUntilCanceled(ctx, func(ctx context.Context) error {
		taskRetention := time.Duration(cfg.taskLogRetentionDays) * 24 * time.Hour
		conversationRetention := time.Duration(cfg.conversationRetentionDays) * 24 * time.Hour
		invocationRetention := time.Duration(cfg.invocationRetentionDays) * 24 * time.Hour
		ticker := time.NewTicker(1 * time.Hour)
		defer ticker.Stop()
		for {
			if err := runTokenRollupSweep(ctx, c.taskLogStore, cfg.tokenRollupRetentionDays); err != nil {
				slog.Error("token rollup failed", "error", err)
				// Ordering invariant (issue #417): conversations may only be
				// pruned after the completed days are rolled up, or a day
				// can age out unrolled. Skip this round's prune; the next
				// sweep retries.
				if !waitOrDone(ctx, ticker.C) {
					return ctx.Err()
				}
				continue
			}
			n, err := c.taskLogStore.Prune(ctx, taskRetention)
			if err != nil {
				slog.Error("task log prune failed", "error", err)
			} else if n > 0 {
				slog.Info("pruned old task log entries", "count", n)
			}
			cn, err := c.taskLogStore.PruneConversations(ctx, conversationRetention)
			if err != nil {
				slog.Error("conversation prune failed", "error", err)
			} else if cn > 0 {
				slog.Info("pruned old conversation messages", "count", cn)
			}
			if cfg.tokenRollupRetentionDays > 0 {
				rn, err := c.taskLogStore.PruneTokenRollups(ctx, cfg.tokenRollupRetentionDays)
				if err != nil {
					slog.Error("token rollup prune failed", "error", err)
				} else if rn > 0 {
					slog.Info("pruned old token rollups", "count", rn)
				}
			}
			inv, err := c.invStore.Prune(ctx, invocationRetention)
			if err != nil {
				slog.Error("invocation prune failed", "error", err)
			} else if inv > 0 {
				slog.Info("pruned old invocations", "count", inv)
			}
			si, err := c.signInStore.Prune(ctx, time.Now().Add(-signin.Retention))
			if err != nil {
				slog.Error("sign-in session prune failed", "error", err)
			} else if si > 0 {
				slog.Info("pruned old sign-in sessions", "count", si)
			}
			if !waitOrDone(ctx, ticker.C) {
				return ctx.Err()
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

// runTokenRollupSweep folds every complete UTC day still within the rollup
// retention into token_rollups (idempotent per day — see
// tasklogs.Store.RollupTokenDays). retentionDays <= 0 rolls up the whole
// retained history, which pairs with the prune step skipping its delete at
// 0: the aggregate table then keeps everything forever.
func runTokenRollupSweep(ctx context.Context, store *tasklogs.Store, retentionDays int) error {
	today := utcMidnight(time.Now())
	fromDay := time.Time{}
	if retentionDays > 0 {
		// Bound the scan to the days the rollup still keeps. PruneTokenRollups
		// deletes day < today-retentionDays, so today-retentionDays is the
		// oldest retained day — the same day the scan must start at. (Re-
		// rolling an already-pruned day is harmless: there are no rows left.)
		fromDay = today.AddDate(0, 0, -retentionDays)
	}
	n, err := store.RollupTokenDays(ctx, fromDay, today)
	if err != nil {
		return err
	}
	if n > 0 {
		slog.Info("rolled up token usage", "rows", n)
	}
	return nil
}

// utcMidnight truncates t to UTC midnight.
func utcMidnight(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// waitOrDone blocks until the ticker fires or the context is done, returning
// false when the context won.
func waitOrDone(ctx context.Context, tickerC <-chan time.Time) bool {
	select {
	case <-ctx.Done():
		return false
	case <-tickerC:
		return true
	}
}
