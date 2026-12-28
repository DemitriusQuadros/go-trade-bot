package engine

import (
	"math"
	"time"

	"go-trade-bot/app/entities"
	"go-trade-bot/internal/exchange"
	"go-trade-bot/internal/metrics_provider"
)

// maxStoredEquityPoints caps the downsampled MtM EquityCurve persisted inside
// BacktestRun.MetricsJSON so multi-month 5m runs stay lean in Postgres while
// exact full-resolution drawdowns are still computed across every raw candle.
const maxStoredEquityPoints = 1000

type tradeExcursion struct {
	maePct       float64
	mfePct       float64
	marginMAEPct float64
	marginMFEPct float64
}

// mtmTracker computes bar-by-bar leverage-aware Mark-to-Market equity, exact
// close & intra-bar wick drawdowns, per-trade MAE/MFE (price and leveraged
// margin ROE), and Buy-and-Hold benchmark series during ReplayDriver execution.
type mtmTracker struct {
	startingBalance float64
	slippagePct     float64

	realizedPnL    float64
	closedSeen     map[uint]bool
	excursions     map[uint]*tradeExcursion
	prevOpenSignal entities.Signal

	// Full-resolution drawdown tracking across every candle.
	peakCloseEquity float64
	peakCloseTime   time.Time
	peakWickEquity  float64
	mtmMaxDDPct     float64
	wickMaxDDPct    float64
	maxDDDuration   time.Duration

	// Downsampled / daily equity series.
	rawClosePoints []metrics_provider.EquityPoint
	dailyEquity    []metrics_provider.EquityPoint
	lastEquityDay  string

	// Benchmark (Buy & Hold underlying) tracking.
	benchStartPrice float64
	benchEndPrice   float64
	benchPeak       float64
	benchMaxDDPct   float64
	benchDaily      []metrics_provider.EquityPoint
	lastBenchDay    string
}

func newMtMTracker(startingBalance, slippagePct float64) *mtmTracker {
	if startingBalance <= 0 {
		startingBalance = 1000.0
	}
	return &mtmTracker{
		startingBalance: startingBalance,
		slippagePct:     slippagePct,
		closedSeen:      make(map[uint]bool),
		excursions:      make(map[uint]*tradeExcursion),
		peakCloseEquity: startingBalance,
		peakWickEquity:  startingBalance,
	}
}

// Observe updates MtM equity, drawdowns, benchmark, and per-trade MAE/MFE for
// candle c after Engine.Run has executed for candle c.
func (m *mtmTracker) Observe(c exchange.Candle, allSignals []entities.Signal, currentOpen entities.Signal) {
	if c.Close <= 0 {
		return
	}

	// 1. Update benchmark (Buy & Hold underlying asset).
	m.observeBenchmark(c)

	prevRealizedCash := m.startingBalance + m.realizedPnL

	// 2. Detect newly closed signals on this candle so we capture their final
	//    intra-bar wick before folding their realized profit into cash.
	var closedOnThisBar []entities.Signal
	for _, s := range allSignals {
		if s.Status == entities.Closed && !m.closedSeen[s.ID] {
			m.closedSeen[s.ID] = true
			closedOnThisBar = append(closedOnThisBar, s)
		}
	}

	worstEquityThisBar := prevRealizedCash
	for _, s := range closedOnThisBar {
		if len(s.Orders) == 0 {
			continue
		}
		ord := s.Orders[0]
		// Only evaluate intra-bar wicks if the trade was already open entering
		// this candle (avoids look-ahead on a same-bar open+close).
		if m.prevOpenSignal.ID == s.ID {
			worstUPnL := m.updateTradeExcursionOnBar(s.ID, ord, c, true)
			if eq := prevRealizedCash + worstUPnL; eq < worstEquityThisBar {
				worstEquityThisBar = eq
			}
		}
		m.realizedPnL += float64(ord.Profit)
	}

	realizedCash := m.startingBalance + m.realizedPnL
	closeEquity := realizedCash
	if realizedCash < worstEquityThisBar {
		worstEquityThisBar = realizedCash
	}

	// 3. Evaluate currently open position (if any) at bar close & intra-bar wick.
	if currentOpen.ID != 0 && len(currentOpen.Orders) > 0 {
		ord := currentOpen.Orders[0]
		isCarriedOver := m.prevOpenSignal.ID == currentOpen.ID

		if isCarriedOver {
			worstUPnL := m.updateTradeExcursionOnBar(currentOpen.ID, ord, c, false)
			if eq := realizedCash + worstUPnL; eq < worstEquityThisBar {
				worstEquityThisBar = eq
			}
		} else {
			// Newly opened at this candle's close: initialize excursion entry
			// without retroactively charging pre-entry intra-bar wicks.
			m.ensureExcursion(currentOpen.ID)
		}

		closeUPnL := m.unrealizedPnL(ord, c.Close, realizedCash)
		closeEquity = realizedCash + closeUPnL
		if closeEquity < 0 {
			closeEquity = 0
		}
		if closeEquity < worstEquityThisBar {
			worstEquityThisBar = closeEquity
		}
	}

	if worstEquityThisBar < 0 {
		worstEquityThisBar = 0
	}

	// 4. Update exact full-resolution drawdowns & time-under-water.
	if m.peakCloseTime.IsZero() {
		m.peakCloseTime = c.OpenTime
	}
	if closeEquity >= m.peakCloseEquity {
		m.peakCloseEquity = closeEquity
		m.peakCloseTime = c.OpenTime
	} else if m.peakCloseEquity > 0 {
		ddPct := (m.peakCloseEquity - closeEquity) / m.peakCloseEquity * 100.0
		if ddPct > m.mtmMaxDDPct {
			m.mtmMaxDDPct = ddPct
		}
		if !c.OpenTime.IsZero() && c.OpenTime.After(m.peakCloseTime) {
			if dur := c.OpenTime.Sub(m.peakCloseTime); dur > m.maxDDDuration {
				m.maxDDDuration = dur
			}
		}
	}

	if closeEquity > m.peakWickEquity {
		m.peakWickEquity = closeEquity
	}
	if m.peakWickEquity > 0 && worstEquityThisBar < m.peakWickEquity {
		wickDD := (m.peakWickEquity - worstEquityThisBar) / m.peakWickEquity * 100.0
		if wickDD > m.wickMaxDDPct {
			m.wickMaxDDPct = wickDD
		}
	}

	// 5. Record close equity point & UTC daily equity snapshot.
	pt := metrics_provider.EquityPoint{Time: c.OpenTime, Value: closeEquity}
	m.rawClosePoints = append(m.rawClosePoints, pt)

	if !c.OpenTime.IsZero() {
		day := c.OpenTime.UTC().Format("2006-01-02")
		if day == m.lastEquityDay && len(m.dailyEquity) > 0 {
			m.dailyEquity[len(m.dailyEquity)-1] = pt
		} else {
			m.dailyEquity = append(m.dailyEquity, pt)
			m.lastEquityDay = day
		}
	}

	m.prevOpenSignal = currentOpen
}

func (m *mtmTracker) observeBenchmark(c exchange.Candle) {
	if m.benchStartPrice == 0 {
		m.benchStartPrice = c.Close
		m.benchPeak = c.Close
	}
	m.benchEndPrice = c.Close
	if c.Close > m.benchPeak {
		m.benchPeak = c.Close
	} else if m.benchPeak > 0 {
		dd := (m.benchPeak - c.Close) / m.benchPeak * 100.0
		if dd > m.benchMaxDDPct {
			m.benchMaxDDPct = dd
		}
	}
	if !c.OpenTime.IsZero() {
		pt := metrics_provider.EquityPoint{Time: c.OpenTime, Value: c.Close}
		day := c.OpenTime.UTC().Format("2006-01-02")
		if day == m.lastBenchDay && len(m.benchDaily) > 0 {
			m.benchDaily[len(m.benchDaily)-1] = pt
		} else {
			m.benchDaily = append(m.benchDaily, pt)
			m.lastBenchDay = day
		}
	}
}

// updateTradeExcursionOnBar updates MAE/MFE (both unleveraged price % and
// leveraged margin ROE %) for a trade that was open entering candle c, and
// returns the worst-case unrealized PnL (in quote currency) reached on c.
func (m *mtmTracker) updateTradeExcursionOnBar(signalID uint, ord entities.Order, c exchange.Candle, closedOnBar bool) float64 {
	entry := float64(ord.EntryPrice)
	if entry <= 0 {
		return 0
	}
	isShort := ord.PositionSide == entities.PositionSideShort
	stop := float64(ord.StopLossPrice)
	tp := float64(ord.TakeProfitPrice)
	liq := float64(ord.LiquidationPrice)

	pWorst := c.Low
	pBest := c.High
	if isShort {
		pWorst = c.High
		pBest = c.Low
	}
	if pWorst <= 0 {
		pWorst = c.Close
	}
	if pBest <= 0 {
		pBest = c.Close
	}

	// Clamp worst price at active stop-loss / liquidation boundaries so wick
	// drawdown respects exchange-side STOP_MARKET & isolated liquidation.
	if !isShort {
		if stop > 0 && pWorst < stop {
			clampedStop := stop * (1 - m.slippagePct/100.0)
			if clampedStop > pWorst {
				pWorst = clampedStop
			}
		}
		if liq > 0 && pWorst < liq {
			pWorst = liq
		}
		if closedOnBar && ord.ExitPrice > 0 && (ord.ExitReason == "stop_loss" || ord.ExitReason == entities.ExitReasonLiquidation) {
			pWorst = float64(ord.ExitPrice)
		}
		if tp > 0 && pBest > tp {
			pBest = tp
		}
	} else {
		if stop > 0 && pWorst > stop {
			clampedStop := stop * (1 + m.slippagePct/100.0)
			if clampedStop < pWorst {
				pWorst = clampedStop
			}
		}
		if liq > 0 && pWorst > liq {
			pWorst = liq
		}
		if closedOnBar && ord.ExitPrice > 0 && (ord.ExitReason == "stop_loss" || ord.ExitReason == entities.ExitReasonLiquidation) {
			pWorst = float64(ord.ExitPrice)
		}
		if tp > 0 && pBest < tp {
			pBest = tp
		}
	}

	var adversePricePct, favorablePricePct float64
	if !isShort {
		if pWorst < entry {
			adversePricePct = (entry - pWorst) / entry * 100.0
		}
		if pBest > entry {
			favorablePricePct = (pBest - entry) / entry * 100.0
		}
	} else {
		if pWorst > entry {
			adversePricePct = (pWorst - entry) / entry * 100.0
		}
		if pBest < entry {
			favorablePricePct = (entry - pBest) / entry * 100.0
		}
	}

	realizedCash := m.startingBalance + m.realizedPnL
	worstUPnL := m.unrealizedPnL(ord, pWorst, realizedCash)
	bestUPnL := m.unrealizedPnL(ord, pBest, realizedCash)

	margin := effectiveMargin(ord)
	var marginMAEPct, marginMFEPct float64
	if margin > 0 {
		if worstUPnL < 0 {
			marginMAEPct = math.Min(100.0, (-worstUPnL/margin)*100.0)
			if ord.MarginType == entities.Cross {
				marginMAEPct = (-worstUPnL / margin) * 100.0
			}
		}
		if bestUPnL > 0 {
			marginMFEPct = (bestUPnL / margin) * 100.0
		}
	}

	ex := m.ensureExcursion(signalID)
	if adversePricePct > ex.maePct {
		ex.maePct = adversePricePct
	}
	if favorablePricePct > ex.mfePct {
		ex.mfePct = favorablePricePct
	}
	if marginMAEPct > ex.marginMAEPct {
		ex.marginMAEPct = marginMAEPct
	}
	if marginMFEPct > ex.marginMFEPct {
		ex.marginMFEPct = marginMFEPct
	}

	return worstUPnL
}

// unrealizedPnL computes directional unrealized PnL net of entry fee and
// accumulated funding, respecting isolated vs cross margin loss bounds.
func (m *mtmTracker) unrealizedPnL(ord entities.Order, price, realizedCash float64) float64 {
	entry := float64(ord.EntryPrice)
	qty := float64(ord.Quantity)
	var pnl float64
	if ord.PositionSide == entities.PositionSideShort {
		pnl = (entry - price) * qty
	} else {
		pnl = (price - entry) * qty
	}
	pnl -= float64(ord.EntryFee) + float64(ord.AccumulatedFunding)

	margin := effectiveMargin(ord)
	if ord.MarginType == entities.Cross {
		// Cross margin can lose up to the entire realized wallet equity.
		if realizedCash > 0 && pnl < -realizedCash {
			return -realizedCash
		}
		return pnl
	}
	// Isolated margin (and spot 1x): max loss on the position is capped at
	// committed InitialMargin.
	if margin > 0 && pnl < -margin {
		return -margin
	}
	return pnl
}

func effectiveMargin(ord entities.Order) float64 {
	if ord.InitialMargin > 0 {
		return float64(ord.InitialMargin)
	}
	if ord.InvestedAmount > 0 {
		return float64(ord.InvestedAmount)
	}
	notional := float64(ord.EntryPrice) * float64(ord.Quantity)
	lev := float64(ord.Leverage)
	if lev < 1 {
		lev = 1
	}
	return notional / lev
}

func (m *mtmTracker) ensureExcursion(signalID uint) *tradeExcursion {
	ex, ok := m.excursions[signalID]
	if !ok {
		ex = &tradeExcursion{}
		m.excursions[signalID] = ex
	}
	return ex
}

func (m *mtmTracker) Excursion(signalID uint) tradeExcursion {
	if ex, ok := m.excursions[signalID]; ok {
		return *ex
	}
	return tradeExcursion{}
}

func (m *mtmTracker) Summary() *metrics_provider.MtMSummary {
	if len(m.rawClosePoints) == 0 {
		return nil
	}
	curve := downsampleEquity(m.rawClosePoints, maxStoredEquityPoints)
	ulcer := computeTrackerUlcer(m.dailyEquity)
	if ulcer == 0 {
		ulcer = computeTrackerUlcer(curve)
	}
	return &metrics_provider.MtMSummary{
		EquityCurve:             curve,
		DailyEquity:             m.dailyEquity,
		MtMMaxDrawdownPct:       m.mtmMaxDDPct,
		WickMaxDrawdownPct:      math.Max(m.wickMaxDDPct, m.mtmMaxDDPct),
		MaxDrawdownDuration:     m.maxDDDuration,
		UlcerIndex:              ulcer,
		BenchmarkDaily:          m.benchDaily,
		BenchmarkStartPrice:     m.benchStartPrice,
		BenchmarkEndPrice:       m.benchEndPrice,
		BenchmarkMaxDrawdownPct: m.benchMaxDDPct,
	}
}

func downsampleEquity(points []metrics_provider.EquityPoint, maxPoints int) []metrics_provider.EquityPoint {
	if len(points) <= maxPoints || maxPoints < 2 {
		out := make([]metrics_provider.EquityPoint, len(points))
		copy(out, points)
		return out
	}
	out := make([]metrics_provider.EquityPoint, 0, maxPoints)
	step := float64(len(points)-1) / float64(maxPoints-1)
	for i := 0; i < maxPoints-1; i++ {
		idx := int(math.Round(float64(i) * step))
		out = append(out, points[idx])
	}
	out = append(out, points[len(points)-1])
	return out
}

func computeTrackerUlcer(curve []metrics_provider.EquityPoint) float64 {
	if len(curve) < 2 {
		return 0
	}
	peak := curve[0].Value
	sqSum := 0.0
	for _, pt := range curve {
		if pt.Value > peak {
			peak = pt.Value
		}
		if peak > 0 {
			dd := (peak - pt.Value) / peak * 100.0
			sqSum += dd * dd
		}
	}
	return math.Sqrt(sqSum / float64(len(curve)))
}
