package backtest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"strings"
	"time"

	"go-trade-bot/app/engine"
	"go-trade-bot/app/entities"
	"go-trade-bot/app/repository/candle"
	"go-trade-bot/app/strategies"
	"go-trade-bot/app/strategies/script"
	signal_usecase "go-trade-bot/app/usecase/signal"
	"go-trade-bot/internal/customerror"
	"go-trade-bot/internal/feed"
	"go-trade-bot/internal/indicators"
	"go-trade-bot/internal/memcache"
	"go-trade-bot/internal/metrics"
	"go-trade-bot/internal/metrics_provider"
	"go-trade-bot/internal/report"

	"gorm.io/datatypes"
)

type StrategyRepository interface {
	GetByID(ctx context.Context, id uint) (entities.Strategy, error)
}

type FundingRateRepository interface {
	ListInRange(ctx context.Context, symbol string, from, to time.Time) ([]entities.FundingRate, error)
}

type BacktestRepository interface {
	Create(ctx context.Context, run *entities.BacktestRun) error
	GetByID(ctx context.Context, id uint) (entities.BacktestRun, error)
	ListByStrategy(ctx context.Context, strategyID uint) ([]entities.BacktestRun, error)
	ListRecent(ctx context.Context, limit int) ([]entities.BacktestRun, error)
	ListRunsWithReport(ctx context.Context, strategyID uint) ([]entities.BacktestRun, error)
	Update(ctx context.Context, run entities.BacktestRun) error
	Delete(ctx context.Context, id uint) error
}

type ThresholdPolicy struct {
	MinSharpe      float64 `json:"min_sharpe"`
	MaxDrawdownPct float64 `json:"max_drawdown_pct"`
}

func DefaultThresholdPolicy() ThresholdPolicy {
	return ThresholdPolicy{
		MinSharpe:      0.8,
		MaxDrawdownPct: 20.0,
	}
}

type RunRequest struct {
	StrategyID     uint              `json:"strategy_id"`
	Symbol         string            `json:"symbol"`
	Timeframe      string            `json:"timeframe"`
	StartDate      time.Time         `json:"start_date"`
	EndDate        time.Time         `json:"end_date"`
	InitialCapital float64           `json:"initial_capital"`
	FillPolicy     engine.FillPolicy `json:"fill_policy"`
}

type WalkForwardRequest struct {
	StrategyID     uint              `json:"strategy_id"`
	Symbol         string            `json:"symbol"`
	Timeframe      string            `json:"timeframe"`
	StartDate      time.Time         `json:"start_date"`
	EndDate        time.Time         `json:"end_date"`
	InitialCapital float64           `json:"initial_capital"`
	TrainMonths    int               `json:"train_months"`
	TestMonths     int               `json:"test_months"`
	StepMonths     int               `json:"step_months"`
	FillPolicy     engine.FillPolicy `json:"fill_policy"`
	// CandidateSourceHash is stamped onto the persisted run (agents-platform
	// Phase B deploy gate): set by the gate runner when the in-memory
	// strategy passed to RunWalkForwardForStrategy carries a CANDIDATE
	// source rather than its saved one. Not settable over JSON.
	CandidateSourceHash string `json:"-"`
}

type WalkForwardTradeLogPayload struct {
	Trades  []metrics_provider.TradeLogEntry `json:"trades"`
	Windows []engine.WalkForwardWindow       `json:"windows"`
}

type BacktestUseCase struct {
	candleRepo      candle.Repository
	backtestRepo    BacktestRepository
	strategyRepo    StrategyRepository
	fundingRepo     FundingRateRepository
	metricsProvider metrics_provider.MetricsProvider
	policy          ThresholdPolicy
	reportsDir      string
	retentionLimit  int
	collector       *metrics.MetricsCollector
}

func NewBacktestUseCase(
	candleRepo candle.Repository,
	backtestRepo BacktestRepository,
	strategyRepo StrategyRepository,
	metricsProvider metrics_provider.MetricsProvider,
	policy ThresholdPolicy,
	reportsDir string,
	retentionLimit int,
) *BacktestUseCase {
	if reportsDir == "" {
		reportsDir = "reports"
	}
	if retentionLimit <= 0 {
		retentionLimit = 20
	}
	if policy.MinSharpe == 0 && policy.MaxDrawdownPct == 0 {
		policy = DefaultThresholdPolicy()
	}
	return &BacktestUseCase{
		candleRepo:      candleRepo,
		backtestRepo:    backtestRepo,
		strategyRepo:    strategyRepo,
		metricsProvider: metricsProvider,
		policy:          policy,
		reportsDir:      reportsDir,
		retentionLimit:  retentionLimit,
	}
}

func (u *BacktestUseCase) SetMetricsCollector(collector *metrics.MetricsCollector) {
	u.collector = collector
}

func (u *BacktestUseCase) SetFundingRateRepository(repo FundingRateRepository) {
	u.fundingRepo = repo
}

func (u *BacktestUseCase) Run(ctx context.Context, req RunRequest) (entities.BacktestRun, error) {
	startTimer := time.Now()
	strategyName := "unknown"
	defer func() {
		if u.collector != nil {
			duration := time.Since(startTimer).Seconds()
			u.collector.ObserveHistogram("backtest_run_duration_seconds", map[string]string{"strategy": strategyName, "is_walk_forward": "false"}, duration)
		}
	}()

	strat, req, err := u.prepareRun(ctx, req)
	if err != nil {
		return entities.BacktestRun{}, err
	}
	strategyName = strat.Name

	run, err := u.simulate(ctx, strat, req)
	if err != nil {
		return entities.BacktestRun{}, err
	}
	finished := time.Now().UTC()
	run.Status = entities.BacktestDone
	run.FinishedAt = &finished

	if err := u.backtestRepo.Create(ctx, &run); err != nil {
		return entities.BacktestRun{}, fmt.Errorf("failed to persist backtest run: %w", err)
	}

	// Not persisted (the association is already saved) - just lets the
	// immediate response include the strategy's name without a second
	// round trip to reload it via the repository's Preload("Strategy").
	run.Strategy = strat

	u.pruneReports(ctx, strat.ID)
	return run, nil
}

// Enqueue validates req exactly like Run (so a bad strategy/symbol/range is
// rejected immediately, not minutes later) and persists a queued
// BacktestRun carrying every parameter the worker needs. The caller then
// hands the returned run's ID to the asynq worker (B-02), which calls
// ExecuteQueued.
func (u *BacktestUseCase) Enqueue(ctx context.Context, req RunRequest) (entities.BacktestRun, error) {
	strat, req, err := u.prepareRun(ctx, req)
	if err != nil {
		return entities.BacktestRun{}, err
	}
	fillPolicyBytes, _ := json.Marshal(req.FillPolicy)
	run := entities.BacktestRun{
		StrategyID:     strat.ID,
		Symbol:         req.Symbol,
		Timeframe:      req.Timeframe,
		StartDate:      req.StartDate,
		EndDate:        req.EndDate,
		InitialCapital: req.InitialCapital,
		FillPolicyJSON: datatypes.JSON(fillPolicyBytes),
		Status:         entities.BacktestQueued,
		CreatedAt:      time.Now().UTC(),
	}
	if err := u.backtestRepo.Create(ctx, &run); err != nil {
		return entities.BacktestRun{}, fmt.Errorf("failed to persist queued backtest run: %w", err)
	}
	run.Strategy = strat
	return run, nil
}

// MarkEnqueueFailed records that a run stored by Enqueue could not be handed
// to the queue, so it is not left queued forever. No-op unless still queued.
func (u *BacktestUseCase) MarkEnqueueFailed(ctx context.Context, runID uint, cause error) error {
	run, err := u.backtestRepo.GetByID(ctx, runID)
	if err != nil {
		return err
	}
	if run.Status != entities.BacktestQueued {
		return nil
	}
	finished := time.Now().UTC()
	run.Status = entities.BacktestFailed
	run.ErrorMessage = "could not enqueue: " + cause.Error()
	run.FinishedAt = &finished
	return u.backtestRepo.Update(ctx, run)
}

// ExecuteQueued runs a backtest previously stored by Enqueue and records the
// outcome on the SAME row: queued -> running -> done | failed. A run that is
// no longer queued (a redelivered task, or one already finished) is skipped
// without error so asynq never executes the same backtest twice. A run
// failure is persisted as failed and also returned so the worker can log it.
func (u *BacktestUseCase) ExecuteQueued(ctx context.Context, runID uint) error {
	startTimer := time.Now()
	strategyName := "unknown"
	defer func() {
		if u.collector != nil {
			u.collector.ObserveHistogram("backtest_run_duration_seconds", map[string]string{"strategy": strategyName, "is_walk_forward": "false"}, time.Since(startTimer).Seconds())
		}
	}()

	queued, err := u.backtestRepo.GetByID(ctx, runID)
	if err != nil {
		return fmt.Errorf("failed to load backtest run %d: %w", runID, err)
	}
	if queued.Status != entities.BacktestQueued {
		return nil
	}

	started := time.Now().UTC()
	queued.Status = entities.BacktestRunning
	queued.StartedAt = &started
	if err := u.backtestRepo.Update(ctx, queued); err != nil {
		return fmt.Errorf("failed to mark backtest run %d running: %w", runID, err)
	}

	fail := func(cause error) error {
		if errors.Is(cause, context.DeadlineExceeded) {
			cause = fmt.Errorf("backtest timed out (raise the backtest timeout in Settings): %w", cause)
		}
		finished := time.Now().UTC()
		queued.Status = entities.BacktestFailed
		queued.ErrorMessage = cause.Error()
		queued.FinishedAt = &finished
		if uErr := u.backtestRepo.Update(context.WithoutCancel(ctx), queued); uErr != nil {
			return fmt.Errorf("%w (and failed to record the failure: %v)", cause, uErr)
		}
		return cause
	}

	strat, err := u.strategyRepo.GetByID(ctx, queued.StrategyID)
	if err != nil {
		return fail(fmt.Errorf("failed to load strategy %d: %w", queued.StrategyID, err))
	}
	strategyName = strat.Name

	if queued.IsWalkForward {
		result, err := u.executeQueuedWalkForward(ctx, queued, strat)
		if err != nil {
			return fail(err)
		}
		if err := u.backtestRepo.Update(ctx, result); err != nil {
			return fail(fmt.Errorf("failed to persist walk-forward run: %w", err))
		}
		u.pruneReports(ctx, strat.ID)
		return nil
	}

	var fillPolicy engine.FillPolicy
	if len(queued.FillPolicyJSON) > 0 {
		_ = json.Unmarshal(queued.FillPolicyJSON, &fillPolicy)
	}
	result, err := u.simulate(ctx, strat, RunRequest{
		StrategyID:     queued.StrategyID,
		Symbol:         queued.Symbol,
		Timeframe:      queued.Timeframe,
		StartDate:      queued.StartDate,
		EndDate:        queued.EndDate,
		InitialCapital: queued.InitialCapital,
		FillPolicy:     fillPolicy,
	})
	if err != nil {
		return fail(err)
	}

	finished := time.Now().UTC()
	result.ID = queued.ID
	result.Status = entities.BacktestDone
	result.StartedAt = queued.StartedAt
	result.FinishedAt = &finished
	result.CreatedAt = queued.CreatedAt
	result.FillPolicyJSON = queued.FillPolicyJSON
	if err := u.backtestRepo.Update(ctx, result); err != nil {
		return fail(fmt.Errorf("failed to persist backtest run: %w", err))
	}
	u.pruneReports(ctx, strat.ID)
	return nil
}

// prepareRun applies the request defaults, loads the strategy and checks the
// replay range holds candles. Shared by Run (sync) and Enqueue (async) so
// both reject bad input the same way.
func (u *BacktestUseCase) prepareRun(ctx context.Context, req RunRequest) (entities.Strategy, RunRequest, error) {
	if req.StrategyID == 0 {
		return entities.Strategy{}, req, fmt.Errorf("strategy_id is required")
	}
	if req.Symbol == "" {
		return entities.Strategy{}, req, fmt.Errorf("symbol is required")
	}
	if req.Timeframe == "" {
		req.Timeframe = "1m"
	}
	if req.InitialCapital <= 0 {
		req.InitialCapital = 1000.0
	}

	strat, err := u.strategyRepo.GetByID(ctx, req.StrategyID)
	if err != nil {
		return entities.Strategy{}, req, fmt.Errorf("failed to load strategy %d: %w", req.StrategyID, err)
	}

	if err := u.requireCandles(ctx, req.Symbol, req.Timeframe, req.StartDate, req.EndDate); err != nil {
		return entities.Strategy{}, req, err
	}
	return strat, req, nil
}

// simulate replays req against strat and returns the (unpersisted) result
// row: metrics, trade log, trace and HTML report. req must already have
// gone through prepareRun.
func (u *BacktestUseCase) simulate(ctx context.Context, strat entities.Strategy, req RunRequest) (entities.BacktestRun, error) {
	var executionTrace []script.TraceRecord
	replayRes, err := u.executeReplayWithMtM(ctx, strat, req.Symbol, req.Timeframe, req.StartDate, req.EndDate, req.InitialCapital, req.FillPolicy, &executionTrace)
	if err != nil {
		return entities.BacktestRun{}, fmt.Errorf("backtest execution failed: %w", err)
	}
	tradeLog := replayRes.Trades

	periodsPerYear := periodsPerYearForTimeframe(req.Timeframe)
	metrics := u.computeMetrics(tradeLog, replayRes.MtM, req.InitialCapital, periodsPerYear, 1)

	// Evaluate threshold policy
	passed := metrics.SharpeRatio >= u.policy.MinSharpe && metrics.MaxDrawdownPct <= u.policy.MaxDrawdownPct

	// HTML Report generation
	reportInput := report.BacktestReportInput{
		RunID:        0, // Set after save or generated uniquely
		StrategyName: strat.Name,
		Symbol:       req.Symbol,
		StartDate:    req.StartDate,
		EndDate:      req.EndDate,
		Metrics:      metrics,
		Trades:       tradeLog,
	}
	htmlPath, err := report.Generate(u.reportsDir, reportInput)
	if err != nil {
		// Non-fatal: AC#4
		htmlPath = ""
	}

	// Marshal trade log
	tradeLogBytes, _ := json.Marshal(tradeLog)

	// Marshal full metrics (sanitize +Inf ProfitFactor so json.Marshal never drops MetricsJSON)
	metricsBytes := marshalMetricsJSON(metrics)

	// Persist the per-cycle execution trace (backend-07) when the strategy
	// produced one (script strategies only; nil/empty for native Go strategies).
	var executionTraceBytes datatypes.JSON
	if len(executionTrace) > 0 {
		if b, mErr := json.Marshal(executionTrace); mErr == nil {
			executionTraceBytes = datatypes.JSON(b)
		}
	}

	// Safe Profit Factor for DB
	dbProfitFactor := metrics.ProfitFactor
	if math.IsInf(dbProfitFactor, 1) || dbProfitFactor > 1e15 {
		dbProfitFactor = math.MaxFloat64
	}

	marketType, stratLeverage, marginType := parseStrategyMarketParams(strat)
	var totalFundingPaid float64
	var liquidations int
	for _, t := range tradeLog {
		totalFundingPaid += t.FundingPaid
		if t.ExitReason == entities.ExitReasonLiquidation || t.ExitReason == "liquidation" {
			liquidations++
		}
	}

	return entities.BacktestRun{
		StrategyID:         strat.ID,
		Symbol:             req.Symbol,
		Timeframe:          req.Timeframe,
		StartDate:          req.StartDate,
		EndDate:            req.EndDate,
		IsWalkForward:      false,
		Sharpe:             metrics.SharpeRatio,
		MaxDrawdownPct:     metrics.MaxDrawdownPct,
		WinRatePct:         metrics.WinRatePct,
		ProfitFactor:       dbProfitFactor,
		TotalTrades:        metrics.TotalTrades,
		TotalReturnPct:     metrics.TotalReturnPct,
		Passed:             passed,
		HTMLReportPath:     htmlPath,
		TradeLogJSON:       datatypes.JSON(tradeLogBytes),
		MetricsJSON:        datatypes.JSON(metricsBytes),
		ExecutionTraceJSON: executionTraceBytes,
		InitialCapital:     req.InitialCapital,
		MarketType:         marketType,
		Leverage:           stratLeverage,
		MarginType:         marginType,
		TotalFeesPaid:      metrics.TotalFeesPaid,
		TotalFundingPaid:   totalFundingPaid,
		Liquidations:       liquidations,
		CreatedAt:          time.Now().UTC(),
	}, nil
}

// RunWalkForward loads the strategy by ID and delegates to
// RunWalkForwardForStrategy.
func (u *BacktestUseCase) RunWalkForward(ctx context.Context, req WalkForwardRequest) (entities.BacktestRun, error) {
	if req.StrategyID == 0 {
		return entities.BacktestRun{}, fmt.Errorf("strategy_id is required")
	}
	if req.Symbol == "" {
		return entities.BacktestRun{}, fmt.Errorf("symbol is required")
	}
	strat, err := u.strategyRepo.GetByID(ctx, req.StrategyID)
	if err != nil {
		return entities.BacktestRun{}, fmt.Errorf("failed to load strategy %d: %w", req.StrategyID, err)
	}
	return u.RunWalkForwardForStrategy(ctx, strat, req)
}

// RunWalkForwardForStrategy is RunWalkForward on a caller-supplied,
// possibly unsaved (in-memory) strategy - e.g. a strategy row with a
// candidate ScriptSource swapped in (agents-platform Phase B deploy gate).
// The persisted BacktestRun is linked to strat.ID (the real strategy row,
// so it appears in that strategy's history); req.StrategyID is ignored.
// The strategy is never written.
func (u *BacktestUseCase) RunWalkForwardForStrategy(ctx context.Context, strat entities.Strategy, req WalkForwardRequest) (entities.BacktestRun, error) {
	run, err := u.computeWalkForward(ctx, strat, req)
	if err != nil {
		return entities.BacktestRun{}, err
	}
	if err := u.backtestRepo.Create(ctx, &run); err != nil {
		return entities.BacktestRun{}, fmt.Errorf("failed to persist walk-forward run: %w", err)
	}

	run.Strategy = strat

	u.pruneReports(ctx, strat.ID)
	return run, nil
}

// applyWalkForwardDefaults fills the optional walk-forward parameters.
func applyWalkForwardDefaults(req *WalkForwardRequest) {
	if req.Timeframe == "" {
		req.Timeframe = "1m"
	}
	if req.InitialCapital <= 0 {
		req.InitialCapital = 1000.0
	}
	if req.TrainMonths <= 0 {
		req.TrainMonths = 3
	}
	if req.TestMonths <= 0 {
		req.TestMonths = 1
	}
	if req.StepMonths <= 0 {
		req.StepMonths = req.TestMonths
	}
}

// computeWalkForward runs the walk-forward validation and builds the run row
// WITHOUT persisting it, so the synchronous path can Create it and the queued
// path can fill the row it already owns.
func (u *BacktestUseCase) computeWalkForward(ctx context.Context, strat entities.Strategy, req WalkForwardRequest) (entities.BacktestRun, error) {
	startTimer := time.Now()
	strategyName := "unknown"
	defer func() {
		if u.collector != nil {
			duration := time.Since(startTimer).Seconds()
			u.collector.ObserveHistogram("backtest_run_duration_seconds", map[string]string{"strategy": strategyName, "is_walk_forward": "true"}, duration)
		}
	}()

	if strat.ID == 0 {
		return entities.BacktestRun{}, fmt.Errorf("strategy_id is required")
	}
	if req.Symbol == "" {
		return entities.BacktestRun{}, fmt.Errorf("symbol is required")
	}
	applyWalkForwardDefaults(&req)

	strategyName = strat.Name

	if err := u.requireCandles(ctx, req.Symbol, req.Timeframe, req.StartDate, req.EndDate); err != nil {
		return entities.BacktestRun{}, err
	}

	periodsPerYear := periodsPerYearForTimeframe(req.Timeframe)

	wfConfig := engine.WalkForwardConfig{
		TotalRange: engine.TimeRange{
			From: req.StartDate,
			To:   req.EndDate,
		},
		TrainWindow: time.Duration(req.TrainMonths*30*24) * time.Hour,
		TestWindow:  time.Duration(req.TestMonths*30*24) * time.Hour,
		StepSize:    time.Duration(req.StepMonths*30*24) * time.Hour,
	}

	runner := func(ctx context.Context, from, to time.Time) (engine.ReplayResult, error) {
		// Walk-forward runs deliberately do not persist an execution trace
		// (backend-07): pass a nil collector so no sink is wired.
		return u.executeReplayWithMtM(ctx, strat, req.Symbol, req.Timeframe, from, to, req.InitialCapital, req.FillPolicy, nil)
	}

	wfResult, err := engine.RunWalkForwardDetailed(ctx, wfConfig, runner, u.metricsProvider, req.InitialCapital, periodsPerYear)
	if err != nil {
		return entities.BacktestRun{}, fmt.Errorf("walk-forward validation failed: %w", err)
	}

	allOOSTrades := wfResult.AggregateOOSTrade
	metrics := wfResult.AggregateOOS
	passed := metrics.SharpeRatio >= u.policy.MinSharpe && metrics.MaxDrawdownPct <= u.policy.MaxDrawdownPct

	// HTML Report generation for OOS aggregate
	reportInput := report.BacktestReportInput{
		RunID:        0,
		StrategyName: strat.Name + " (Walk-Forward OOS)",
		Symbol:       req.Symbol,
		StartDate:    req.StartDate,
		EndDate:      req.EndDate,
		Metrics:      metrics,
		Trades:       allOOSTrades,
	}
	htmlPath, err := report.Generate(u.reportsDir, reportInput)
	if err != nil {
		htmlPath = ""
	}

	wfPayload := WalkForwardTradeLogPayload{
		Trades:  allOOSTrades,
		Windows: wfResult.Windows,
	}
	tradeLogBytes, _ := json.Marshal(wfPayload)
	metricsBytes := marshalMetricsJSON(metrics)

	dbProfitFactor := metrics.ProfitFactor
	if math.IsInf(dbProfitFactor, 1) || dbProfitFactor > 1e15 {
		dbProfitFactor = math.MaxFloat64
	}

	marketType, stratLeverage, marginType := parseStrategyMarketParams(strat)
	var totalFundingPaid float64
	var liquidations int
	for _, t := range allOOSTrades {
		totalFundingPaid += t.FundingPaid
		if t.ExitReason == entities.ExitReasonLiquidation || t.ExitReason == "liquidation" {
			liquidations++
		}
	}

	run := entities.BacktestRun{
		StrategyID:     strat.ID,
		Symbol:         req.Symbol,
		StartDate:      req.StartDate,
		EndDate:        req.EndDate,
		IsWalkForward:  true,
		Status:         entities.BacktestDone,
		Timeframe:      req.Timeframe,
		Sharpe:         metrics.SharpeRatio,
		MaxDrawdownPct: metrics.MaxDrawdownPct,
		WinRatePct:     metrics.WinRatePct,
		ProfitFactor:   dbProfitFactor,
		TotalTrades:    metrics.TotalTrades,
		TotalReturnPct: metrics.TotalReturnPct,
		Passed:         passed,
		HTMLReportPath: htmlPath,
		TradeLogJSON:   datatypes.JSON(tradeLogBytes),
		MetricsJSON:    datatypes.JSON(metricsBytes),
		InitialCapital:      req.InitialCapital,
		MarketType:          marketType,
		Leverage:            stratLeverage,
		MarginType:          marginType,
		TotalFeesPaid:       metrics.TotalFeesPaid,
		TotalFundingPaid:    totalFundingPaid,
		Liquidations:        liquidations,
		CreatedAt:           time.Now().UTC(),

		CandidateSourceHash: req.CandidateSourceHash,
	}
	run.Strategy = strat
	return run, nil
}

// EnqueueWalkForward validates req like RunWalkForward (strategy, symbol,
// candles in range) and persists a queued walk-forward BacktestRun carrying
// its parameters; the caller hands the run's ID to the asynq worker, which
// calls ExecuteQueued. Walk-forward is the heaviest backtest (it replays every
// train and test window), so it should not hold an HTTP request open.
func (u *BacktestUseCase) EnqueueWalkForward(ctx context.Context, req WalkForwardRequest) (entities.BacktestRun, error) {
	if req.StrategyID == 0 {
		return entities.BacktestRun{}, fmt.Errorf("strategy_id is required")
	}
	if req.Symbol == "" {
		return entities.BacktestRun{}, fmt.Errorf("symbol is required")
	}
	strat, err := u.strategyRepo.GetByID(ctx, req.StrategyID)
	if err != nil {
		return entities.BacktestRun{}, fmt.Errorf("failed to load strategy %d: %w", req.StrategyID, err)
	}
	applyWalkForwardDefaults(&req)
	if err := u.requireCandles(ctx, req.Symbol, req.Timeframe, req.StartDate, req.EndDate); err != nil {
		return entities.BacktestRun{}, err
	}
	params, err := json.Marshal(req)
	if err != nil {
		return entities.BacktestRun{}, fmt.Errorf("failed to encode walk-forward parameters: %w", err)
	}
	run := entities.BacktestRun{
		StrategyID:            strat.ID,
		Symbol:                req.Symbol,
		Timeframe:             req.Timeframe,
		StartDate:             req.StartDate,
		EndDate:               req.EndDate,
		IsWalkForward:         true,
		InitialCapital:        req.InitialCapital,
		WalkForwardParamsJSON: datatypes.JSON(params),
		Status:                entities.BacktestQueued,
		CreatedAt:             time.Now().UTC(),
	}
	if err := u.backtestRepo.Create(ctx, &run); err != nil {
		return entities.BacktestRun{}, fmt.Errorf("failed to persist queued walk-forward run: %w", err)
	}
	run.Strategy = strat
	return run, nil
}

// executeQueuedWalkForward runs a queued walk-forward row and fills that same
// row with the aggregate out-of-sample result.
func (u *BacktestUseCase) executeQueuedWalkForward(ctx context.Context, queued entities.BacktestRun, strat entities.Strategy) (entities.BacktestRun, error) {
	var req WalkForwardRequest
	if err := json.Unmarshal(queued.WalkForwardParamsJSON, &req); err != nil {
		return entities.BacktestRun{}, fmt.Errorf("invalid stored walk-forward parameters: %w", err)
	}
	req.StrategyID = queued.StrategyID
	result, err := u.computeWalkForward(ctx, strat, req)
	if err != nil {
		return entities.BacktestRun{}, err
	}
	finished := time.Now().UTC()
	result.ID = queued.ID
	result.Status = entities.BacktestDone
	result.StartedAt = queued.StartedAt
	result.FinishedAt = &finished
	result.CreatedAt = queued.CreatedAt
	result.WalkForwardParamsJSON = queued.WalkForwardParamsJSON
	return result, nil
}

// RunEphemeral executes one backtest against an in-memory strategy config
// override, WITHOUT persisting a BacktestRun row or generating an HTML
// report - the metrics-only, no-artifact sibling of Run(), built for
// backend-02's grid-search use case (dozens-to-hundreds of throwaway
// evaluations where persisting each as a full BacktestRun would flood the
// backtest_runs table and the reports/ directory for no operational value).
// baseStrategy is expected to be the caller's in-memory clone with
// Configuration already overridden - this method never mutates or persists
// it.
func (u *BacktestUseCase) RunEphemeral(
	ctx context.Context,
	baseStrategy entities.Strategy,
	symbol, timeframe string,
	from, to time.Time,
	initialCapital float64,
	fillPolicy engine.FillPolicy,
) (metrics_provider.BacktestMetrics, error) {
	if timeframe == "" {
		timeframe = "1m"
	}
	if initialCapital <= 0 {
		initialCapital = 1000.0
	}

	replayRes, err := u.executeReplayWithMtM(ctx, baseStrategy, symbol, timeframe, from, to, initialCapital, fillPolicy, nil)
	if err != nil {
		return metrics_provider.BacktestMetrics{}, fmt.Errorf("ephemeral backtest execution failed: %w", err)
	}

	periodsPerYear := periodsPerYearForTimeframe(timeframe)
	return u.computeMetrics(replayRes.Trades, replayRes.MtM, initialCapital, periodsPerYear, 1), nil
}

func (u *BacktestUseCase) GetByID(ctx context.Context, id uint) (entities.BacktestRun, error) {
	return u.backtestRepo.GetByID(ctx, id)
}

func (u *BacktestUseCase) ListByStrategy(ctx context.Context, strategyID uint) ([]entities.BacktestRun, error) {
	return u.backtestRepo.ListByStrategy(ctx, strategyID)
}

// ListRecentDefaultLimit caps the cross-strategy "Recent Runs" panel so it
// doesn't pull every backtest ever run (each row carries an equity curve).
const ListRecentDefaultLimit = 20

func (u *BacktestUseCase) ListRecent(ctx context.Context) ([]entities.BacktestRun, error) {
	return u.backtestRepo.ListRecent(ctx, ListRecentDefaultLimit)
}

// DeleteBacktest permanently removes a backtest run's row (trade log,
// equity curve, execution trace, cached Monte Carlo result - all of it) and,
// if one was generated, its HTML report file on disk. Returns
// ErrBacktestRunNotFound if the run doesn't exist.
func (u *BacktestUseCase) DeleteBacktest(ctx context.Context, id uint) error {
	run, err := u.backtestRepo.GetByID(ctx, id)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrBacktestRunNotFound, err)
	}

	if err := u.backtestRepo.Delete(ctx, id); err != nil {
		return fmt.Errorf("failed to delete backtest run: %w", err)
	}

	if run.HTMLReportPath != "" {
		_ = os.Remove(run.HTMLReportPath)
	}

	return nil
}

const (
	// MonteCarloMaxIterations is backend-03 AC#6's cap: Monte Carlo's
	// per-iteration cost is trivial (no candle reload, just a shuffle +
	// Compute call over a typically-small trade list), so this is basic
	// input hygiene, not a homelab-memory-ceiling concern the way
	// backend-02's grid-size cap is.
	MonteCarloMaxIterations = 10000
	// MonteCarloDefaultIterations is used when the caller passes 0/negative.
	MonteCarloDefaultIterations = 1000
	// MonteCarloMinTrades is backend-03 AC#7's floor: reordering a 0- or
	// 1-element trade list is meaningless.
	MonteCarloMinTrades = 2
)

var (
	ErrInvalidMonteCarloIterations     = fmt.Errorf("iterations must be a positive integer no greater than %d", MonteCarloMaxIterations)
	ErrInsufficientTradesForMonteCarlo = fmt.Errorf("backtest run has fewer than %d trades; Monte Carlo reordering is not meaningful", MonteCarloMinTrades)
	ErrMonteCarloNotYetComputed        = fmt.Errorf("Monte Carlo has not been computed for this backtest run yet")
	// ErrBacktestRunNotFound is a sentinel wrapped around the underlying
	// repository error (which for the GORM-backed implementation is
	// gorm.ErrRecordNotFound) so callers (the web handler) can distinguish
	// "run doesn't exist" from other failure modes via errors.Is, without
	// needing to import gorm.
	ErrBacktestRunNotFound = fmt.Errorf("backtest run not found")
)

// RunMonteCarlo loads the persisted trade log for `runID` (handling both a
// flat backtest's []TradeLogEntry and a walk-forward run's wrapped
// {trades, windows} shape - AC#8), runs engine.RunMonteCarlo over it, caches
// the result onto the run row's MonteCarloJSON column (so a subsequent
// GetMonteCarlo doesn't re-run the simulation), and returns it.
func (u *BacktestUseCase) RunMonteCarlo(ctx context.Context, runID uint, iterations int) (engine.MonteCarloResult, error) {
	if iterations < 0 || iterations > MonteCarloMaxIterations {
		return engine.MonteCarloResult{}, ErrInvalidMonteCarloIterations
	}
	if iterations == 0 {
		iterations = MonteCarloDefaultIterations
	}

	run, err := u.backtestRepo.GetByID(ctx, runID)
	if err != nil {
		return engine.MonteCarloResult{}, fmt.Errorf("%w: %v", ErrBacktestRunNotFound, err)
	}

	trades, err := extractTradeLog(run)
	if err != nil {
		return engine.MonteCarloResult{}, fmt.Errorf("failed to parse trade log: %w", err)
	}
	if len(trades) < MonteCarloMinTrades {
		return engine.MonteCarloResult{}, ErrInsufficientTradesForMonteCarlo
	}

	startingBalance := run.InitialCapital
	if startingBalance <= 0 {
		startingBalance = 1000.0
	}
	periodsPerYear := periodsPerYearForTimeframe("") // BacktestRun does not persist Timeframe; falls back to the 1m default.

	result := engine.RunMonteCarlo(trades, startingBalance, periodsPerYear, u.metricsProvider, engine.MonteCarloConfig{
		Iterations: iterations,
	})

	resultBytes, err := json.Marshal(result)
	if err != nil {
		return engine.MonteCarloResult{}, fmt.Errorf("failed to marshal monte carlo result: %w", err)
	}
	run.MonteCarloJSON = datatypes.JSON(resultBytes)
	if err := u.backtestRepo.Update(ctx, run); err != nil {
		return engine.MonteCarloResult{}, fmt.Errorf("failed to cache monte carlo result: %w", err)
	}

	return result, nil
}

// GetMonteCarlo returns the most recently cached Monte Carlo result for
// `runID`, without recomputing it - ErrMonteCarloNotYetComputed if
// RunMonteCarlo has never been called for this run.
func (u *BacktestUseCase) GetMonteCarlo(ctx context.Context, runID uint) (engine.MonteCarloResult, error) {
	run, err := u.backtestRepo.GetByID(ctx, runID)
	if err != nil {
		return engine.MonteCarloResult{}, fmt.Errorf("%w: %v", ErrBacktestRunNotFound, err)
	}

	if len(run.MonteCarloJSON) == 0 {
		return engine.MonteCarloResult{}, ErrMonteCarloNotYetComputed
	}

	var result engine.MonteCarloResult
	if err := json.Unmarshal(run.MonteCarloJSON, &result); err != nil {
		return engine.MonteCarloResult{}, fmt.Errorf("failed to parse cached monte carlo result: %w", err)
	}
	return result, nil
}

// extractTradeLog handles backend-03 AC#8: a walk-forward run's
// TradeLogJSON is a WalkForwardTradeLogPayload ({trades, windows}), not a
// flat []TradeLogEntry - this must be parsed correctly rather than assuming
// every BacktestRun.TradeLogJSON has the same shape.
func extractTradeLog(run entities.BacktestRun) ([]metrics_provider.TradeLogEntry, error) {
	if run.IsWalkForward {
		var payload WalkForwardTradeLogPayload
		if err := json.Unmarshal(run.TradeLogJSON, &payload); err != nil {
			return nil, err
		}
		return payload.Trades, nil
	}

	var trades []metrics_provider.TradeLogEntry
	if err := json.Unmarshal(run.TradeLogJSON, &trades); err != nil {
		return nil, err
	}
	return trades, nil
}

// executeReplay runs one replay backtest. When traceCollector is non-nil and
// the resolved strategy implements script.TraceableStrategy (backend-07), a
// per-cycle execution trace is accumulated into *traceCollector. Walk-forward
// callers pass nil to opt out (no trace is wired or persisted for those runs).
func (u *BacktestUseCase) computeMetrics(
	trades []metrics_provider.TradeLogEntry,
	mtm *metrics_provider.MtMSummary,
	initialCapital, periodsPerYear float64,
	numTrials int,
) metrics_provider.BacktestMetrics {
	if dp, ok := u.metricsProvider.(metrics_provider.DetailedMetricsProvider); ok {
		return dp.ComputeDetailed(metrics_provider.DetailedComputeInput{
			Trades:             trades,
			MtM:                mtm,
			StartingBalance:    initialCapital,
			PeriodsPerYear:     periodsPerYear,
			NumTrials:          numTrials,
			RiskFreeRateAnnual: metrics_provider.DefaultRiskFreeRateAnnual,
		})
	}
	return u.metricsProvider.Compute(trades, initialCapital, periodsPerYear)
}

func marshalMetricsJSON(m metrics_provider.BacktestMetrics) []byte {
	safe := m
	if math.IsInf(safe.ProfitFactor, 1) || safe.ProfitFactor > 1e15 {
		safe.ProfitFactor = 1e15
	} else if math.IsNaN(safe.ProfitFactor) || math.IsInf(safe.ProfitFactor, -1) {
		safe.ProfitFactor = 0
	}
	b, _ := json.Marshal(safe)
	return b
}

func (u *BacktestUseCase) executeReplay(
	ctx context.Context,
	strat entities.Strategy,
	symbol, timeframe string,
	from, to time.Time,
	initialCapital float64,
	fillPolicy engine.FillPolicy,
	traceCollector *[]script.TraceRecord,
) ([]metrics_provider.TradeLogEntry, error) {
	res, err := u.executeReplayWithMtM(ctx, strat, symbol, timeframe, from, to, initialCapital, fillPolicy, traceCollector)
	return res.Trades, err
}

func (u *BacktestUseCase) executeReplayWithMtM(
	ctx context.Context,
	strat entities.Strategy,
	symbol, timeframe string,
	from, to time.Time,
	initialCapital float64,
	fillPolicy engine.FillPolicy,
	traceCollector *[]script.TraceRecord,
) (engine.ReplayResult, error) {
	replayFeed, err := feed.NewReplayFeed(ctx, u.candleRepo, symbol, timeframe, from, to)
	if err != nil {
		return engine.ReplayResult{}, fmt.Errorf("failed to create replay feed: %w", err)
	}

	dataSource := engine.NewCandleRepoMarketDataSource(u.candleRepo)
	simExchange := engine.NewSimulatedFillExchange(dataSource, fillPolicy)
	signalRepo := &memSignalRepo{}
	accountUC := &memAccountUC{amount: float32(initialCapital)}
	signalUC := signal_usecase.NewSignalUseCase(signalRepo, accountUC, simExchange, nil, nil, nil)
	indicatorProvider := indicators.NewTalibAdapter()
	cache := memcache.NewInMemoryCache()

	eng := engine.NewEngine(simExchange, indicatorProvider, signalUC, accountUC, nil, cache, nil)
	// A resting stop that fills inside the replay must close the position;
	// otherwise it stays "open" until a take-profit/exit happens to run.
	stopEval := engine.NewBacktestStopEvaluator(signalUC, simExchange)
	if u.fundingRepo != nil {
		rates, err := u.fundingRepo.ListInRange(ctx, symbol, from, to)
		if err == nil && len(rates) > 0 {
			rateMap := make(map[int64]float64, len(rates))
			for _, r := range rates {
				rateMap[r.FundingTime.UTC().Unix()] = r.Rate
			}
			stopEval.FundingRateLookup = func(sym string, at time.Time) (float64, error) {
				if r, ok := rateMap[at.UTC().Unix()]; ok {
					return r, nil
				}
				return 0, fmt.Errorf("funding rate not found for %s at %v", sym, at)
			}
		}
	}
	eng.PreCycle = stopEval
	// Without this, buildContext fetches candles at the strategy's own live
	// Cycle interval (e.g. 15m) instead of the timeframe this backtest was
	// requested at (e.g. 1h) - historical depth for the strategy's Cycle
	// interval is often far thinner than for the requested timeframe, which
	// silently truncates most cycles to "no candles returned" with no error
	// surfaced to the caller.
	eng.Timeframe = timeframe
	stratImpl, ok := strategies.Get(strat.StrategyName, strat)
	if !ok {
		return engine.ReplayResult{}, fmt.Errorf("strategy %q not registered", strat.StrategyName)
	}

	if traceCollector != nil {
		if traceable, ok := stratImpl.(script.TraceableStrategy); ok {
			traceable.SetTraceSink(func(rec script.TraceRecord) {
				*traceCollector = append(*traceCollector, rec)
			})
		}
	}

	driver := engine.NewReplayDriver(replayFeed, simExchange, eng, stratImpl, strat, symbol, strategies.ModeBacktest, signalRepo)
	res, err := driver.RunWithMtM(ctx, initialCapital)
	// ReplayDriver.Run stops quietly when ctx ends and returns the trades
	// found so far. That partial log must never be saved as a finished
	// backtest (a timed-out or cancelled run would otherwise read as done
	// with silently truncated results), so surface the cancellation.
	if err == nil && ctx.Err() != nil {
		return engine.ReplayResult{}, ctx.Err()
	}
	return res, err
}

// requireCandles fails a backtest loudly (a 400 validation error) when the
// replay range holds zero candles for (symbol, timeframe), instead of letting
// it "succeed" with 0 trades (fix-02 B2). The message lists what IS stored
// for the symbol so the caller can pick a covered timeframe/range.
func (u *BacktestUseCase) requireCandles(ctx context.Context, symbol, timeframe string, from, to time.Time) error {
	n, err := u.candleRepo.CountInRange(ctx, symbol, timeframe, from, to)
	if err != nil {
		return fmt.Errorf("failed to count %s %s candles: %w", symbol, timeframe, err)
	}
	if n > 0 {
		return nil
	}
	available := "unknown"
	if cov, cErr := u.candleRepo.Coverage(ctx, symbol); cErr == nil {
		available = candle.FormatCoverage(cov)
	}
	return customerror.New(http.StatusBadRequest, fmt.Sprintf("no %s %s candles in %s..%s; available: %s",
		symbol, timeframe, from.UTC().Format("2006-01-02"), to.UTC().Format("2006-01-02"), available))
}

func (u *BacktestUseCase) pruneReports(ctx context.Context, strategyID uint) {
	runsWithReport, err := u.backtestRepo.ListRunsWithReport(ctx, strategyID)
	if err != nil || len(runsWithReport) <= u.retentionLimit {
		return
	}

	excess := len(runsWithReport) - u.retentionLimit
	for i := 0; i < excess; i++ {
		r := runsWithReport[i]
		if r.HTMLReportPath != "" {
			_ = os.Remove(r.HTMLReportPath)
			r.HTMLReportPath = ""
			_ = u.backtestRepo.Update(ctx, r)
		}
	}
}

func periodsPerYearForTimeframe(tf string) float64 {
	switch tf {
	case "1m":
		return 525600.0
	case "5m":
		return 105120.0
	case "15m":
		return 35040.0
	case "1h":
		return 8760.0
	case "4h":
		return 2190.0
	case "1d", "d":
		return 365.0
	default:
		return 525600.0
	}
}

// In-memory repositories for backtest run isolation
type memSignalRepo struct {
	signals []entities.Signal
}

func (m *memSignalRepo) Create(signal entities.Signal) error {
	signal.ID = uint(len(m.signals) + 1)
	m.signals = append(m.signals, signal)
	return nil
}

func (m *memSignalRepo) GetOpenSignals(symbol string, strategyId uint) (entities.Signal, error) {
	for _, s := range m.signals {
		if s.Symbol == symbol && s.StrategyID == strategyId && s.Status == entities.Open {
			return s, nil
		}
	}
	return entities.Signal{}, nil
}

func (m *memSignalRepo) Update(signal entities.Signal) error {
	for i, s := range m.signals {
		if s.ID == signal.ID {
			m.signals[i] = signal
			return nil
		}
	}
	return nil
}

func (m *memSignalRepo) GetByID(id uint) (entities.Signal, error) {
	for _, s := range m.signals {
		if s.ID == id {
			return s, nil
		}
	}
	return entities.Signal{}, nil
}

func (m *memSignalRepo) GetAll() ([]entities.Signal, error) {
	return m.signals, nil
}

func (m *memSignalRepo) GetAllOpenSignals() ([]entities.Signal, error) {
	var res []entities.Signal
	for _, s := range m.signals {
		if s.Status == entities.Open {
			res = append(res, s)
		}
	}
	return res, nil
}

func (m *memSignalRepo) GetAllClosedSignals() ([]entities.Signal, error) {
	var res []entities.Signal
	for _, s := range m.signals {
		if s.Status == entities.Closed {
			res = append(res, s)
		}
	}
	return res, nil
}

type memAccountUC struct {
	amount float32
}

func (a *memAccountUC) DeductOrder(entryPrice float32) error {
	a.amount -= entryPrice
	return nil
}

func (a *memAccountUC) AddOrder(exitPrice float32) error {
	a.amount += exitPrice
	return nil
}

func (a *memAccountUC) GetDisponibleAmout() (float32, error) {
	return a.amount, nil
}

func (a *memAccountUC) CanOpenOrder() (bool, error) {
	return a.amount > 0, nil
}

func (a *memAccountUC) GetAccount() (entities.Account, error) {
	return entities.Account{ID: 1, Amount: a.amount, AvailableOrders: 5, Currency: "USDT"}, nil
}

func (m *memSignalRepo) ListClosedBetween(_ context.Context, strategyID uint, from, to time.Time) ([]entities.Signal, error) {
	var res []entities.Signal
	for _, s := range m.signals {
		if s.StrategyID != strategyID || s.Status != entities.Closed || len(s.Orders) == 0 {
			continue
		}
		closedAt := s.Orders[0].UpdatedAt
		if closedAt.IsZero() {
			closedAt = s.UpdatedAt
		}
		if !closedAt.Before(from) && closedAt.Before(to) {
			res = append(res, s)
		}
	}
	return res, nil
}

func parseStrategyMarketParams(strat entities.Strategy) (marketType string, leverage int, marginType string) {
	marketType = "spot"
	leverage = 1
	marginType = "isolated"
	if len(strat.StrategyConfiguration.Configuration) == 0 {
		return
	}
	var config map[string]interface{}
	if err := json.Unmarshal(strat.StrategyConfiguration.Configuration, &config); err != nil {
		return
	}
	if mt, ok := config["market_type"].(string); ok && mt != "" {
		marketType = strings.ToLower(mt)
	}
	if mgt, ok := config["margin_type"].(string); ok && mgt != "" {
		marginType = strings.ToLower(mgt)
	}
	switch v := config["leverage"].(type) {
	case float64:
		if v >= 1 {
			leverage = int(v)
		}
	case int:
		if v >= 1 {
			leverage = v
		}
	case int64:
		if v >= 1 {
			leverage = int(v)
		}
	}
	return
}
