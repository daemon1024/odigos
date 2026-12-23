// Command insights is the entrypoint for the odigos-enterprise-insights
// service. It boots the HTTP API (consumed by the UI) and the OTLP gRPC
// receiver (fed by the Odigos gateway), both backed by Postgres, and
// optionally the interrogation feature (see internal/interrogation).
package main

import (
	"context"
	"errors"
	"log/slog"
	stdhttp "net/http"

	// Registers the /debug/pprof/* handlers.
	_ "net/http/pprof"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/odigos-io/odigos/api/k8sconsts"
	"github.com/odigos-io/odigos/common"
	commonlogger "github.com/odigos-io/odigos/common/logger"
	"github.com/odigos-io/odigos/k8sutils/pkg/env"

	apihttp "github.com/odigos-io/odigos/insights/internal/api/http"
	"github.com/odigos-io/odigos/insights/internal/cache"
	"github.com/odigos-io/odigos/insights/internal/db/postgres"
	"github.com/odigos-io/odigos/insights/internal/db/postgres/migrate"
	"github.com/odigos-io/odigos/insights/internal/engine"
	"github.com/odigos-io/odigos/insights/internal/interrogation"
	"github.com/odigos-io/odigos/insights/internal/interrogation/controllers"
	"github.com/odigos-io/odigos/insights/internal/interrogation/runner"
	"github.com/odigos-io/odigos/insights/internal/leader"
	"github.com/odigos-io/odigos/insights/internal/metrics"
	"github.com/odigos-io/odigos/insights/internal/notify"
	"github.com/odigos-io/odigos/insights/internal/notify/sinks"
	"github.com/odigos-io/odigos/insights/internal/otlp"
	"github.com/odigos-io/odigos/insights/internal/repo"
	"github.com/odigos-io/odigos/odigosauth"
	"k8s.io/apimachinery/pkg/api/resource"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/client/config"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"
)

const (
	componentName = "insights"

	httpAddr = ":8080"
	otlpAddr = ":4317"

	// pprofPort exposes the net/http/pprof endpoints on a dedicated port so
	// profiles can be pulled via a port-forward. 6060 matches the port used by
	// the other Odigos services.
	pprofPort = 6060

	// envPostgresDSN names the env var holding the Postgres connection URI
	// (postgres://user:pass@host:5432/db). The Helm chart takes it from the
	// bundled Postgres Secret or from the external database settings.
	envPostgresDSN = "POSTGRES_DSN"

	// envPostgresVolumeSize is the bundled database's volume size (a k8s
	// quantity such as 8Gi), so the Storage page can report how full it is.
	envPostgresVolumeSize = "POSTGRES_VOLUME_SIZE"

	// leaderLease elects the one replica that runs the singleton jobs: the
	// findings notifier, recommendation sweeps, retention, and, when enabled,
	// the interrogation loop. The chart grants leases get/create/update.
	leaderLease = "odigos-insights-leader"

	// Interrogation feature. The Helm chart sets these only when
	// insights.interrogation.enabled is true. INTERROGATION_ENABLED, set to any
	// value, turns on the call-tree writer, which reads profile stacks from
	// odigos-cache in the insights namespace, the interrogation endpoints and
	// the leader's interrogation loop and supervisor.
	envInterrogationEnabled          = "INTERROGATION_ENABLED"
	envInterrogationLiteLLMMasterKey = "INTERROGATION_LITELLM_MASTER_KEY"
)

// getLogLevel reads ODIGOS_LOG_LEVEL, defaulting to "info" when unset.
func getLogLevel() string {
	if lvl := os.Getenv("ODIGOS_LOG_LEVEL"); lvl != "" {
		return lvl
	}
	return "info"
}

func main() {
	// `insights migrate` applies pending schema migrations and exits. It runs
	// once per rollout from the Helm migration Job (never from serving replicas)
	// so replicas can scale without racing on DDL. Handle it before any serving
	// setup and before the enterprise-token check.
	if len(os.Args) > 1 && os.Args[1] == "migrate" {
		os.Exit(runMigrate())
	}

	commonlogger.Init(getLogLevel(), componentName)
	log := commonlogger.LoggerCompat()
	log.Info("starting odigos insights service")

	// Hard-fail at startup if the enterprise token is missing or invalid.
	odigosauth.AssertEnterpriseOdigosToken(log)

	dsn := os.Getenv(envPostgresDSN)
	if dsn == "" {
		log.Error("missing required env var", "var", envPostgresDSN)
		os.Exit(1)
	}
	icfg := interrogationFromEnv()

	rootCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// pprof server for CPU/heap/goroutine profiling.
	go func() {
		if err := common.StartPprofServer(rootCtx, commonlogger.ToLogr(), pprofPort); err != nil {
			log.Error("failed to start pprof server", "error", err)
		} else {
			log.Info("pprof server exited")
		}
	}()

	// Open the repository. The pool connects lazily, so we can build the router
	// and serve health checks immediately, then wait for the DB without crashing.
	r, pg, closeRepo, err := openRepo(dsn, log)
	if err != nil {
		log.Error("failed to open repository", "error", err)
		os.Exit(1)
	}
	defer closeRepo()

	// Build the router up front. Its two health endpoints report correct status
	// regardless of DB state: /healthz (liveness) is always 200 while the process
	// is up, and /readyz (readiness) is 503 until the DB is reachable and the
	// schema is initialized.
	router, apiHandle := apihttp.NewRouter(r, log)

	// Findings integrations: the backend catalog serves the API on
	// every replica; the dispatcher that actually sends runs on the leader only
	// (see runNotifier below, after the schema is ready).
	integrationRegistry := sinks.NewRegistry(notify.DefaultDeps())
	apiHandle.SetIntegrationRegistry(integrationRegistry)

	// Interrogations follow interrogation. Any replica takes a start, stop or
	// extend, so every replica opens the session store; the writes answer
	// 503 until it is open. The leader's supervisor uses the same store, and
	// it is closed on shutdown after the HTTP server.
	var sessions atomic.Pointer[interrogation.Sessions]
	// Every replica keeps the open runs in memory, whichever replica started
	// them, for the trace path to read.
	var activeInterrogations interrogation.ActiveInterrogations
	if icfg.enabled {
		cfg := apihttp.InterrogationsConfig{
			Enabled:         true,
			ModelConfigured: icfg.liteLLMMasterKey != "",
		}
		if rules, writer, err := interrogationRuleClients(rootCtx, log); err != nil {
			log.Warn("interrogation rules unavailable; the reads and writes of them answer not ready", "error", err)
		} else {
			cfg.Rules, cfg.RuleWriter = rules, writer
		}
		apiHandle.SetInterrogations(cfg)
		go openInterrogationSessions(rootCtx, log, dsn, &sessions, func(s *interrogation.Sessions) {
			cfg.Sessions = s
			apiHandle.SetInterrogations(cfg)
			reloadActive := func(ctx context.Context) error {
				before := activeInterrogations.IDs()
				if err := activeInterrogations.Reload(ctx, s); err != nil {
					return err
				}
				if after := activeInterrogations.IDs(); !slices.Equal(before, after) {
					log.Info("active interrogations changed", "ids", after)
				}
				return nil
			}
			if err := reloadActive(rootCtx); err != nil {
				log.Warn("failed to load active interrogations; retrying on the next reload", "error", err)
			}
			startSnapshotReloaders(rootCtx, log,
				snapshotReload{name: "active interrogations", interval: interrogation.ActiveReloadInterval, reload: reloadActive})
		})
	} else {
		apiHandle.SetInterrogations(apihttp.InterrogationsConfig{})
	}

	httpSrv := &stdhttp.Server{
		Addr:              httpAddr,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
	}
	httpErrCh := make(chan error, 1)
	go func() {
		log.Info("http server listening", "addr", httpAddr)
		if err := httpSrv.ListenAndServe(); err != nil && err != stdhttp.ErrServerClosed {
			httpErrCh <- err
		}
		close(httpErrCh)
	}()

	// Wait for the DB and the migration Job's schema (retrying). Liveness is
	// already served, so a slow DB or not-yet-run migration keeps /readyz at 503
	// without killing the pod. Returns an error only on a shutdown signal mid-wait.
	if err := waitForSchemaReady(rootCtx, log, r, pg.SchemaReady); err != nil {
		log.Info("shutting down before database became ready", "reason", err)
		shutdownHTTP(httpSrv, log)
		return
	}

	// The trace path reads these snapshots instead of the DB. runSnapshotReloader
	// keeps them fresh, so edits apply without a restart.
	learningCfg, err := engine.LoadLearningConfig(rootCtx, r)
	if err != nil {
		log.Warn("failed to load learning policies; classes fall back to the count-only default", "error", err)
	}

	alertCfg, err := engine.LoadAlertConfig(rootCtx, r)
	if err != nil {
		log.Warn("failed to load alert policies; anomaly alerting is off until the next reload", "error", err)
	}

	eng := engine.New(r, log, learningCfg, alertCfg)
	eng.SetActiveInterrogations(&activeInterrogations)

	if icfg.enabled {
		redisEndpoint := k8sconsts.OdigosCacheEndpoint(env.GetCurrentNamespace())
		ic, err := interrogation.Open(redisEndpoint, pg, log)
		if err != nil {
			log.Warn("interrogation call-tree writer unavailable; java-ebpf profile correlation disabled",
				"redis_endpoint", redisEndpoint, "error", err)
		} else {
			eng.SetInterrogation(ic)
			defer func() {
				if err := ic.Close(); err != nil {
					log.Warn("interrogation call-tree writer close failed", "error", err)
				}
			}()
		}
	}

	guardrailCfg, err := engine.LoadGuardrailConfig(rootCtx, r)
	if err != nil {
		log.Warn("failed to load service guardrails; guardrail enforcement is off until the next reload", "error", err)
	}
	eng.SetGuardrailConfig(guardrailCfg)

	systemCfg, err := engine.LoadSystemConfig(rootCtx, r)
	if err != nil {
		log.Warn("failed to load system settings; using compiled defaults until the next reload", "error", err)
	}
	eng.SetSystemConfig(systemCfg)
	if err := eng.SyncTransactionAdmission(rootCtx); err != nil {
		log.Warn("failed to seed the per-service transaction index; the cap counts only this replica's admissions until the next reload", "error", err)
	}

	if err := eng.ReloadVersions(rootCtx); err != nil {
		log.Warn("failed to load source versions; until the next reload every source's first tag here counts as its first version", "error", err)
	}

	startSnapshotReloaders(rootCtx, log,
		snapshotReload{name: "learning policies", interval: snapshotReloadInterval, reload: func(ctx context.Context) error { return learningCfg.Reload(ctx, r) }},
		snapshotReload{name: "alert policies", interval: snapshotReloadInterval, reload: eng.ReloadAlertConfig},
		snapshotReload{name: "service guardrails", interval: snapshotReloadInterval, reload: eng.ReloadGuardrailConfig},
		snapshotReload{name: "system settings", interval: snapshotReloadInterval, reload: eng.ReloadSystemConfig},
		snapshotReload{name: "source versions", interval: snapshotReloadInterval, reload: eng.ReloadVersions},
	)

	// Engine-backed admin for REST writes.
	apiHandle.SetAdmin(eng)

	// The engine learns baselines in memory to keep the DB off the per-trace
	// path. This background flusher persists that learning in batches on a timer
	// (and once more on shutdown), so DB writes track the flush interval, not the
	// trace rate.
	flusherCtx, stopFlusher := context.WithCancel(rootCtx)
	flusherDone := make(chan struct{})
	go func() {
		eng.RunBaselineFlusher(flusherCtx)
		close(flusherDone)
	}()
	// Same idea for sample traces (examples and finding evidence): the ingest
	// path only queues them, and this goroutine writes them in batches.
	sampleWriterDone := make(chan struct{})
	go func() {
		eng.RunSampleWriter(flusherCtx)
		close(sampleWriterDone)
	}()
	// Singleton jobs run only on the replica holding the Lease: the findings
	// notifier (delivering a finding twice is wrong), the recommendation
	// miner (one miner serves the queued requests and the periodic sweeps;
	// requests handled on a follower are picked up by the leader's next sweep),
	// the retention job that expires old samples and delivery attempts, and the
	// interrogation loop when that feature is enabled. One campaign covers all of
	// them. Shutdown waits on leaderDone so the elector releases the lease
	// before the process exits.
	leaderDone := make(chan struct{})
	go func() {
		defer close(leaderDone)
		runLeaderJobs(rootCtx, log, r, pg, dsn, icfg, integrationRegistry, eng, sessions.Load)
	}()

	otlpSrv := otlp.NewServer(otlpAddr, eng, log)
	otlpErrCh, err := otlpSrv.Start()
	if err != nil {
		log.Error("failed to start OTLP server", "error", err)
		stop()
		<-leaderDone
		shutdownHTTP(httpSrv, log)
		os.Exit(1)
	}

	// Token expiration is a fatal shutdown trigger, like other enterprise services.
	expirationCh, tokenErr := odigosauth.TokenExpirationChannel()
	if tokenErr != nil {
		log.Warn("token expiration channel unavailable", "error", tokenErr)
		expirationCh = nil
	}

	select {
	case <-rootCtx.Done():
		log.Info("shutdown signal received")
	case err := <-httpErrCh:
		log.Error("http server stopped", "error", err)
	case err := <-otlpErrCh:
		log.Error("otlp server stopped", "error", err)
	case <-expirationCh:
		log.Info("enterprise token expired; shutting down. contact Odigos support to renew.")
	}

	// Stop accepting traces first, then drain the last baseline deltas and
	// queued sample traces before exiting (stopFlusher triggers the final flush
	// of both RunBaselineFlusher and RunSampleWriter).
	otlpSrv.Stop()
	stopFlusher()
	// Cancelling the root context stops the leader jobs and releases the lease
	// so another replica can take over without waiting for it to expire.
	stop()
	<-flusherDone
	<-sampleWriterDone
	<-leaderDone
	shutdownHTTP(httpSrv, log)
	if s := sessions.Load(); s != nil {
		s.Close()
	}
	log.Info("insights service exited")
}

// interrogationConfig is the interrogation feature's environment, read once
// at startup.
type interrogationConfig struct {
	enabled          bool
	liteLLMMasterKey string
}

func interrogationFromEnv() interrogationConfig {
	_, enabled := os.LookupEnv(envInterrogationEnabled)
	return interrogationConfig{
		enabled:          enabled,
		liteLLMMasterKey: strings.TrimSpace(os.Getenv(envInterrogationLiteLLMMasterKey)),
	}
}

// interrogationRuleClients starts, on this replica, the cache the API reads
// the runs' InstrumentationRules from, and returns it with the client the
// API enables and disables them through. The leader's manager has a cache
// of its own; this one is label-selected so the UI's polls never list the
// API server.
func interrogationRuleClients(ctx context.Context, log *commonlogger.OdigosLogger) (client.Reader, client.Client, error) {
	rc, err := ctrlconfig.GetConfig()
	if err != nil {
		return nil, nil, err
	}
	ctrllog.SetLogger(commonlogger.ToLogr())
	c, err := controllers.NewRuleCache(ctx, rc)
	if err != nil {
		return nil, nil, err
	}
	w, err := controllers.NewDirectClient(rc)
	if err != nil {
		return nil, nil, err
	}
	go func() {
		if err := c.Start(ctx); err != nil {
			log.Error("interrogation rule cache stopped", "error", err)
		}
	}()
	return c, w, nil
}

// DB connection retry policy. The backoff grows by dbRetryStep each failed
// attempt and caps at dbRetryMax, so a database that comes up late or briefly
// disappears never crashes the service.
const (
	dbRetryInitial = 2 * time.Second
	dbRetryStep    = 2 * time.Second
	dbRetryMax     = 15 * time.Second

	// dbRetryLogEvery bounds retry logging while the DB is down: the first
	// failure logs immediately, then at most one line per interval, so the log
	// isn't flooded on every attempt.
	dbRetryLogEvery = 60 * time.Second
)

// openRepo constructs the Postgres-backed repository without requiring the DB
// to be up (the pool connects lazily). It returns the wrapped repo for queries,
// the concrete repo for its schema check and retention job, and a close func.
func openRepo(dsn string, log *commonlogger.OdigosLogger) (repo.Repository, *postgres.Repo, func(), error) {
	var opts []postgres.Option
	if size := os.Getenv(envPostgresVolumeSize); size != "" {
		if q, err := resource.ParseQuantity(size); err == nil && q.Value() > 0 {
			opts = append(opts, postgres.WithVolumeBytes(uint64(q.Value())))
		} else {
			log.Warn("ignoring invalid volume size", "var", envPostgresVolumeSize, "value", size)
		}
	}
	r, err := postgres.Open(dsn, engine.NewBaselineCodec(), opts...)
	if err != nil {
		return nil, nil, func() {}, err
	}
	closeRepo := func() {
		if err := r.Close(); err != nil {
			log.Warn("failed to close postgres", "error", err)
		}
	}
	// Order matters: the policy cache wraps the metrics layer, which wraps the
	// real DB repo, so a cache hit returns before the metrics layer and the
	// DB-call metric counts only true misses. Transaction identity is resolved
	// in-memory by the engine and write-behind flushed - no per-trace txn cache.
	return cache.WrapPolicies(metrics.WrapRepo(r)), r, closeRepo, nil
}

// waitForSchemaReady blocks until the DB is reachable AND the migration Job has
// applied the schema (both retried with backoff). Ping alone isn't enough: the
// bundled Postgres can be up while the migration Job is still running. Returns
// the context error only when ctx is cancelled mid-wait.
func waitForSchemaReady(
	ctx context.Context,
	log *commonlogger.OdigosLogger,
	r repo.Repository,
	schemaReady func(context.Context) error,
) error {
	delay := dbRetryInitial
	var lastLog time.Time
	for attempt := 1; ; attempt++ {
		checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := r.Ping(checkCtx)
		if err == nil {
			err = schemaReady(checkCtx)
		}
		cancel()
		if err == nil {
			log.Info("database repository ready", "attempts", attempt)
			return nil
		}
		now := time.Now()
		if lastLog.IsZero() || now.Sub(lastLog) >= dbRetryLogEvery {
			log.Warn("waiting for database and schema migrations", "attempt", attempt, "retry_in", delay.String(), "error", err)
			lastLog = now
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		if delay < dbRetryMax {
			delay += dbRetryStep
			if delay > dbRetryMax {
				delay = dbRetryMax
			}
		}
	}
}

// openInterrogationSessions opens the interrogation session store, retrying
// with the repository's backoff, stores it in sessions and passes it to
// opened.
func openInterrogationSessions(ctx context.Context, log *commonlogger.OdigosLogger, dsn string, sessions *atomic.Pointer[interrogation.Sessions], opened func(*interrogation.Sessions)) {
	delay := dbRetryInitial
	var lastLog time.Time
	for {
		openCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		s, err := interrogation.OpenSessions(openCtx, dsn)
		cancel()
		if err == nil {
			sessions.Store(s)
			opened(s)
			return
		}
		if now := time.Now(); lastLog.IsZero() || now.Sub(lastLog) >= dbRetryLogEvery {
			log.Warn("interrogation session store unavailable", "retry_in", delay.String(), "error", err)
			lastLog = now
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(delay+dbRetryStep, dbRetryMax)
	}
}

// runMigrate applies pending schema migrations and returns a process exit code.
// It backs the `insights migrate` entrypoint, run once per rollout by the Helm
// migration Job. Postgres may still be starting, so it retries with the
// service's backoff until migrations succeed or the process is signalled; the
// Job's activeDeadlineSeconds bounds a genuinely stuck run.
func runMigrate() int {
	commonlogger.Init(getLogLevel(), componentName)
	log := commonlogger.LoggerCompat()

	dsn := os.Getenv(envPostgresDSN)
	if dsn == "" {
		log.Error("missing required env var", "var", envPostgresDSN)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	delay := dbRetryInitial
	var lastLog time.Time
	for attempt := 1; ; attempt++ {
		if err := migrate.Apply(dsn); err == nil {
			log.Info("schema migrations applied", "attempts", attempt)
			return 0
		} else {
			now := time.Now()
			if lastLog.IsZero() || now.Sub(lastLog) >= dbRetryLogEvery {
				log.Warn("migration failed, retrying (postgres may be starting)", "attempt", attempt, "retry_in", delay.String(), "error", err)
				lastLog = now
			}
		}

		select {
		case <-ctx.Done():
			log.Error("aborting migrations before completion", "reason", ctx.Err())
			return 1
		case <-time.After(delay):
		}
		if delay < dbRetryMax {
			delay += dbRetryStep
			if delay > dbRetryMax {
				delay = dbRetryMax
			}
		}
	}
}

// snapshotReload is one in-memory snapshot of database state, reloaded every
// interval.
type snapshotReload struct {
	name     string
	interval time.Duration
	reload   func(context.Context) error
}

// snapshotReloadInterval is how often the engine's policy snapshots reload.
const snapshotReloadInterval = 30 * time.Second

// startSnapshotReloaders reloads each snapshot on its own ticker, in its own
// goroutine, until ctx is done, so a slow snapshot does not delay the others.
func startSnapshotReloaders(ctx context.Context, log *commonlogger.OdigosLogger, reloads ...snapshotReload) {
	for _, s := range reloads {
		go runSnapshotReloader(ctx, log, s)
	}
}

// runSnapshotReloader reloads one snapshot every s.interval. A failed reload
// keeps the snapshot's previous state.
func runSnapshotReloader(ctx context.Context, log *commonlogger.OdigosLogger, s snapshotReload) {
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.reload(ctx); err != nil {
				log.Warn("failed to reload "+s.name+"; keeping previous snapshot", "error", err)
			}
		}
	}
}

// runLeaderJobs runs the singleton jobs on the replica holding the leader
// Lease, each in its own goroutine so a long mining sweep never delays a
// notifier tick or the interrogation loop. Losing the lease cancels them
// all. Outside a cluster (no in-cluster credentials) they run
// unconditionally, which is the local single-process case. Interrogation
// joins the slice when it is enabled. Its call trees, runs and requested
// probes are stored in the same Postgres as insights.
func runLeaderJobs(ctx context.Context, log *commonlogger.OdigosLogger, r repo.Repository, pg *postgres.Repo, dsn string, icfg interrogationConfig,
	reg *notify.Registry, eng *engine.Engine, sessions func() *interrogation.Sessions) {
	dispatcher := notify.NewDispatcher(r, reg, slog.New(commonlogger.NewSlogHandler("notifier")), leader.Identity(), notify.PollInterval, notify.DefaultOverlap)
	retentionLog := slog.New(commonlogger.NewSlogHandler("retention"))
	retention := func(ctx context.Context) { pg.RunRetention(ctx, retentionLog) }
	jobs := []func(context.Context){dispatcher.Run, eng.RunRecommendationMiner, retention}
	if icfg.enabled {
		opts := runner.Options{
			Log:              log,
			PostgresDSN:      dsn,
			RedisEndpoint:    k8sconsts.OdigosCacheEndpoint(env.GetCurrentNamespace()),
			CallTreeStore:    pg,
			LiteLLMMasterKey: icfg.liteLLMMasterKey,
			Repo:             r,
			Sessions:         sessions,
			Samples:          engine.NewInterrogationSamples(r),
		}
		jobs = append(jobs, func(ctx context.Context) { runInterrogationRunner(ctx, log, opts) })
	}
	run := func(ctx context.Context) {
		var wg sync.WaitGroup
		for _, job := range jobs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				job(ctx)
			}()
		}
		wg.Wait()
	}

	elector, err := leader.New(leader.Config{LeaseName: leaderLease}, slog.New(commonlogger.NewSlogHandler("leader")))
	switch {
	case err == nil:
		elector.Run(ctx, run, metrics.SetLeader)
	case errors.Is(err, leader.ErrNotInCluster):
		log.Info("leader jobs running without leader election (not in a cluster)")
		metrics.SetLeader(true)
		run(ctx)
	default:
		log.Error("leader jobs disabled: leader election unavailable", "error", err)
	}
}

// runInterrogationRunner runs the interrogation loop and supervisor until ctx
// is done, restarting them with the repository's backoff when they stop, so
// queued runs are not left until the next leadership term.
func runInterrogationRunner(ctx context.Context, log *commonlogger.OdigosLogger, opts runner.Options) {
	delay := dbRetryInitial
	for {
		err := runner.Run(ctx, opts)
		if ctx.Err() != nil {
			return
		}
		log.Error("interrogation loop stopped; restarting", "error", err, "retry_in", delay.String())
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(delay+dbRetryStep, dbRetryMax)
	}
}

// shutdownHTTP gracefully shuts the HTTP server down within a 10s deadline.
func shutdownHTTP(srv *stdhttp.Server, log *commonlogger.OdigosLogger) {
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Warn("http server shutdown error", "error", err)
	}
}
