package executorlocal

import (
	"context"
	"fmt"
	"time"

	"github.com/r314tive/pgdrill/internal/application/attemptdispatch"
	"github.com/r314tive/pgdrill/internal/application/executorrecovery"
	"github.com/r314tive/pgdrill/internal/application/executorrun"
	"github.com/r314tive/pgdrill/internal/application/executorstartup"
	"github.com/r314tive/pgdrill/internal/application/executorsupervisor"
	"github.com/r314tive/pgdrill/internal/application/executorwork"
	"github.com/r314tive/pgdrill/internal/application/heartbeatdelivery"
	"github.com/r314tive/pgdrill/internal/application/heartbeatintake"
	"github.com/r314tive/pgdrill/internal/application/terminalintake"
	"github.com/r314tive/pgdrill/internal/config"
	"github.com/r314tive/pgdrill/internal/model"
)

func (o *Owner) configure(resolver executorrun.ConfigResolver) error {
	stores, err := executorrun.NewLocalStores(o.options.OutputDir)
	if err != nil {
		return err
	}
	preparer, err := stores.EnginePreparer(stateProtectedResolver{resolver: resolver, options: o.options})
	if err != nil {
		return err
	}
	dispatch, err := attemptdispatch.New(o.controller)
	if err != nil {
		return err
	}
	terminal, err := terminalintake.New(o.controller, stores.History)
	if err != nil {
		return err
	}
	intake, err := heartbeatintake.New(o.controller)
	if err != nil {
		return err
	}
	delivery, err := heartbeatdelivery.New(o.journal, localHeartbeatClient{principal: o.options.ExecutorID, intake: intake})
	if err != nil {
		return err
	}
	runner, err := executorrun.New(o.journal, preparer, dispatch,
		heartbeatFactory{principal: o.options.ExecutorID, journal: o.journal, delivery: delivery},
		terminal, executorrun.Config{HeartbeatShutdownTimeout: 5 * time.Second, TerminalTimeout: 30 * time.Second})
	if err != nil {
		return err
	}
	recovery, err := executorrecovery.New(dispatch, stores.History, terminal)
	if err != nil {
		return err
	}
	recoveryWorkers, err := executorrecovery.NewWorkerFactory(o.options.ExecutorID, recovery,
		func(error) bool { return false }, executorrecovery.WorkerConfig{
			PollInterval: time.Second, InitialRetryDelay: time.Second, MaxRetryDelay: time.Second, MaxConsecutiveFailures: 1,
		})
	if err != nil {
		return err
	}
	workers, err := executorwork.New(o.options.ExecutorID, runner, recoveryWorkers)
	if err != nil {
		return err
	}
	supervisor, err := executorsupervisor.New(o.journal, workers, executorsupervisor.Config{
		PageLimit: 100, MaxWorkers: o.options.MaxWorkers, ShutdownTimeout: 2 * time.Minute, ReleaseTimeout: 10 * time.Second,
	})
	if err != nil {
		return err
	}
	observer, err := executorstartup.NewLocalObserver(o.controller)
	if err != nil {
		return err
	}
	startup, err := executorstartup.New(o.journal, observer, executorstartup.Config{
		ControllerID: o.options.ControllerID, PageLimit: 100,
	})
	if err != nil {
		return err
	}
	o.dispatch, o.startup, o.supervisor = dispatch, startup, supervisor
	return nil
}

type stateProtectedResolver struct {
	resolver executorrun.ConfigResolver
	options  Options
}

func (r stateProtectedResolver) Resolve(ctx context.Context, assignment attemptdispatch.Assignment) (executorrun.ResolvedConfig, error) {
	resolved, err := r.resolver.Resolve(ctx, assignment)
	if err != nil {
		return executorrun.ResolvedConfig{}, err
	}
	resolved.Config.Normalize()
	if resolved.Config.Target.Type == model.RestoreTargetLocal {
		for _, directory := range []string{r.options.ControllerDir, r.options.JournalDir} {
			if err := config.ValidateLocalStorageDirectory(resolved.Config.Target.WorkDir, directory); err != nil {
				return executorrun.ResolvedConfig{}, fmt.Errorf("controller and executor state must be outside the local restore target")
			}
		}
	}
	return resolved, nil
}
