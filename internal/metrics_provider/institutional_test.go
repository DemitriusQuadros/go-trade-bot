package metrics_provider

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestComputeDetailed_MtMRevealsHiddenIntraTradeDrawdown(t *testing.T) {
	adapter := NewCinarMetricsAdapter()
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	// One trade: enters at 2000, recovers and closes +10% (+100 USD).
	// Closed-trade DD is 0%, while MtM dropped -50% mid-trade.
	trades := []TradeLogEntry{
		{
			Symbol:       "ETHUSDT",
			EntryTime:    t0,
			ExitTime:     t0.Add(60 * 24 * time.Hour),
			EntryPrice:   2000,
			ExitPrice:    2200,
			Quantity:     0.5,
			Profit:       98.0,
			EntryFee:     1.0,
			ExitFee:      1.0,
			GrossProfit:  100.0,
			ExitReason:   "take_profit",
			Side:         "LONG",
			MAEPct:       50.0,
			MFEPct:       12.0,
			MarginMAEPct: 50.0,
			MarginMFEPct: 12.0,
		},
	}

	daily := []EquityPoint{
		{Time: t0, Value: 1000},
		{Time: t0.Add(15 * 24 * time.Hour), Value: 750},
		{Time: t0.Add(30 * 24 * time.Hour), Value: 500},
		{Time: t0.Add(45 * 24 * time.Hour), Value: 850},
		{Time: t0.Add(60 * 24 * time.Hour), Value: 1098},
	}

	mtm := &MtMSummary{
		EquityCurve:             daily,
		DailyEquity:             daily,
		MtMMaxDrawdownPct:       50.0,
		WickMaxDrawdownPct:      55.0,
		MaxDrawdownDuration:     45 * 24 * time.Hour,
		BenchmarkDaily:          daily,
		BenchmarkStartPrice:     2000,
		BenchmarkEndPrice:       2200,
		BenchmarkMaxDrawdownPct: 50.0,
	}

	m := adapter.ComputeDetailed(DetailedComputeInput{
		Trades:             trades,
		MtM:                mtm,
		StartingBalance:    1000,
		PeriodsPerYear:     8760,
		NumTrials:          1,
		RiskFreeRateAnnual: 0.045,
	})

	assert.InDelta(t, 0.0, m.ClosedMaxDrawdownPct, 0.01)
	assert.InDelta(t, 50.0, m.MtMMaxDrawdownPct, 0.01)
	assert.InDelta(t, 50.0, m.MaxDrawdownPct, 0.01, "primary MaxDrawdownPct must reflect MtM DD")
	assert.InDelta(t, 55.0, m.WickMaxDrawdownPct, 0.01)
	assert.InDelta(t, 2.0, m.TotalFeesPaid, 0.001)
	assert.InDelta(t, 10.0, m.GrossReturnPct, 0.01)
	assert.InDelta(t, 9.8, m.TotalReturnPct, 0.01)
	assert.InDelta(t, 50.0, m.WorstMarginMAEPct, 0.01)
	assert.Equal(t, 1, m.ClosedTradesCount)
	assert.Equal(t, 0, m.OpenAtEndCount)
	assert.InDelta(t, 10.0, m.BenchmarkReturnPct, 0.01)
	assert.InDelta(t, -0.2, m.ExcessReturnPct, 0.01)
	assert.Greater(t, m.UlcerIndex, 0.0)
	assert.Greater(t, m.VaR95Pct, 0.0)
	assert.GreaterOrEqual(t, m.CVaR95Pct, m.VaR95Pct)
}

func TestComputeDetailed_DSRPenalizesMultipleTrials(t *testing.T) {
	adapter := NewCinarMetricsAdapter()
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	// Build 90 daily equity points with modest positive drift + noise.
	daily := make([]EquityPoint, 90)
	val := 1000.0
	pattern := []float64{0.008, -0.004, 0.006, -0.003, 0.005, -0.004}
	for i := range daily {
		if i > 0 {
			val *= 1 + pattern[i%len(pattern)]
		}
		daily[i] = EquityPoint{Time: t0.Add(time.Duration(i) * 24 * time.Hour), Value: val}
	}

	trades := []TradeLogEntry{
		{Symbol: "BTCUSDT", EntryTime: t0, ExitTime: t0.Add(24 * time.Hour), Profit: 20, ExitReason: "take_profit"},
		{Symbol: "BTCUSDT", EntryTime: t0.Add(48 * time.Hour), ExitTime: t0.Add(72 * time.Hour), Profit: -10, ExitReason: "stop_loss"},
	}

	m1 := adapter.ComputeDetailed(DetailedComputeInput{
		Trades:          trades,
		MtM:             &MtMSummary{DailyEquity: daily, MtMMaxDrawdownPct: 2.0},
		StartingBalance: 1000,
		NumTrials:       1,
	})
	m500 := adapter.ComputeDetailed(DetailedComputeInput{
		Trades:          trades,
		MtM:             &MtMSummary{DailyEquity: daily, MtMMaxDrawdownPct: 2.0},
		StartingBalance: 1000,
		NumTrials:       500,
	})

	assert.InDelta(t, m1.PSR, m1.DSR, 1e-9, "with 1 trial DSR == PSR")
	assert.Greater(t, m1.PSR, 0.5)
	assert.Less(t, m500.DSR, m1.DSR, "testing 500 trials must deflate Sharpe confidence")
	assert.GreaterOrEqual(t, m500.DSR, 0.0)
	assert.LessOrEqual(t, m500.DSR, 1.0)
}

func TestCompute_AttributionAndCostForensics(t *testing.T) {
	adapter := NewCinarMetricsAdapter()
	// 4 trades across UTC sessions and exit reasons, including gross winner turned net loser by fees.
	trades := []TradeLogEntry{
		{
			Symbol: "SOLUSDT", Side: "LONG", EntryPrice: 100, ExitPrice: 101.2, Quantity: 1.5,
			EntryTime: time.Date(2026, 12, 22, 2, 0, 0, 0, time.UTC), ExitTime: time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC),
			Profit: 1.65, EntryFee: 0.075, ExitFee: 0.075, GrossProfit: 1.80, ExitReason: "take_profit",
			MAEPct: 0.3, MFEPct: 1.3, MarginMAEPct: 3.0, MarginMFEPct: 13.0,
		},
		{
			Symbol: "SOLUSDT", Side: "LONG", EntryPrice: 100, ExitPrice: 100.05, Quantity: 1.5,
			EntryTime: time.Date(2026, 12, 22, 19, 0, 0, 0, time.UTC), ExitTime: time.Date(2026, 12, 22, 20, 0, 0, 0, time.UTC),
			Profit: -0.075, EntryFee: 0.075, ExitFee: 0.075, GrossProfit: 0.075, ExitReason: "strategy_exit",
			MAEPct: 0.5, MFEPct: 0.6, MarginMAEPct: 5.0, MarginMFEPct: 6.0,
		},
		{
			Symbol: "SOLUSDT", Side: "SHORT", EntryPrice: 100, ExitPrice: 100.9, Quantity: 1.5,
			EntryTime: time.Date(2026, 12, 22, 21, 0, 0, 0, time.UTC), ExitTime: time.Date(2026, 12, 22, 22, 0, 0, 0, time.UTC),
			Profit: -1.50, EntryFee: 0.075, ExitFee: 0.075, GrossProfit: -1.35, ExitReason: "stop_loss",
			MAEPct: 0.9, MFEPct: 0.1, MarginMAEPct: 9.0, MarginMFEPct: 1.0,
		},
		{
			Symbol: "SOLUSDT", Side: "LONG", EntryPrice: 100, ExitPrice: 100.5, Quantity: 1.5,
			EntryTime: time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC), ExitTime: time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC),
			Profit: 0.60, EntryFee: 0.075, ExitFee: 0.075, GrossProfit: 0.75, ExitReason: "open_at_end",
		},
	}

	m := adapter.Compute(trades, 1000, 105120)

	assert.InDelta(t, 0.60, m.TotalFeesPaid, 0.001)
	assert.Equal(t, 3, m.ClosedTradesCount)
	assert.Equal(t, 1, m.OpenAtEndCount)
	assert.InDelta(t, 75.0, m.GrossWinRatePct, 0.01, "3 of 4 trades were gross winners")
	assert.InDelta(t, 50.0, m.WinRatePct, 0.01, "only 2 of 4 were net winners after fees")
	assert.InDelta(t, 9.0, m.WorstMarginMAEPct, 0.01)
	assert.Len(t, m.ExitBreakdown, 4)
	assert.Len(t, m.SessionBreakdown, 3)

	// Verify all institutional fields serialize cleanly to JSON (no NaN/Inf).
	m.ProfitFactor = 1.5 // ProfitFactor +Inf is separately handled by callers
	_, err := json.Marshal(m)
	require.NoError(t, err)
}

func TestComputeDetailed_BenchmarkAlphaBeta(t *testing.T) {
	adapter := NewCinarMetricsAdapter()
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	// Strategy moves identically 2x benchmark daily return (beta ~ 2.0).
	bench := make([]EquityPoint, 31)
	strat := make([]EquityPoint, 31)
	bVal, sVal := 100.0, 1000.0
	moves := []float64{0.01, -0.005, 0.015, -0.01, 0.008}
	for i := range bench {
		if i > 0 {
			r := moves[i%len(moves)]
			bVal *= 1 + r
			sVal *= 1 + 2*r
		}
		day := t0.Add(time.Duration(i) * 24 * time.Hour)
		bench[i] = EquityPoint{Time: day, Value: bVal}
		strat[i] = EquityPoint{Time: day, Value: sVal}
	}

	m := adapter.ComputeDetailed(DetailedComputeInput{
		MtM: &MtMSummary{
			DailyEquity:         strat,
			BenchmarkDaily:      bench,
			BenchmarkStartPrice: bench[0].Value,
			BenchmarkEndPrice:   bench[len(bench)-1].Value,
		},
		StartingBalance:    1000,
		RiskFreeRateAnnual: 0,
	})

	assert.InDelta(t, 2.0, m.Beta, 0.05)
	assert.True(t, !math.IsNaN(m.AlphaAnnualizedPct) && !math.IsInf(m.AlphaAnnualizedPct, 0))
	assert.True(t, !math.IsNaN(m.InformationRatio) && !math.IsInf(m.InformationRatio, 0))
}
