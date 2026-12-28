package engine

import (
	"context"

	"go-trade-bot/app/entities"
	"go-trade-bot/app/strategies"
	"go-trade-bot/internal/exchange"
	"go-trade-bot/internal/feed"
	"go-trade-bot/internal/metrics_provider"
)

type SignalRepositoryReader interface {
	GetAll() ([]entities.Signal, error)
	GetOpenSignals(symbol string, strategyId uint) (entities.Signal, error)
}

// ReplayDriver drives Engine.Run once per candle delivered by a Feed.
type ReplayDriver struct {
	Feed       feed.Feed
	Exchange   *SimulatedFillExchange
	Engine     *Engine
	Strategy   strategies.Strategy
	DBStrategy entities.Strategy
	Symbol     string
	Mode       strategies.ExecutionMode
	SignalRepo SignalRepositoryReader
}

func NewReplayDriver(
	f feed.Feed,
	ex *SimulatedFillExchange,
	eng *Engine,
	strat strategies.Strategy,
	dbStrat entities.Strategy,
	symbol string,
	mode strategies.ExecutionMode,
	signalRepo SignalRepositoryReader,
) *ReplayDriver {
	return &ReplayDriver{
		Feed:       f,
		Exchange:   ex,
		Engine:     eng,
		Strategy:   strat,
		DBStrategy: dbStrat,
		Symbol:     symbol,
		Mode:       mode,
		SignalRepo: signalRepo,
	}
}

// ReplayResult bundles the closed/open trade log with the candle-by-candle
// leverage-aware Mark-to-Market summary recorded during ReplayDriver.RunWithMtM.
type ReplayResult struct {
	Trades []metrics_provider.TradeLogEntry
	MtM    *metrics_provider.MtMSummary
}

// Run consumes the Feed to exhaustion, calling Engine.Run once per candle.
func (d *ReplayDriver) Run(ctx context.Context) ([]metrics_provider.TradeLogEntry, error) {
	res, err := d.RunWithMtM(ctx, 1000.0)
	return res.Trades, err
}

// RunWithMtM consumes the Feed to exhaustion while recording bar-by-bar
// Mark-to-Market equity, intra-bar wick drawdown, benchmark series, and
// per-trade MAE/MFE (unleveraged and leveraged margin ROE).
func (d *ReplayDriver) RunWithMtM(ctx context.Context, startingBalance float64) (ReplayResult, error) {
	var lastCandle exchange.Candle
	slippagePct := 0.0
	if d.Exchange != nil {
		slippagePct = d.Exchange.policy.SlippagePct
	}
	tracker := newMtMTracker(startingBalance, slippagePct)

	for {
		select {
		case <-ctx.Done():
			trades, err := d.collectTradeLog(lastCandle, tracker)
			return ReplayResult{Trades: trades, MtM: tracker.Summary()}, err
		default:
		}

		c, ok := d.Feed.Next()
		if !ok {
			break
		}
		lastCandle = c

		d.Exchange.SetSimulatedTime(c.OpenTime, c)

		_ = d.Engine.Run(ctx, d.Strategy, d.DBStrategy, d.Symbol, d.Mode)

		if d.SignalRepo != nil {
			allSignals, _ := d.SignalRepo.GetAll()
			openSig, _ := d.SignalRepo.GetOpenSignals(d.Symbol, d.DBStrategy.ID)
			tracker.Observe(c, filterSignalsForRun(allSignals, d.DBStrategy.ID, d.Symbol), openSig)
		}
	}

	trades, err := d.collectTradeLog(lastCandle, tracker)
	return ReplayResult{Trades: trades, MtM: tracker.Summary()}, err
}

func filterSignalsForRun(all []entities.Signal, strategyID uint, symbol string) []entities.Signal {
	out := make([]entities.Signal, 0, len(all))
	for _, s := range all {
		if s.StrategyID == strategyID && s.Symbol == symbol {
			out = append(out, s)
		}
	}
	return out
}

func (d *ReplayDriver) collectTradeLog(lastCandle exchange.Candle, tracker *mtmTracker) ([]metrics_provider.TradeLogEntry, error) {
	if d.SignalRepo == nil {
		return []metrics_provider.TradeLogEntry{}, nil
	}

	signals, err := d.SignalRepo.GetAll()
	if err != nil {
		return nil, err
	}

	tradeLog := make([]metrics_provider.TradeLogEntry, 0, len(signals))

	for _, s := range signals {
		if s.StrategyID != d.DBStrategy.ID || s.Symbol != d.Symbol {
			continue
		}
		if len(s.Orders) == 0 {
			continue
		}

		order := s.Orders[0]
		entryTime := order.CreatedAt
		if entryTime.IsZero() {
			entryTime = s.CreatedAt
		}

		side := string(order.PositionSide)
		if side == "" {
			side = "LONG"
		}

		if s.Status == entities.Closed {
			exitTime := order.UpdatedAt
			if exitTime.IsZero() {
				exitTime = s.UpdatedAt
			}
			// The real reason is persisted on the order. Rows closed before
			// that column existed fall back to the old guess from the profit
			// sign, which labelled every profitable exit "take_profit" and
			// every loss "stop_loss" regardless of what actually closed it.
			exitReason := order.ExitReason
			if exitReason == "" {
				exitReason = "manual"
				if order.Profit > 0 {
					exitReason = "take_profit"
				} else if order.Profit < 0 {
					exitReason = "stop_loss"
				}
			}

			var ex tradeExcursion
			if tracker != nil {
				ex = tracker.Excursion(s.ID)
			}
			entryFee := float64(order.EntryFee)
			exitFee := float64(order.ExitFee)
			funding := float64(order.AccumulatedFunding)
			profit := float64(order.Profit)
			margin := effectiveMargin(order)

			tradeLog = append(tradeLog, metrics_provider.TradeLogEntry{
				Symbol:           s.Symbol,
				EntryTime:        entryTime,
				EntryPrice:       float64(order.EntryPrice),
				ExitTime:         exitTime,
				ExitPrice:        float64(order.ExitPrice),
				Quantity:         float64(order.Quantity),
				Profit:           profit,
				ExitReason:       exitReason,
				Side:             side,
				Leverage:         float64(order.Leverage),
				MarginType:       string(order.MarginType),
				InitialMargin:    margin,
				LiquidationPrice: float64(order.LiquidationPrice),
				EntryFee:         entryFee,
				ExitFee:          exitFee,
				FundingPaid:      funding,
				GrossProfit:      profit + entryFee + exitFee + funding,
				MAEPct:           ex.maePct,
				MFEPct:           ex.mfePct,
				MarginMAEPct:     ex.marginMAEPct,
				MarginMFEPct:     ex.marginMFEPct,
			})
		} else if s.Status == entities.Open {
			// Mark-to-market for open position at end
			exitPrice := float64(order.EntryPrice)
			if lastCandle.Close > 0 {
				exitPrice = lastCandle.Close
			}
			entryFee := float64(order.EntryFee)
			exitFee := float64(order.ExitFee)
			funding := float64(order.AccumulatedFunding)
			var grossProfit float64
			if order.PositionSide == entities.PositionSideShort {
				grossProfit = (float64(order.EntryPrice) - exitPrice) * float64(order.Quantity)
			} else {
				grossProfit = (exitPrice - float64(order.EntryPrice)) * float64(order.Quantity)
			}
			unrealizedProfit := grossProfit - (entryFee + exitFee + funding)

			var ex tradeExcursion
			if tracker != nil {
				ex = tracker.Excursion(s.ID)
			}

			tradeLog = append(tradeLog, metrics_provider.TradeLogEntry{
				Symbol:           s.Symbol,
				EntryTime:        entryTime,
				EntryPrice:       float64(order.EntryPrice),
				ExitTime:         lastCandle.OpenTime,
				ExitPrice:        exitPrice,
				Quantity:         float64(order.Quantity),
				Profit:           unrealizedProfit,
				ExitReason:       "open_at_end",
				Side:             side,
				Leverage:         float64(order.Leverage),
				MarginType:       string(order.MarginType),
				InitialMargin:    effectiveMargin(order),
				LiquidationPrice: float64(order.LiquidationPrice),
				EntryFee:         entryFee,
				ExitFee:          exitFee,
				FundingPaid:      funding,
				GrossProfit:      grossProfit,
				MAEPct:           ex.maePct,
				MFEPct:           ex.mfePct,
				MarginMAEPct:     ex.marginMAEPct,
				MarginMFEPct:     ex.marginMFEPct,
			})
		}
	}

	return tradeLog, nil
}
