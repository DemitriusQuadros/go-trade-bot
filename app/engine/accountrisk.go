package engine

import (
	"fmt"
	"time"

	"go-trade-bot/app/entities"
	"go-trade-bot/app/strategies"
)

// RiskLimits are the platform-wide protections the engine enforces for every
// strategy, independent of what any script does. Zero values disable a limit.
type RiskLimits struct {
	// MaxAccountDailyLossUSD blocks new entries for ALL strategies of the same
	// effective mode once their combined realized PnL since 00:00 UTC reaches
	// -limit. Exits are never blocked.
	MaxAccountDailyLossUSD float64
}

// accountPnLReader is the optional capability the circuit breaker needs from
// the signal use case. It is optional so the engine's existing SignalUseCase
// mocks and the backtest in-memory use case keep working; when a limit is
// configured but the capability is missing, entries are blocked (fail closed).
type accountPnLReader interface {
	AccountRealizedPnL(mode string, from, to time.Time) (float64, error)
}

// accountLossHalted is the account-wide counterpart of dailyLossHalted. It is
// stateless (derived from the closed-trade ledger every cycle), uses the latest
// candle's UTC day as "now" like R-01, and fails closed: if the ledger cannot
// be read, entries are blocked and the error is returned.
func (e *Engine) accountLossHalted(strategy strategies.Strategy, dbStrategy entities.Strategy, symbol string, mode strategies.ExecutionMode, ctx strategies.Context) (bool, error) {
	limit := e.Risk.MaxAccountDailyLossUSD
	if limit <= 0 || len(ctx.Candles) == 0 {
		return false, nil
	}
	reader, ok := e.SignalUseCase.(accountPnLReader)
	if !ok {
		return true, fmt.Errorf("account loss limit is set but the signal use case cannot read account PnL; entries blocked")
	}
	now := ctx.Candles[len(ctx.Candles)-1].OpenTime
	from := utcDayStart(now)

	pnl, err := reader.AccountRealizedPnL(mode.String(), from, from.Add(24*time.Hour))
	if err != nil {
		return true, fmt.Errorf("account loss check failed for %s, entries blocked: %w", dbStrategy.Name, err)
	}
	if pnl > -limit {
		return false, nil
	}

	loss := -pnl
	e.traceLog(strategy, "account_loss_halt", map[string]float64{"realized_loss": loss, "limit": limit})

	// Once per mode per UTC day across all strategies.
	key := fmt.Sprintf("account-loss-halt:%s:%s", mode.String(), from.Format("2006-01-02"))
	if e.Cache != nil {
		if _, seen := e.Cache.Get(key); !seen {
			e.Cache.Set(key, true)
			e.notifyError(dbStrategy, symbol, mode, fmt.Sprintf(
				"ACCOUNT circuit breaker (%s): combined realized loss %.2f >= limit %.2f; new entries blocked for all strategies until %s UTC",
				mode.String(), loss, limit, from.Add(24*time.Hour).Format("2006-01-02 15:04")))
		}
	}
	return true, nil
}
