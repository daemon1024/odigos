// Package runner runs the interrogation feature on the insights leader: the
// loop, which keeps call trees up to date and reconciles InstrumentationRules
// to the probes interrogations request, and the supervisor, which runs the
// interrogations someone starts.
//
// The caller runs this only on the insights leader replica, so rule writes
// stay single-writer. This package does not elect a leader.
package runner

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	commonlogger "github.com/odigos-io/odigos/common/logger"

	"github.com/odigos-io/odigos/insights/internal/interrogation"
	"github.com/odigos-io/odigos/insights/internal/interrogation/blocks"
	"github.com/odigos-io/odigos/insights/internal/interrogation/controllers"
	"github.com/odigos-io/odigos/insights/internal/interrogation/loop"
	"github.com/odigos-io/odigos/insights/internal/interrogation/model"
	"github.com/odigos-io/odigos/insights/internal/interrogation/store"
	"github.com/odigos-io/odigos/insights/internal/repo"
)

// Options configures the interrogation feature.
type Options struct {
	Log *commonlogger.OdigosLogger
	// PostgresDSN points at the insights Postgres, which holds the interrogation
	// tables next to the insights transaction inventory.
	PostgresDSN string
	// RedisEndpoint is the cacheDb Redis address (host:port) the loop flushes
	// call trees from (logical DB 1). When empty the flush is skipped.
	RedisEndpoint string
	// CallTreeStore is the insights Postgres repo the flush writes call trees
	// through. When nil the flush is skipped.
	CallTreeStore interrogation.CallTreeStore
	// LiteLLMMasterKey authenticates to odigos-litellm. When empty,
	// interrogations answer only the cases code answers.
	LiteLLMMasterKey string
	// MaxProbesPerWorkload caps distinct custom probes per workload. Zero uses
	// the loop default (20).
	MaxProbesPerWorkload int
	// Repo is the insights repository: the open interrogations, their probe
	// rows and the revert sweep.
	Repo repo.Repository
	// Sessions returns the interrogation session store, nil until it is
	// open. Interrogations do not run without it.
	Sessions func() *interrogation.Sessions
	// Samples reads the requests stored for an interrogation's rounds. When
	// nil, interrogations run without timings.
	Samples interrogation.Samples
}

// Run starts the InstrumentationRule cache, the interrogation loop and the
// interrogation supervisor, and blocks until ctx is cancelled or the
// controller manager fails. Call it only on the
// leader: losing leadership must cancel ctx so the loop and the cache stop.
func Run(ctx context.Context, opts Options) error {
	log := opts.Log
	if opts.PostgresDSN == "" {
		return errors.New("interrogation: missing Postgres DSN")
	}

	st, err := store.Open(opts.PostgresDSN) //nolint:contextcheck // the pool outlives this call; it is closed when Run returns
	if err != nil {
		return fmt.Errorf("interrogation: open store: %w", err)
	}
	defer func() {
		if err := st.Close(); err != nil {
			log.Warn("failed to close interrogation store", "error", err)
		}
	}()

	// Buffered by one so a burst of rule events coalesces into one reconcile.
	ruleEvents := make(chan struct{}, 1)
	mgr, err := controllers.CreateManager(controllers.Options{ //nolint:contextcheck // the manager runs on groupCtx through mgr.Start
		Logger: commonlogger.ToLogr(),
		OnRuleChange: func() {
			select {
			case ruleEvents <- struct{}{}:
			default:
			}
		},
	})
	if err != nil {
		return fmt.Errorf("interrogation: create manager: %w", err)
	}

	loopMgr := &loop.Manager{
		Client:               mgr.GetClient(),
		Store:                st,
		Log:                  log,
		MaxProbesPerWorkload: opts.MaxProbesPerWorkload,
		RuleEvents:           ruleEvents,
	}
	if strings.TrimSpace(opts.LiteLLMMasterKey) != "" {
		log.Info("interrogation litellm configured",
			"url", model.LiteLLMServiceURL,
			"model_alias", model.LiteLLMModelName,
		)
	} else {
		log.Warn("interrogation litellm master key missing; interrogations answer only their cases")
	}

	g, groupCtx := errgroup.WithContext(ctx)

	g.Go(func() error {
		log.Info("starting interrogation kube manager")
		if err := mgr.Start(groupCtx); err != nil {
			return fmt.Errorf("interrogation manager: %w", err)
		}
		return nil
	})

	g.Go(func() error {
		// Wait for the cache so List/Get in the loop hit memory.
		if ok := mgr.GetCache().WaitForCacheSync(groupCtx); !ok {
			return nil
		}
		log.Info("starting interrogation loop")
		waitForStore(groupCtx, log, st)
		if opts.RedisEndpoint != "" && opts.CallTreeStore != nil {
			flusher := interrogation.NewCallTreeFlusher(opts.RedisEndpoint, opts.CallTreeStore, log)
			defer func() {
				if err := flusher.Close(); err != nil {
					log.Warn("interrogation call tree flusher close failed", "error", err)
				}
			}()
			loopMgr.CallTreeFlusher = flusher
		} else {
			log.Warn("interrogation redis endpoint or call tree store unset; call tree flusher disabled")
		}
		// Started once the store is ready: interrogations write requested probes.
		g.Go(func() error {
			return runInterrogations(groupCtx, log, interrogationSetup(opts, loopMgr, st))
		})
		loopMgr.Run(groupCtx)
		return nil
	})

	return g.Wait()
}

const (
	dbRetryInitial  = 2 * time.Second
	dbRetryStep     = 2 * time.Second
	dbRetryMax      = 15 * time.Second
	dbRetryLogEvery = 60 * time.Second
)

// waitForStore retries Ping and SchemaReady until the migrate Job has
// created the interrogation tables, or ctx is cancelled.
func waitForStore(ctx context.Context, log *commonlogger.OdigosLogger, st *store.Client) {
	delay := dbRetryInitial
	var lastLog time.Time
	for attempt := 1; ; attempt++ {
		checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := st.Ping(checkCtx)
		if err == nil {
			err = st.SchemaReady(checkCtx)
		}
		cancel()
		if err == nil {
			log.Info("interrogation store ready", "attempts", attempt)
			return
		}
		now := time.Now()
		if lastLog.IsZero() || now.Sub(lastLog) >= dbRetryLogEvery {
			log.Warn("waiting for interrogation store", "attempt", attempt, "retry_in", delay.String(), "error", err)
			lastLog = now
		}
		select {
		case <-ctx.Done():
			return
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

// supervisor is the part of *interrogation.Supervisor runInterrogations uses.
type supervisor interface {
	Run(ctx context.Context)
}

// interrogationSetup builds the interrogation supervisor on the loop's
// manager and store.
func interrogationSetup(opts Options, loopMgr *loop.Manager, st *store.Client) func(context.Context) (supervisor, error) {
	// Built once and kept across retries: the model holds the call pause, which
	// a supervisor restart must not reset.
	var llm *interrogation.Model
	return func(ctx context.Context) (supervisor, error) {
		var sessions *interrogation.Sessions
		if opts.Sessions != nil {
			sessions = opts.Sessions()
		}
		if sessions == nil || opts.Repo == nil {
			return nil, errors.New("interrogation session store is not open")
		}
		deps := interrogation.Deps{Loop: loopMgr, Samples: opts.Samples, Store: st, Changes: opts.Repo, Cases: blocks.Cases()}
		// Without a key the workflow gets no model.
		if strings.TrimSpace(opts.LiteLLMMasterKey) != "" {
			if llm == nil {
				m, err := interrogation.NewModel(ctx, opts.LiteLLMMasterKey)
				if err != nil {
					return nil, err
				}
				llm = m
			}
			deps.Model = llm
		}
		return interrogation.NewSupervisor(interrogation.SupervisorConfig{ //nolint:contextcheck // the workflow's nodes take each invocation's context from ADK
			Deps:     deps,
			Runs:     opts.Repo,
			Sessions: sessions,
			Log:      opts.Log,
		})
	}
}

// runInterrogations runs the interrogation supervisor beside the loop until
// ctx is cancelled. It returns nil on every path: an error in the errgroup
// would stop the loop. A failed setup or a panic is logged and retried.
func runInterrogations(ctx context.Context, log *commonlogger.OdigosLogger, setup func(context.Context) (supervisor, error)) error {
	delay := dbRetryInitial
	var lastLog time.Time
	for attempt := 1; ; attempt++ {
		ran, err := superviseOnce(ctx, log, setup)
		if ctx.Err() != nil {
			return nil //nolint:nilerr // an error in the errgroup would stop the loop
		}
		if ran {
			delay = dbRetryInitial
		}
		now := time.Now()
		if lastLog.IsZero() || now.Sub(lastLog) >= dbRetryLogEvery {
			log.Warn("interrogations not running", "attempt", attempt, "retry_in", delay.String(), "error", err)
			lastLog = now
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(delay):
		}
		delay = min(delay+dbRetryStep, dbRetryMax)
	}
}

// superviseOnce sets the supervisor up and runs it. ran reports whether the
// setup succeeded.
func superviseOnce(ctx context.Context, log *commonlogger.OdigosLogger, setup func(context.Context) (supervisor, error)) (ran bool, err error) {
	defer func() {
		if p := recover(); p != nil {
			log.Error("interrogation supervisor panicked", "panic", p, "stack", string(debug.Stack()))
			err = fmt.Errorf("supervisor panicked: %v", p)
		}
	}()
	sup, err := setup(ctx)
	if err != nil {
		return false, err
	}
	log.Info("starting interrogation supervisor")
	sup.Run(ctx)
	return true, errors.New("supervisor stopped")
}
