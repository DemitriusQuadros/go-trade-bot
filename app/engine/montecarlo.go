package engine

import (
	"math"
	"math/rand"
	"sort"
	"time"

	"go-trade-bot/internal/metrics_provider"
)

// MonteCarloConfig configures RunMonteCarlo.
type MonteCarloConfig struct {
	Iterations int   // e.g. 1000
	Seed       int64 // 0 => time-seeded (non-reproducible); explicit non-zero => reproducible for tests
}

type DistributionStats struct {
	Mean, Median, Min, Max, P5, P95 float64
}

type MonteCarloResult struct {
	Iterations              int                              `json:"iterations"`
	OriginalMetrics         metrics_provider.BacktestMetrics `json:"original_metrics"`
	SharpeDistribution      DistributionStats                `json:"sharpe_distribution"`
	MaxDrawdownDistribution DistributionStats                `json:"max_drawdown_distribution"`
	TotalReturnDistribution DistributionStats                `json:"total_return_distribution"`
	// Phase 1 Institutional Stress & Risk of Ruin (additive)
	BootstrapReturnDistribution   DistributionStats `json:"bootstrap_return_distribution"`
	BootstrapDrawdownDistribution DistributionStats `json:"bootstrap_drawdown_distribution"`
	RiskOfRuin20Pct               float64           `json:"risk_of_ruin_20_pct"`
	RiskOfRuin30Pct               float64           `json:"risk_of_ruin_30_pct"`
	RiskOfRuin50Pct               float64           `json:"risk_of_ruin_50_pct"`
	CostStress2xReturnPct         float64           `json:"cost_stress_2x_return_pct"`
	CostStress2xProfitFactor      float64           `json:"cost_stress_2x_profit_factor"`
}

// RunMonteCarlo shuffles `trades` cfg.Iterations times (Fisher-Yates, via
// math/rand's Shuffle - one shuffle per iteration, the SAME set of trades
// reordered, never resampled with replacement, since this is a
// reordering-robustness test, not a bootstrap), recomputes BacktestMetrics
// per shuffle via provider.Compute, and returns the resulting distribution
// across all three headline figures.
func RunMonteCarlo(
	trades []metrics_provider.TradeLogEntry,
	startingBalance float64,
	periodsPerYear float64,
	provider metrics_provider.MetricsProvider,
	cfg MonteCarloConfig,
) MonteCarloResult {
	if cfg.Iterations <= 0 {
		cfg.Iterations = 1000
	}

	seed := cfg.Seed
	if seed == 0 {
		seed = time.Now().UnixNano()
	}
	rng := rand.New(rand.NewSource(seed))

	original := provider.Compute(trades, startingBalance, periodsPerYear)

	sharpes := make([]float64, cfg.Iterations)
	drawdowns := make([]float64, cfg.Iterations)
	returns := make([]float64, cfg.Iterations)
	bootReturns := make([]float64, cfg.Iterations)
	bootDrawdowns := make([]float64, cfg.Iterations)
	ruin20, ruin30, ruin50 := 0, 0, 0

	shuffled := make([]metrics_provider.TradeLogEntry, len(trades))
	boot := make([]metrics_provider.TradeLogEntry, len(trades))
	nTrades := len(trades)
	for i := 0; i < cfg.Iterations; i++ {
		copy(shuffled, trades)
		rng.Shuffle(nTrades, func(a, b int) {
			shuffled[a], shuffled[b] = shuffled[b], shuffled[a]
		})

		m := provider.Compute(shuffled, startingBalance, periodsPerYear)
		sharpes[i] = m.SharpeRatio
		drawdowns[i] = m.MaxDrawdownPct
		returns[i] = m.TotalReturnPct

		// Resampling with replacement (bootstrap) captures losing-streak
		// clustering and yields Risk-of-Ruin probabilities.
		if nTrades > 0 {
			for j := 0; j < nTrades; j++ {
				boot[j] = trades[rng.Intn(nTrades)]
			}
			bm := provider.Compute(boot, startingBalance, periodsPerYear)
			bootReturns[i] = bm.TotalReturnPct
			bootDrawdowns[i] = bm.MaxDrawdownPct
			if bm.MaxDrawdownPct >= 20.0 {
				ruin20++
			}
			if bm.MaxDrawdownPct >= 30.0 {
				ruin30++
			}
			if bm.MaxDrawdownPct >= 50.0 {
				ruin50++
			}
		}
	}

	stressRet, stressPF := computeCostStress2x(trades, startingBalance, periodsPerYear, provider)
	iters := float64(cfg.Iterations)

	return MonteCarloResult{
		Iterations:                    cfg.Iterations,
		OriginalMetrics:               original,
		SharpeDistribution:            distributionOf(sharpes),
		MaxDrawdownDistribution:       distributionOf(drawdowns),
		TotalReturnDistribution:       distributionOf(returns),
		BootstrapReturnDistribution:   distributionOf(bootReturns),
		BootstrapDrawdownDistribution: distributionOf(bootDrawdowns),
		RiskOfRuin20Pct:               float64(ruin20) / iters * 100.0,
		RiskOfRuin30Pct:               float64(ruin30) / iters * 100.0,
		RiskOfRuin50Pct:               float64(ruin50) / iters * 100.0,
		CostStress2xReturnPct:         stressRet,
		CostStress2xProfitFactor:      stressPF,
	}
}

// computeCostStress2x replays the trade log with an extra 1x explicit fees
// (or 0.15% round-trip notional friction when fees weren't recorded) to test
// whether the edge survives 2x execution costs.
func computeCostStress2x(
	trades []metrics_provider.TradeLogEntry,
	startingBalance, periodsPerYear float64,
	provider metrics_provider.MetricsProvider,
) (returnPct, profitFactor float64) {
	if len(trades) == 0 {
		return 0, 0
	}
	stressed := make([]metrics_provider.TradeLogEntry, len(trades))
	for i, t := range trades {
		cp := t
		extraCost := t.EntryFee + t.ExitFee
		if extraCost <= 0 && t.EntryPrice > 0 && t.Quantity > 0 {
			// Fallback: 0.15% round-trip fee+slippage estimate for legacy rows.
			extraCost = t.EntryPrice * t.Quantity * 0.0015
		}
		cp.Profit -= extraCost
		stressed[i] = cp
	}
	m := provider.Compute(stressed, startingBalance, periodsPerYear)
	pf := m.ProfitFactor
	if math.IsInf(pf, 1) || pf > 99.99 {
		pf = 99.99
	}
	if math.IsNaN(pf) {
		pf = 0
	}
	return m.TotalReturnPct, pf
}

func distributionOf(values []float64) DistributionStats {
	if len(values) == 0 {
		return DistributionStats{}
	}

	sorted := make([]float64, len(values))
	copy(sorted, values)
	sort.Float64s(sorted)

	sum := 0.0
	for _, v := range sorted {
		sum += v
	}
	mean := sum / float64(len(sorted))

	return DistributionStats{
		Mean:   mean,
		Median: percentile(sorted, 50),
		Min:    sorted[0],
		Max:    sorted[len(sorted)-1],
		P5:     percentile(sorted, 5),
		P95:    percentile(sorted, 95),
	}
}

// percentile performs linear interpolation between closest ranks - `sorted`
// must already be ascending.
func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 1 {
		return sorted[0]
	}

	idx := p / 100 * float64(len(sorted)-1)
	lower := int(math.Floor(idx))
	upper := int(math.Ceil(idx))
	if lower == upper {
		return sorted[lower]
	}

	frac := idx - float64(lower)
	return sorted[lower] + (sorted[upper]-sorted[lower])*frac
}
