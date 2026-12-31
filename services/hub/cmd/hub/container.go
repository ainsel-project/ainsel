package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/ainsel-project/ainsel/services/hub/internal/api"
	"github.com/ainsel-project/ainsel/services/hub/internal/auditevents"
	"github.com/ainsel-project/ainsel/services/hub/internal/authz"
	"github.com/ainsel-project/ainsel/services/hub/internal/channels"
	"github.com/ainsel-project/ainsel/services/hub/internal/chat"
	"github.com/ainsel-project/ainsel/services/hub/internal/cron"
	"github.com/ainsel-project/ainsel/services/hub/internal/egressrules"
	"github.com/ainsel-project/ainsel/services/hub/internal/eventqueue"
	"github.com/ainsel-project/ainsel/services/hub/internal/invocations"
	"github.com/ainsel-project/ainsel/services/hub/internal/mcpservers"
	"github.com/ainsel-project/ainsel/services/hub/internal/personas"
	"github.com/ainsel-project/ainsel/services/hub/internal/prometheus"
	"github.com/ainsel-project/ainsel/services/hub/internal/queuesignal"
	"github.com/ainsel-project/ainsel/services/hub/internal/router"
	"github.com/ainsel-project/ainsel/services/hub/internal/signin"
	"github.com/ainsel-project/ainsel/services/hub/internal/skills"
	"github.com/ainsel-project/ainsel/services/hub/internal/tasklogs"
	"github.com/ainsel-project/ainsel/services/hub/internal/telemetry"
	"github.com/ainsel-project/ainsel/services/hub/internal/triggerindex"
	"github.com/ainsel-project/ainsel/services/hub/internal/triggers"
	"github.com/ainsel-project/ainsel/services/hub/internal/usertokens"
	"github.com/ainsel-project/ainsel/services/hub/internal/workinghours"

	"github.com/jackc/pgx/v5/pgxpool"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// container owns all constructed resources for the hub process.
// It is unexported and lives in cmd/hub to keep the boot sequence
// explicit and easy to step through in a debugger.
type container struct {
	pool      *pgxpool.Pool
	mgr       ctrl.Manager
	apiClient client.Client
	namespace string
	// authzStore is the Postgres user/group registry. nil in auth mode "none",
	// which has no registry to write to — see apiAuthzStore for what the API
	// server is given instead.
	authzStore *authz.Store
	// apiAuthzStore is what the API server and the plugin syncer are wired
	// with. Never nil: mode "none" gets authz.NewPermissiveStore(), so the
	// authorization code path is the same one the configured modes run.
	apiAuthzStore api.AuthzStore
	authzChecker  *authz.Checker
	idx           *triggerindex.Index
	triggerStore  *triggers.Store
	channelStore  *channels.Store
	channels      *channels.Service
	channelRecon  *channels.Reconciler
	transfer      *channels.Transfer
	cronEmitter   *cron.Emitter
	eventQueue    *eventqueue.Store
	queueSignals  *queuesignal.Publisher
	// deliveryGate answers "may this agent be handed work right now?" from its
	// working hours. The queue signal is the only dispatch decision the hub makes,
	// and it asks here: no due-task ids means the operator creates no Job, so held
	// work never starts a pod.
	deliveryGate   *workinghours.Gate
	invStore       invocations.Store
	mcpSvc         *mcpservers.Service
	personaSvc     *personas.Service
	skillSvc       *skills.Service
	chatStore      *chat.Store
	apiServer      *api.Server
	userTokenStore *usertokens.Store
	signInStore    *signin.PgStore
	// telemetryStore answers the event metric panels from the hub's own records.
	// It is the backend those panels ask by default, so the console keeps its
	// charts on a hub with no Prometheus and reports the same figures with one.
	telemetryStore *telemetry.Store
	// authMode is the resolved HUB_AUTH_MODE ("oidc", "local", "oidc+local",
	// "none"). Resolved before the authz wiring because mode "none" has no
	// user registry.
	authMode      string
	rtr           *router.Router
	apiHTTPServer *http.Server
	metricsServer *http.Server
	promClient    *prometheus.Client
	taskLogStore  *tasklogs.Store
	// auditEventStore persists the auth-event audit trail (issue #116).
	auditEventStore *auditevents.Store
	// egressStore holds the egress allow-lists (issue #478).
	egressStore *egressrules.Store
}

// containerDeps holds optional injectable dependencies for testing.
// When a field is nil, newContainer constructs the real resource.
type containerDeps struct {
	mgr       ctrl.Manager
	apiClient client.Client
}

// containerConfig holds env-derived configuration for newContainer.
type containerConfig struct {
	dbURL       string
	namespace   string
	hubPort     string
	metricsPort string
	promURL     string
	// metricsSource is HUB_METRICS_SOURCE: which backend answers the event
	// metric panels. Empty means the default, the hub's own records. See
	// wireMetricsSource.
	metricsSource        string
	taskStartTimeoutSecs int
	// taskExpirySecs is the pickup deadline for queued tasks (TASK_EXPIRY_SECONDS,
	// default 1 day, 0 disables). A task still pending past it becomes 'expired'
	// and the sender is notified like a failed task (issue #236).
	taskExpirySecs         int
	connectorCfg           api.ConnectorConfig
	hubAllowInsecureNoAuth bool
	// Auth-event audit-trail retention (issue #116): rows older than
	// authEventRetentionDays are deleted, then the table is trimmed to
	// authEventMaxRows rows (newest kept).
	authEventRetentionDays int
	authEventMaxRows       int
	// defaultAgentImage is HUB_DEFAULT_AGENT_IMAGE: the container image the
	// built-in "AInsel Standard (Pi)" AgentImage points at. The chart sets it
	// to the release's own Pi runtime; empty disables seeding (issue #88).
	defaultAgentImage string
	// Retention overrides for the hourly prune loop (issue #417). Each is a
	// number of days parsed from its env var, 0 meaning "unset — use the
	// package default" (except the rollup, where 0 means "keep forever").
	// See envRetentionDays in wire.go.
	tokenRollupRetentionDays  int
	conversationRetentionDays int
	invocationRetentionDays   int
	taskLogRetentionDays      int
	eventRetentionDays        int
}

// newContainer constructs all hub resources in dependency order.
// On error it cleans up partially constructed resources.
func newContainer(ctx context.Context, cfg containerConfig, deps containerDeps) (*container, error) {
	c := &container{namespace: cfg.namespace}

	// --- Database ---
	pool, err := wireDB(ctx, cfg.dbURL)
	if err != nil {
		return nil, err
	}
	c.pool = pool

	// --- Event Queue ---
	c.eventQueue = eventqueue.NewStore(pool)
	// Stamped at enqueue time, so a later config change never retroactively
	// expires tasks an existing deployment already queued.
	c.eventQueue.SetTaskExpiry(time.Duration(cfg.taskExpirySecs) * time.Second)

	// --- AuthZ ---
	// The mode is resolved once, here: it decides whether there is a user
	// registry at all, and both the store wiring and the auth chain have to
	// agree on the answer.
	c.authMode, err = resolveAuthMode()
	if err != nil {
		return nil, err
	}
	c.authzStore, c.apiAuthzStore, c.authzChecker, err = wireAuthZ(ctx, pool, c.authMode)
	if err != nil {
		c.Close()
		return nil, err
	}

	// --- Kubernetes manager + client ---
	if deps.mgr != nil {
		c.mgr = deps.mgr
	} else {
		mgr, err := wireK8sManager(cfg.namespace)
		if err != nil {
			c.Close()
			return nil, err
		}
		c.mgr = mgr
	}

	if deps.apiClient != nil {
		c.apiClient = deps.apiClient
	} else {
		ac, err := wireAPIClient(c.mgr)
		if err != nil {
			c.Close()
			return nil, err
		}
		c.apiClient = ac
	}

	// --- Queue signals ---
	// Publishes per-agent queue depth onto Agent status, which is what lets the
	// operator scale pods on real work instead of a standing replica count. The
	// observer is registered on the store rather than at the enqueue call sites
	// (router, chat, cron, channel transfers) so a new publisher cannot forget to
	// wake somebody up.
	//
	// The lister is what makes the sweep survive a hub restart: the publisher's own
	// record of what it published is in-memory, so without a durable "who opted
	// into queue scaling" every idle agent would age its signal out and hold a pod
	// until it was handed work again.
	// The gate reads the window off the Agent CR at the moment of the question, so
	// nothing has to be told when a window opens: a kubectl edit takes effect on the
	// next look and a hub restart has no timers to restore.
	c.deliveryGate = workinghours.New(c.apiClient, cfg.namespace)
	c.queueSignals = queuesignal.New(c.eventQueue,
		queuesignal.NewK8sPatcher(c.apiClient, cfg.namespace),
		queuesignal.WithAgentLister(queuesignal.NewK8sAgentLister(c.apiClient, cfg.namespace)),
		queuesignal.WithGate(c.deliveryGate))
	c.eventQueue.SetQueueObserver(c.queueSignals.Observe)

	// --- Triggers ---
	c.idx = triggerindex.NewIndex()
	c.triggerStore = triggers.NewStore(pool)

	// --- Observability clients ---
	c.promClient = wirePrometheus(cfg.promURL)

	// --- Invocation store + cron emitter ---
	// Invocation history is persisted in Postgres so it survives hub
	// restarts — the event detail view reaches conversation transcripts
	// through invocation records, and an in-memory buffer lost them on
	// every restart. What is left of the in-memory store lives in the
	// invocationstest package as a test fake, not as a second supported store.
	c.invStore = invocations.NewPgStore(pool)
	slog.Info("invocation history store ready", "backend", "postgres", "retention", invocations.Retention)
	c.cronEmitter = cron.New(c.eventQueue, c.invStore)

	// --- Channels ---
	// The channel registry sits on top of the trigger registry and the event
	// queue: every connector and every agent owns a stream, and the transfers
	// recorded on those streams move events into inboxes no trigger matched.
	c.channelStore = channels.NewStore(pool)
	c.channels = channels.NewService(c.channelStore, c.eventQueue, c.triggerStore)
	c.channelRecon = channels.NewReconciler(c.channelStore, c.eventQueue,
		channels.NewKubeRegistry(c.apiClient, cfg.namespace))
	c.transfer = channels.NewTransfer(c.channels, c.eventQueue, c.invStore)
	c.cronEmitter.SetChannels(c.channels, c.transfer)
	// Persist last/next run times on every fire so the cron-trigger API and the
	// schedules UI serve live values instead of creation-time ones.
	c.cronEmitter.SetRunTimesSaver(func(ctx context.Context, id string, lastRun, nextRun time.Time) error {
		return c.triggerStore.UpdateCronTriggerRunTimes(ctx, id, &lastRun, &nextRun)
	})

	// --- Service layer ---
	c.mcpSvc = wireMCP(pool)
	c.personaSvc = wirePersonas(pool, c.apiClient, cfg.namespace)
	c.skillSvc = wireSkills(pool, c.apiClient, cfg.namespace)
	c.chatStore = chat.NewStore(pool)
	c.taskLogStore = tasklogs.NewStore(pool)
	c.auditEventStore = auditevents.NewStore(pool)
	c.egressStore = egressrules.NewStore(pool)
	c.telemetryStore = telemetry.NewStore(pool)

	// --- API server + auth middleware ---
	c.userTokenStore = usertokens.NewStore(pool)
	c.signInStore = signin.NewPgStore(pool)
	// The auth chain is composed first and handed to the server as a Deps
	// field: api.New is one step, so the chain cannot reach back into a
	// half-built server.
	plan, err := wireAuthPlan(ctx, c, cfg)
	if err != nil {
		c.Close()
		return nil, err
	}
	c.apiServer, err = wireAPIServer(c, cfg, plan)
	if err != nil {
		c.Close()
		return nil, err
	}

	// --- Router ---
	c.rtr = router.New(c.eventQueue, c.idx, c.apiServer, c.invStore, c.transfer)
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("create router: %w", err)
	}

	// --- HTTP servers ---
	c.metricsServer = wireMetricsServer(cfg.metricsPort)
	c.apiHTTPServer = wireHTTPServer(cfg.hubPort, c.apiServer)

	return c, nil
}

// Close releases all resources held by the container.
// The controller-runtime manager is not stopped here because it is
// stopped by cancelling the context passed to mgr.Start in main().
func (c *container) Close() {
	if c.pool != nil {
		c.pool.Close()
	}
}
