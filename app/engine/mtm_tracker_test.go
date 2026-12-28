package engine

import (
	"testing"
	"time"

	"go-trade-bot/app/entities"
	"go-trade-bot/internal/exchange"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMtMTracker_SpotIntraTradeCrashAndRecovery(t *testing.T) {
	tracker := newMtMTracker(1000.0, 0)
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	openSig := entities.Signal{
		ID: 1, Symbol: "ETHUSDT", Status: entities.Open, PositionSide: entities.PositionSideLong,
		Orders: []entities.Order{{
			PositionSide:   entities.PositionSideLong,
			EntryPrice:     2000,
			Quantity:       0.5, // $1000 notional, 1x spot
			InvestedAmount: 1000,
			Leverage:       1,
			MarginType:     entities.Isolated,
		}},
	}
	closedSig := openSig
	closedSig.Status = entities.Closed
	closedSig.Orders = []entities.Order{{
		PositionSide:   entities.PositionSideLong,
		EntryPrice:     2000,
		ExitPrice:      2200,
		Quantity:       0.5,
		InvestedAmount: 1000,
		Leverage:       1,
		MarginType:     entities.Isolated,
		Profit:         100, // +10% closed gain
		ExitReason:     "take_profit",
	}}

	// Bar 0: opens at 2000 (low 1800 must NOT count as pre-entry MAE).
	tracker.Observe(exchange.Candle{OpenTime: t0, Open: 2000, High: 2050, Low: 1800, Close: 2000}, []entities.Signal{openSig}, openSig)
	assert.Equal(t, 0.0, tracker.Excursion(1).maePct, "opening bar wick must not retroactively create MAE")

	// Bar 1: crashes to close=1000 (-50%), low=900 (-55%).
	tracker.Observe(exchange.Candle{OpenTime: t0.Add(24 * time.Hour), Open: 2000, High: 2000, Low: 900, Close: 1000}, []entities.Signal{openSig}, openSig)

	// Bar 2: recovers to 2200 and closes for +$100.
	tracker.Observe(exchange.Candle{OpenTime: t0.Add(48 * time.Hour), Open: 1000, High: 2250, Low: 1000, Close: 2200}, []entities.Signal{closedSig}, entities.Signal{})

	sum := tracker.Summary()
	require.NotNil(t, sum)
	assert.InDelta(t, 50.0, sum.MtMMaxDrawdownPct, 0.01)
	assert.InDelta(t, 55.0, sum.WickMaxDrawdownPct, 0.01)

	ex := tracker.Excursion(1)
	assert.InDelta(t, 55.0, ex.maePct, 0.01)
	assert.InDelta(t, 55.0, ex.marginMAEPct, 0.01)
	assert.InDelta(t, 12.5, ex.mfePct, 0.01)
}

func TestMtMTracker_Isolated10xLeverageCapAndMarginMAE(t *testing.T) {
	// $1000 account, $15 isolated margin at 10x ($150 notional) on SOLUSDT @ $100 -> qty 1.5
	tracker := newMtMTracker(1000.0, 0)
	t0 := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)

	openSig := entities.Signal{
		ID: 10, Symbol: "SOLUSDT", Status: entities.Open, PositionSide: entities.PositionSideLong,
		Orders: []entities.Order{{
			PositionSide:     entities.PositionSideLong,
			EntryPrice:       100,
			Quantity:         1.5,
			InitialMargin:    15,
			InvestedAmount:   15,
			Leverage:         10,
			MarginType:       entities.Isolated,
			EntryFee:         0.075,
			LiquidationPrice: 90.5,
		}},
	}

	// Bar 0: opens at 100.
	tracker.Observe(exchange.Candle{OpenTime: t0, Close: 100, High: 100, Low: 100}, []entities.Signal{openSig}, openSig)

	// Bar 1: wicks -2% to 98 (unleveraged MAE=2%, leveraged Margin MAE ~ (3.0 + 0.075)/15 = 20.5%).
	tracker.Observe(exchange.Candle{OpenTime: t0.Add(5 * time.Minute), Open: 100, High: 101, Low: 98, Close: 99.5}, []entities.Signal{openSig}, openSig)

	ex := tracker.Excursion(10)
	assert.InDelta(t, 2.0, ex.maePct, 0.01)
	assert.InDelta(t, 20.5, ex.marginMAEPct, 0.1)

	// Bar 2: catastrophic -25% flash wick to 75 -> isolated margin caps loss at -$15 (-1.5% of $1000 account),
	// AND liquidation price 90.5 clamps the wick before 75.
	tracker.Observe(exchange.Candle{OpenTime: t0.Add(10 * time.Minute), Open: 99.5, High: 99.5, Low: 75, Close: 91}, []entities.Signal{openSig}, openSig)
	sum := tracker.Summary()
	require.NotNil(t, sum)
	assert.LessOrEqual(t, sum.WickMaxDrawdownPct, 1.51, "isolated $15 margin cannot lose more than $15 (1.5% of $1000)")
	assert.LessOrEqual(t, tracker.Excursion(10).marginMAEPct, 100.0)
}

func TestMtMTracker_ShortFuturesUsesHighForWorstWickAndIncludesFunding(t *testing.T) {
	tracker := newMtMTracker(1000.0, 0)
	t0 := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)

	openSig := entities.Signal{
		ID: 20, Symbol: "NEARUSDT", Status: entities.Open, PositionSide: entities.PositionSideShort,
		Orders: []entities.Order{{
			PositionSide:       entities.PositionSideShort,
			EntryPrice:         2.00,
			Quantity:           75.0, // $150 notional, 10x -> $15 margin
			InitialMargin:      15.0,
			Leverage:           10,
			MarginType:         entities.Isolated,
			EntryFee:           0.075,
			AccumulatedFunding: 0.15,
			StopLossPrice:      2.04, // +2% stop
		}},
	}

	// Bar 0: opens short at 2.00.
	tracker.Observe(exchange.Candle{OpenTime: t0, Close: 2.00, High: 2.00, Low: 2.00}, []entities.Signal{openSig}, openSig)

	// Bar 1: spikes up to High=2.03 (+1.5% adverse for short) and Low=1.96 (+2.0% favorable for short).
	tracker.Observe(exchange.Candle{OpenTime: t0.Add(15 * time.Minute), Open: 2.00, High: 2.03, Low: 1.96, Close: 1.98}, []entities.Signal{openSig}, openSig)

	ex := tracker.Excursion(20)
	assert.InDelta(t, 1.5, ex.maePct, 0.01, "short MAE must track High above entry")
	assert.InDelta(t, 2.0, ex.mfePct, 0.01, "short MFE must track Low below entry")
	// Adverse PnL at 2.03 = -0.03*75 - 0.075 - 0.15 = -2.475 -> 2.475/15 = 16.5% margin ROE MAE.
	assert.InDelta(t, 16.5, ex.marginMAEPct, 0.1)
}
