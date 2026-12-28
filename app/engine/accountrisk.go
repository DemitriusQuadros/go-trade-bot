package engine

import (
	"context"
	"fmt"
	"time"

	"go-trade-bot/app/entities"
	"go-trade-bot/app/strategies"
)

// RiskLimits are the platform-wide protections the engine enforces for every
// strategy, independent of what any script does. Zero/false/empty disables a limit.
type RiskLimits struct {
	// MaxAccountDailyLossUSD blocks new entries for ALL strategies of the same
	// effective mode once their combined PnL since 00:00 UTC reaches -limit.
	// Exits are never blocked.
	MaxAccountDailyLossUSD float64
	// IncludeUnrealizedInDailyLoss includes current open MtM unrealized PnL
	// across all open positions of the same mode in the daily circuit breaker.
	IncludeUnrealizedInDailyLoss bool
	// MaxConcurrentPositions caps total simultaneous open positions across all
	// strategies of the same mode (0 = unlimited).
	MaxConcurrentPositions int
	// PreventDuplicateSymbol blocks opening a symbol if any strategy of the
	// same mode already holds an open position on that symbol.
	PreventDuplicateSymbol bool
	// BlockedUTCHours blocks new entries during the listed UTC hours (0..23).
	BlockedUTCHours []int
}

// accountPnLReader is the optional capability the circuit breaker needs from
// the signal use case. It is optional so the engine's existing SignalUseCase
// mocks and the backtest in-memory use case keep working; when a limit is
// configured but the capability is missing, entries are blocked (fail closed).
type accountPnLReader interface {
	AccountRealizedPnL(mode string, from, to time.Time) (float64, error)
}

// openPositionsByModeReader is the optional capability needed for global
// concurrency caps, anti-duplicate symbol guards, and unrealized MtM daily
// loss checks. Fails closed if a guard requiring it is enabled and missing.
type openPositionsByModeReader interface {
	OpenPositionsByMode(mode string) ([]entities.Signal, error)
}

// openExcursionUpdater persists running live/dryrun intra-trade MAE/MFE on
// open orders during Engine.Run. Optional so mocks/backtests are unaffected.
type openExcursionUpdater interface {
	UpdateOpenExcursion(symbol string, strategyID uint, candleHigh, candleLow, currentClose float64) error
}

// accountLossHalted enforces all platform-wide entry guardrails (blocked UTC
// hours, max concurrent positions, anti-duplicate symbol, and realized +
// optional unrealized MtM account daily loss circuit breaker). Exits are never
// blocked, and every check fails closed on data errors.
func (e *Engine) accountLossHalted(strategy strategies.Strategy, dbStrategy entities.Strategy, symbol string, mode strategies.ExecutionMode, ctx strategies.Context) (bool, error) {
	if len(ctx.Candles) == 0 {
		return false, nil
	}
	now := ctx.Candles[len(ctx.Candles)-1].OpenTime

	// 1. Global UTC session blackout (e.g., thin liquidity / macro hours).
	if len(e.Risk.BlockedUTCHours) > 0 && !now.IsZero() {
		hour := now.UTC().Hour()
		for _, blocked := range e.Risk.BlockedUTCHours {
			if hour == blocked {
				e.traceLog(strategy, "session_blackout_halt", map[string]float64{"utc_hour": float64(hour)})
				return true, nil
			}
		}
	}

	// 2. Open-position guards (max concurrent positions & anti-duplicate symbol)
	//    and optional unrealized MtM fetch for the daily circuit breaker.
	needOpenPositions := e.Risk.MaxConcurrentPositions > 0 ||
		e.Risk.PreventDuplicateSymbol ||
		(e.Risk.MaxAccountDailyLossUSD > 0 && e.Risk.IncludeUnrealizedInDailyLoss)

	var openSignals []entities.Signal
	if needOpenPositions {
		reader, ok := e.SignalUseCase.(openPositionsByModeReader)
		if !ok {
			return true, fmt.Errorf("global position/MtM risk guard is enabled but the signal use case cannot list open positions by mode; entries blocked")
		}
		var err error
		openSignals, err = reader.OpenPositionsByMode(mode.String())
		if err != nil {
			return true, fmt.Errorf("global open-position risk check failed for %s, entries blocked: %w", dbStrategy.Name, err)
		}

		if e.Risk.MaxConcurrentPositions > 0 && len(openSignals) >= e.Risk.MaxConcurrentPositions {
			e.traceLog(strategy, "max_positions_halt", map[string]float64{
				"open_positions": float64(len(openSignals)),
				"limit":          float64(e.Risk.MaxConcurrentPositions),
			})
			return true, nil
		}

		if e.Risk.PreventDuplicateSymbol {
			for _, open := range openSignals {
				if open.Symbol == symbol {
					e.traceLog(strategy, "duplicate_symbol_halt", map[string]float64{
						"existing_strategy_id": float64(open.StrategyID),
					})
					return true, nil
				}
			}
		}
	}

	// 3. Account-wide daily loss circuit breaker (realized + optional unrealized MtM).
	limit := e.Risk.MaxAccountDailyLossUSD
	if limit <= 0 {
		return false, nil
	}
	reader, ok := e.SignalUseCase.(accountPnLReader)
	if !ok {
		return true, fmt.Errorf("account loss limit is set but the signal use case cannot read account PnL; entries blocked")
	}
	from := utcDayStart(now)

	realizedPnL, err := reader.AccountRealizedPnL(mode.String(), from, from.Add(24*time.Hour))
	if err != nil {
		return true, fmt.Errorf("account loss check failed for %s, entries blocked: %w", dbStrategy.Name, err)
	}

	totalPnL := realizedPnL
	var unrealizedPnL float64
	if e.Risk.IncludeUnrealizedInDailyLoss && len(openSignals) > 0 {
		uPnL, uErr := e.computeOpenUnrealizedPnL(openSignals, symbol, ctx.Price)
		if uErr != nil {
			return true, fmt.Errorf("account MtM unrealized PnL check failed for %s, entries blocked: %w", dbStrategy.Name, uErr)
		}
		unrealizedPnL = uPnL
		totalPnL += unrealizedPnL
	}

	if totalPnL > -limit {
		return false, nil
	}

	loss := -totalPnL
	e.traceLog(strategy, "account_loss_halt", map[string]float64{
		"realized_loss":   -realizedPnL,
		"unrealized_pnl":  unrealizedPnL,
		"effective_loss":  loss,
		"limit":           limit,
	})

	// Once per mode per UTC day across all strategies.
	key := fmt.Sprintf("account-loss-halt:%s:%s", mode.String(), from.Format("2006-01-02"))
	if e.Cache != nil {
		if _, seen := e.Cache.Get(key); !seen {
			e.Cache.Set(key, true)
			kind := "realized"
			if e.Risk.IncludeUnrealizedInDailyLoss {
				kind = "realized+unrealized MtM"
			}
			e.notifyError(dbStrategy, symbol, mode, fmt.Sprintf(
				"ACCOUNT circuit breaker (%s): combined %s loss %.2f >= limit %.2f; new entries blocked for all strategies until %s UTC",
				mode.String(), kind, loss, limit, from.Add(24*time.Hour).Format("2006-01-02 15:04")))
		}
	}
	return true, nil
}

// computeOpenUnrealizedPnL marks every currently open signal of the mode to
// market using latest ticker prices (with the current symbol's ctx.Price
// avoiding an extra exchange round trip when it's the only open symbol).
func (e *Engine) computeOpenUnrealizedPnL(openSignals []entities.Signal, currentSymbol string, currentPrice float64) (float64, error) {
	prices := map[string]float64{}
	if currentSymbol != "" && currentPrice > 0 {
		prices[currentSymbol] = currentPrice
	}

	needFetch := false
	for _, s := range openSignals {
		if _, ok := prices[s.Symbol]; !ok {
			needFetch = true
			break
		}
	}
	if needFetch {
		if e.Exchange == nil {
			return 0, fmt.Errorf("exchange client unavailable for MtM pricing")
		}
		tickers, err := e.Exchange.ListTickerPrices(context.Background(), "")
		if err != nil {
			return 0, err
		}
		for _, tk := range tickers {
			if tk.Price > 0 {
				prices[tk.Symbol] = tk.Price
			}
		}
	}

	var total float64
	for _, s := range openSignals {
		if len(s.Orders) == 0 {
			continue
		}
		ord := s.Orders[0]
		px, ok := prices[s.Symbol]
		if !ok || px <= 0 {
			continue
		}
		entry := float64(ord.EntryPrice)
		qty := float64(ord.Quantity)
		isShort := s.PositionSide == entities.PositionSideShort || ord.PositionSide == entities.PositionSideShort
		var pnl float64
		if isShort {
			pnl = (entry - px) * qty
		} else {
			pnl = (px - entry) * qty
		}
		pnl -= float64(ord.EntryFee) + float64(ord.AccumulatedFunding)

		// Respect isolated margin loss floor so an isolated position cannot
		// exceed -InitialMargin.
		if ord.MarginType != entities.Cross {
			margin := effectiveMargin(ord)
			if margin > 0 && pnl < -margin {
				pnl = -margin
			}
		}
		total += pnl
	}
	return total, nil
}
