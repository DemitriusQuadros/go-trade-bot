// Package engine is the single execution engine (PRD "unified engine",
// ADR-001): it owns the Feed -> Strategy hook loop. Phase 1 implements the
// live-mode loop only (Context built from a fresh REST fetch each cycle);
// backtest/dry-run variants reusing this same loop are Phase 2 (ADR-001).
package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"go-trade-bot/app/entities"
	"go-trade-bot/app/strategies"
	usecase "go-trade-bot/app/usecase/signal"
	"go-trade-bot/internal/exchange"
	"go-trade-bot/internal/indicators"
	"go-trade-bot/internal/memcache"
	"go-trade-bot/internal/metrics"
	"go-trade-bot/internal/notifier"
)

// candleWindow is the fixed number of most-recent candles fetched per cycle,
// sized to the largest of the three ported strategies' historical needs
// (Grid's RSI/grid-build window of 100 candles). Spec 05's frozen Context
// struct has no "requested candle count" channel back to the engine before
// Context is built, so a single generous window is used uniformly rather
// than a per-strategy-configurable count - documented as a Phase 1 judgment
// call in the final report.
const candleWindow = 100

// SignalUseCase is the local interface the engine depends on for
// translating a Strategy's declarative Signal into a real order (Spec 02/03).
type SignalUseCase interface {
	GenerateBuySignal(e usecase.EntrySignal) error
	GenerateShortSignal(e usecase.EntrySignal) error
	GenerateSellSignal(e usecase.ExitSignal) error
	GetOpenSignal(symbol string, strategyId uint) (entities.Signal, error)
	// RealizedPnL sums Order.Profit of strategyID's signals closed in [from, to).
	RealizedPnL(strategyID uint, from, to time.Time) (float64, error)
}

const metricStrategyPanics = "strategy_panics_total"

// AccountReader is the local interface the engine depends on to populate
// Context.Account.
type AccountReader interface {
	GetAccount() (entities.Account, error)
}

// Engine drives exactly one strategy cycle for one symbol via Run. All
// external interaction (exchange, indicators, DB-backed signal state,
// notifications, cross-cycle cache) is owned here, never by a Strategy
// implementation directly (PRD SS8's "no global mutable state in strategy
// code").
type Engine struct {
	Exchange      exchange.ExchangeClient
	Indicators    indicators.IndicatorProvider
	SignalUseCase SignalUseCase
	AccountReader AccountReader
	Notifier      notifier.NotificationSender
	Cache         memcache.Cache
	Metrics       *metrics.MetricsCollector

	// Timeframe overrides dbStrategy.GetBrokerInterval() for candle/indicator
	// fetching in buildContext when set. Live/dryrun engines leave this empty
	// so buildContext keeps using the strategy's own configured Cycle
	// interval. Backtest/walk-forward/optimize engines (app/usecase/backtest)
	// set it to the timeframe the run was actually requested at - otherwise
	// buildContext silently fetches candles at the strategy's live Cycle
	// interval instead, which can have little or no historical depth even
	// when the requested backtest timeframe has full coverage, truncating
	// most cycles to "no candles returned" without surfacing an error.
	Timeframe string

	// PreCycle, if set, runs at the start of Run before the Context is
	// built (fix-01). Only the worker's dryrun engine sets it (the simulated
	// stop-loss evaluator); every other engine leaves it nil, so Run is
	// unchanged for them.
	PreCycle CycleHook

	// Risk holds the account-wide protections (circuit breaker). The zero
	// value disables them, so backtest/optimize engines are unaffected.
	Risk RiskLimits
}

func NewEngine(
	exchangeClient exchange.ExchangeClient,
	indicatorProvider indicators.IndicatorProvider,
	signalUseCase SignalUseCase,
	accountReader AccountReader,
	notifySender notifier.NotificationSender,
	cache memcache.Cache,
	collector *metrics.MetricsCollector,
) *Engine {
	return &Engine{
		Exchange:      exchangeClient,
		Indicators:    indicatorProvider,
		SignalUseCase: signalUseCase,
		AccountReader: accountReader,
		Notifier:      notifySender,
		Cache:         cache,
		Metrics:       collector,
	}
}

// Run executes exactly one strategy cycle for one symbol: build Context,
// walk the Spec 05 hook sequence, and translate any resulting Signal into a
// real order via SignalUseCase. A panic from any hook is recovered here and
// turned into an error (Spec 05 AC#9) - Terminate is deliberately not called
// on this path (that's the caller's job on an explicit Disabled transition).
func (e *Engine) Run(ctx context.Context, strategy strategies.Strategy, dbStrategy entities.Strategy, symbol string, mode strategies.ExecutionMode) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("strategy %s panicked processing %s: %v", dbStrategy.Name, symbol, r)
			e.incrementPanicCounter(dbStrategy.Name, symbol)
			e.notifyErrorWithPanic(dbStrategy, symbol, mode, err.Error(), true)
		}
	}()

	if e.PreCycle != nil {
		if hookErr := e.PreCycle.BeforeCycle(ctx, dbStrategy, symbol, mode); hookErr != nil {
			return hookErr
		}
	}

	strategyCtx, buildErr := e.buildContext(ctx, dbStrategy, symbol, mode)
	if buildErr != nil {
		return buildErr
	}

	// Take-profit is enforced here, not by a resting exchange order: once
	// the latest price reaches the level the strategy set at entry, the
	// position is closed at market and the hooks are skipped this cycle.
	// Checked against the latest close (ctx.Price), so a wick that touches
	// the level intra-candle doesn't count - the exit is a market order at
	// the price actually observed.
	if strategyCtx.Position != nil {
		// Record running live/dryrun intra-trade MAE/MFE on the open order
		// (best-effort; never blocks exit evaluation).
		if mode != strategies.ModeBacktest && len(strategyCtx.Candles) > 0 {
			if updater, ok := e.SignalUseCase.(openExcursionUpdater); ok {
				lastC := strategyCtx.Candles[len(strategyCtx.Candles)-1]
				_ = updater.UpdateOpenExcursion(symbol, dbStrategy.ID, lastC.High, lastC.Low, strategyCtx.Price)
			}
		}
		tp := e.takeProfitPrice(symbol, dbStrategy.ID)
		isShort := strings.EqualFold(strategyCtx.Position.Side, "short")
		if (!isShort && tp > 0 && strategyCtx.Price >= tp) || (isShort && tp > 0 && strategyCtx.Price <= tp) {
			return e.SignalUseCase.GenerateSellSignal(usecase.ExitSignal{
				Symbol:       symbol,
				StrategyID:   dbStrategy.ID,
				StrategyName: dbStrategy.Name,
				Mode:         mode.String(),
				ExitPrice:    float32(strategyCtx.Price),
				ExitReason:   ExitReasonTakeProfit,
			})
		}
	}

	strategy.Before(strategyCtx)

	if strategyCtx.Position == nil {
		halted, haltErr := e.dailyLossHalted(strategy, dbStrategy, symbol, mode, strategyCtx)
		if haltErr != nil {
			err = haltErr
		}
		if !halted {
			// Account-wide circuit breaker: same effect as the per-strategy
			// limit but summed across every strategy of this mode.
			accHalted, accErr := e.accountLossHalted(strategy, dbStrategy, symbol, mode, strategyCtx)
			if accErr != nil {
				err = accErr
			}
			halted = accHalted
		}
		if halted {
			// R-01: no new entries today. Hooks that only decide entries are
			// skipped; exits (the else branch) are never blocked.
		} else if strategy.ShouldLong(strategyCtx) {
			signal := strategy.GoLong(strategyCtx)
			err = e.processGoLong(strategy, dbStrategy, symbol, mode, signal)
		} else if strategy.ShouldShort(strategyCtx) {
			signal := strategy.GoShort(strategyCtx)
			err = e.processGoShort(strategy, dbStrategy, symbol, mode, signal)
		}
	} else {
		signal := strategy.UpdatePosition(strategyCtx)
		if signal != nil {
			err = e.processUpdatePosition(dbStrategy, symbol, mode, *signal)
		}
	}

	strategy.After(strategyCtx)

	return err
}

// buildContext assembles the frozen Context (Spec 05) for one symbol/cycle:
// candles (REST fetch, live-mode Phase 1), the open position (if any,
// derived from Signal+Order), account balance, parsed strategy config plus
// the two engine-owned Config entries (_cache, _24h_volume), and the
// resolved IndicatorProvider/ExecutionMode.
func (e *Engine) buildContext(ctx context.Context, dbStrategy entities.Strategy, symbol string, mode strategies.ExecutionMode) (strategies.Context, error) {
	interval := dbStrategy.GetBrokerInterval()
	if e.Timeframe != "" {
		interval = e.Timeframe
	}

	candles, err := e.Exchange.ListKline(ctx, symbol, interval, candleWindow)
	if err != nil {
		return strategies.Context{}, fmt.Errorf("failed to fetch candles for %s: %w", symbol, err)
	}
	if len(candles) == 0 {
		return strategies.Context{}, fmt.Errorf("no candles returned for %s", symbol)
	}

	position, err := e.buildPosition(symbol, dbStrategy.ID)
	if err != nil {
		return strategies.Context{}, fmt.Errorf("failed to fetch open signal for %s: %w", symbol, err)
	}

	var account strategies.Account
	if e.AccountReader != nil {
		if acc, accErr := e.AccountReader.GetAccount(); accErr == nil {
			account = strategies.Account{Available: float64(acc.Amount)}
		}
	}

	config := map[string]interface{}{}
	if len(dbStrategy.StrategyConfiguration.Configuration) > 0 {
		if err := json.Unmarshal(dbStrategy.StrategyConfiguration.Configuration, &config); err != nil {
			return strategies.Context{}, fmt.Errorf("failed to parse strategy configuration for %s: %w", dbStrategy.Name, err)
		}
	}

	// Engine-owned Config entries - never user-authored, never a typed
	// Context field (ADR-005: only Grid needs either, so both are routed
	// through Config rather than promoted to the frozen struct).
	if e.Cache != nil {
		config[strategies.ConfigKeyCache] = e.Cache
	}
	if volume, volErr := e.fetch24hVolume(ctx, symbol); volErr == nil {
		config[strategies.ConfigKey24hVolume] = volume
	}
	if reqTfs, ok := strategyTimeframeRequirements[dbStrategy.StrategyName]; ok {
		for _, tf := range reqTfs {
			if tfCandles, tfErr := e.Exchange.ListKline(ctx, symbol, tf, 50); tfErr == nil {
				config[strategies.ConfigKeyTimeframeCandles(tf)] = tfCandles
				if tf == "15m" {
					config[strategies.ConfigKeyLongTermCandles] = tfCandles
				}
			}
		}
	} else if longTermCandles, ltErr := e.Exchange.ListKline(ctx, symbol, "15m", 50); ltErr == nil {
		config[strategies.ConfigKeyLongTermCandles] = longTermCandles
	}

	return strategies.Context{
		Candles:    candles,
		Position:   position,
		Account:    account,
		Config:     config,
		Indicators: e.Indicators,
		Price:      candles[len(candles)-1].Close,
		Timeframe:  interval,
		Symbol:     symbol,
		Mode:       mode,
	}, nil
}

func (e *Engine) buildPosition(symbol string, strategyID uint) (*strategies.Position, error) {
	openSignal, err := e.SignalUseCase.GetOpenSignal(symbol, strategyID)
	if err != nil {
		return nil, err
	}
	if openSignal.ID == 0 || len(openSignal.Orders) == 0 {
		return nil, nil
	}

	order := openSignal.Orders[0]
	side := strings.ToLower(string(order.PositionSide))
	if side != "short" {
		side = "long"
	}
	return &strategies.Position{
		Symbol:           symbol,
		Side:             side,
		EntryPrice:       float64(order.EntryPrice),
		Quantity:         float64(order.Quantity),
		StopLossPrice:    stopLossPricePtr(order.StopLossPrice),
		StopLossOrderID:  order.StopLossOrderID,
		OpenedAt:         order.CreatedAt,
		Leverage:         float64(order.Leverage),
		MarginType:       string(order.MarginType),
		LiquidationPrice: float64(order.LiquidationPrice),
	}, nil
}

// ExitReasonTakeProfit is the ExitSignal.ExitReason for an engine-enforced
// take-profit close.
const ExitReasonTakeProfit = "take_profit"

// ExitReasonStrategy is the ExitSignal.ExitReason for a close the strategy
// itself requested (a sell from UpdatePosition).
const ExitReasonStrategy = "strategy_exit"

// takeProfitPrice returns the open position's take-profit level, 0 if none.
func (e *Engine) takeProfitPrice(symbol string, strategyID uint) float64 {
	openSignal, err := e.SignalUseCase.GetOpenSignal(symbol, strategyID)
	if err != nil || openSignal.ID == 0 || len(openSignal.Orders) == 0 {
		return 0
	}
	return float64(openSignal.Orders[0].TakeProfitPrice)
}

func stopLossPricePtr(p float32) *float64 {
	if p <= 0 {
		return nil
	}
	v := float64(p)
	return &v
}

// fetch24hVolume replicates the original internal/broker.Broker.Get24hVolume
// computation (a 1-day/1-candle kline fetch) so Grid's volume_filter gate
// keeps its exact current semantics without the strategy touching the
// exchange directly (Spec 05's ACL boundary) - see final report for this
// judgment call.
func (e *Engine) fetch24hVolume(ctx context.Context, symbol string) (float64, error) {
	candles, err := e.Exchange.ListKline(ctx, symbol, "1d", 1)
	if err != nil {
		return 0, err
	}
	if len(candles) == 0 {
		return 0, fmt.Errorf("no 24h volume data for %s", symbol)
	}
	return candles[0].Volume, nil
}

// processGoLong translates a GoLong Signal into a real buy order. Per Spec
// 05 AC#4, a strategy bug (ShouldLong=true but GoLong returns no Buy order)
// is treated as a hard cycle error - no order is placed, a strategy.error
// webhook fires, and the returned error causes the caller (handler.go) to
// record StrategyExecution{Status: Error} for this cycle.
func (e *Engine) processGoLong(strategy strategies.Strategy, dbStrategy entities.Strategy, symbol string, mode strategies.ExecutionMode, signal strategies.Signal) error {
	if signal.Buy == nil {
		msg := fmt.Sprintf("strategy %s: GoLong returned no Buy order despite ShouldLong=true", dbStrategy.Name)
		log.Print(msg)
		e.notifyError(dbStrategy, symbol, mode, msg)
		return fmt.Errorf("%s", msg)
	}

	entry := usecase.EntrySignal{
		Symbol:         symbol,
		StrategyID:     dbStrategy.ID,
		StrategyName:   dbStrategy.Name,
		Mode:           mode.String(),
		PositionSide:   entities.PositionSideLong,
		EntryPrice:     float32(signal.Buy.Price),
		MarginType:     strategyMarginType(dbStrategy),
		Leverage:       strategyLeverage(dbStrategy),
		MarketType:     strategyMarketType(dbStrategy),
		StopLossPct:    strategyStopLossPct(dbStrategy),
		PositionSizing: strategyPositionSizing(dbStrategy),
		RequestedQty:   signal.Buy.Qty,
	}
	// A traced script strategy (backtest/REPL) gets the clamp in its trace.
	entry.OnClamp = func(requested, allowed float64) {
		e.traceLog(strategy, "qty_clamped", map[string]float64{"requested": requested, "allowed": allowed})
	}
	if signal.StopLoss != nil {
		price := signal.StopLoss.Price
		entry.StopLossPrice = &price
	}
	if signal.TakeProfit != nil {
		price := signal.TakeProfit.Price
		entry.TakeProfitPrice = &price
	}

	if err := e.SignalUseCase.GenerateBuySignal(entry); err != nil {
		log.Printf("[engine] %s/%s: buy failed: %v", dbStrategy.Name, symbol, err)
		return err
	}
	return nil
}

func (e *Engine) processGoShort(strategy strategies.Strategy, dbStrategy entities.Strategy, symbol string, mode strategies.ExecutionMode, signal strategies.Signal) error {
	if signal.Sell == nil {
		msg := fmt.Sprintf("strategy %s: GoShort returned no Sell order despite ShouldShort=true", dbStrategy.Name)
		log.Print(msg)
		e.notifyError(dbStrategy, symbol, mode, msg)
		return fmt.Errorf("%s", msg)
	}

	entry := usecase.EntrySignal{
		Symbol:         symbol,
		StrategyID:     dbStrategy.ID,
		StrategyName:   dbStrategy.Name,
		Mode:           mode.String(),
		PositionSide:   entities.PositionSideShort,
		EntryPrice:     float32(signal.Sell.Price),
		MarginType:     strategyMarginType(dbStrategy),
		Leverage:       strategyLeverage(dbStrategy),
		MarketType:     strategyMarketType(dbStrategy),
		StopLossPct:    strategyStopLossPct(dbStrategy),
		PositionSizing: strategyPositionSizing(dbStrategy),
		RequestedQty:   signal.Sell.Qty,
	}
	entry.OnClamp = func(requested, allowed float64) {
		e.traceLog(strategy, "qty_clamped", map[string]float64{"requested": requested, "allowed": allowed})
	}
	if signal.StopLoss != nil {
		price := signal.StopLoss.Price
		entry.StopLossPrice = &price
	}
	if signal.TakeProfit != nil {
		price := signal.TakeProfit.Price
		entry.TakeProfitPrice = &price
	}

	if err := e.SignalUseCase.GenerateShortSignal(entry); err != nil {
		log.Printf("[engine] %s/%s: short failed: %v", dbStrategy.Name, symbol, err)
		return err
	}
	return nil
}

func (e *Engine) processUpdatePosition(dbStrategy entities.Strategy, symbol string, mode strategies.ExecutionMode, signal strategies.Signal) error {
	var exitOrder *strategies.Order
	if signal.Sell != nil {
		exitOrder = signal.Sell
	} else if signal.Buy != nil {
		exitOrder = signal.Buy
	}
	if exitOrder == nil {
		return nil // hold, or a trailing-stop-only adjustment (Out of Scope, Spec 03/05)
	}

	exit := usecase.ExitSignal{
		Symbol:       symbol,
		StrategyID:   dbStrategy.ID,
		StrategyName: dbStrategy.Name,
		Mode:         mode.String(),
		ExitPrice:    float32(exitOrder.Price),
		ExitReason:   ExitReasonStrategy,
	}

	if err := e.SignalUseCase.GenerateSellSignal(exit); err != nil {
		log.Printf("[engine] %s/%s: exit failed: %v", dbStrategy.Name, symbol, err)
		return err
	}
	return nil
}

func (e *Engine) notifyError(dbStrategy entities.Strategy, symbol string, mode strategies.ExecutionMode, message string) {
	e.notifyErrorWithPanic(dbStrategy, symbol, mode, message, false)
}

func (e *Engine) notifyErrorWithPanic(dbStrategy entities.Strategy, symbol string, mode strategies.ExecutionMode, message string, isPanic bool) {
	if e.Notifier == nil {
		return
	}
	data := map[string]any{"error": message, "context": "engine.Run"}
	if isPanic {
		data["panic"] = true
	}
	_ = e.Notifier.Send(context.Background(), notifier.Event{
		Type:       notifier.EventStrategyError,
		Timestamp:  time.Now(),
		StrategyID: dbStrategy.ID,
		Strategy:   dbStrategy.Name,
		Symbol:     symbol,
		Mode:       mode.String(),
		Message:    message,
		Data:       data,
	})
}

// incrementPanicCounter must pass exactly the label set strategy_panics_total
// is registered with ({strategy, symbol} in cmd/api and cmd/worker metrics
// modules): a mismatch makes prometheus' CounterVec.With panic, and this runs
// inside Run's recover - it would turn a recovered strategy panic into a
// process crash.
func (e *Engine) incrementPanicCounter(strategyName, symbol string) {
	if e.Metrics == nil {
		return
	}
	e.Metrics.IncrementCounter(metricStrategyPanics, map[string]string{"strategy": strategyName, "symbol": symbol})
}

func strategyStopLossPct(dbStrategy entities.Strategy) float64 {
	var config map[string]interface{}
	if err := json.Unmarshal(dbStrategy.StrategyConfiguration.Configuration, &config); err != nil {
		return 0
	}
	pct, _ := config["stop_loss_pct"].(float64)
	return pct
}

func strategyPositionSizing(dbStrategy entities.Strategy) *usecase.PositionSizingConfig {
	var config map[string]interface{}
	if err := json.Unmarshal(dbStrategy.StrategyConfiguration.Configuration, &config); err != nil {
		return nil
	}
	sizing, ok := config["position_sizing"].(map[string]interface{})
	if !ok {
		return nil
	}
	stType, okType := sizing["type"].(string)
	if !okType {
		return nil
	}
	var val float64
	switch v := sizing["value"].(type) {
	case float64:
		val = v
	case int:
		val = float64(v)
	case int64:
		val = float64(v)
	default:
		return nil
	}
	return &usecase.PositionSizingConfig{
		Type:  usecase.SizingType(stType),
		Value: val,
	}
}

func strategyLeverage(dbStrategy entities.Strategy) float32 {
	var config map[string]interface{}
	if err := json.Unmarshal(dbStrategy.StrategyConfiguration.Configuration, &config); err != nil {
		return 1
	}
	switch v := config["leverage"].(type) {
	case float64:
		if v >= 1 {
			return float32(v)
		}
	case int:
		if v >= 1 {
			return float32(v)
		}
	case int64:
		if v >= 1 {
			return float32(v)
		}
	}
	return 1
}

func strategyMarginType(dbStrategy entities.Strategy) entities.MarginType {
	var config map[string]interface{}
	if err := json.Unmarshal(dbStrategy.StrategyConfiguration.Configuration, &config); err != nil {
		return entities.Isolated
	}
	if mt, ok := config["margin_type"].(string); ok && strings.EqualFold(mt, "cross") {
		return entities.Cross
	}
	return entities.Isolated
}

func strategyMarketType(dbStrategy entities.Strategy) string {
	var config map[string]interface{}
	if err := json.Unmarshal(dbStrategy.StrategyConfiguration.Configuration, &config); err != nil {
		return "spot"
	}
	if mt, ok := config["market_type"].(string); ok && mt != "" {
		return strings.ToLower(mt)
	}
	return "spot"
}
