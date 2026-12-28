package engine

import (
	"context"
	"fmt"
	"time"

	"go-trade-bot/internal/metrics_provider"
)

type TimeRange struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

type WalkForwardConfig struct {
	TotalRange  TimeRange
	TrainWindow time.Duration
	TestWindow  time.Duration
	StepSize    time.Duration
}

type WalkForwardWindow struct {
	Index        int                              `json:"index"`
	TrainRange   TimeRange                        `json:"train_range"`
	TestRange    TimeRange                        `json:"test_range"`
	TrainMetrics metrics_provider.BacktestMetrics `json:"train_metrics"`
	TestMetrics  metrics_provider.BacktestMetrics `json:"test_metrics"`
}

type WalkForwardResult struct {
	Windows           []WalkForwardWindow              `json:"windows"`
	AggregateOOS      metrics_provider.BacktestMetrics `json:"aggregate_oos"`
	AggregateOOSTrade []metrics_provider.TradeLogEntry `json:"-"`
}

// WindowRunner is a function that runs a backtest for a specific range and returns the trade log.
type WindowRunner func(ctx context.Context, from, to time.Time) ([]metrics_provider.TradeLogEntry, error)

// DetailedWindowRunner returns both trades and the bar-by-bar MtM summary for a window.
type DetailedWindowRunner func(ctx context.Context, from, to time.Time) (ReplayResult, error)

func RunWalkForward(
	ctx context.Context,
	cfg WalkForwardConfig,
	runner WindowRunner,
	metricsProvider metrics_provider.MetricsProvider,
	startingBalance float64,
	periodsPerYear float64,
) (WalkForwardResult, error) {
	return RunWalkForwardDetailed(ctx, cfg, func(ctx context.Context, from, to time.Time) (ReplayResult, error) {
		trades, err := runner(ctx, from, to)
		return ReplayResult{Trades: trades}, err
	}, metricsProvider, startingBalance, periodsPerYear)
}

func RunWalkForwardDetailed(
	ctx context.Context,
	cfg WalkForwardConfig,
	runner DetailedWindowRunner,
	metricsProvider metrics_provider.MetricsProvider,
	startingBalance float64,
	periodsPerYear float64,
) (WalkForwardResult, error) {
	minDuration := cfg.TrainWindow + cfg.TestWindow
	totalDuration := cfg.TotalRange.To.Sub(cfg.TotalRange.From)
	if totalDuration < minDuration {
		return WalkForwardResult{}, fmt.Errorf("insufficient total history: total duration %v is less than train+test window %v", totalDuration, minDuration)
	}

	if cfg.StepSize <= 0 {
		cfg.StepSize = cfg.TestWindow
	}

	var windows []WalkForwardWindow
	var allOOSTrades []metrics_provider.TradeLogEntry
	var oosMtMs []*metrics_provider.MtMSummary

	computeWin := func(res ReplayResult) metrics_provider.BacktestMetrics {
		if dp, ok := metricsProvider.(metrics_provider.DetailedMetricsProvider); ok {
			return dp.ComputeDetailed(metrics_provider.DetailedComputeInput{
				Trades:             res.Trades,
				MtM:                res.MtM,
				StartingBalance:    startingBalance,
				PeriodsPerYear:     periodsPerYear,
				NumTrials:          1,
				RiskFreeRateAnnual: metrics_provider.DefaultRiskFreeRateAnnual,
			})
		}
		return metricsProvider.Compute(res.Trades, startingBalance, periodsPerYear)
	}

	start := cfg.TotalRange.From
	index := 0

	for {
		trainEnd := start.Add(cfg.TrainWindow)
		testEnd := trainEnd.Add(cfg.TestWindow)

		if testEnd.After(cfg.TotalRange.To) {
			break
		}

		trainRange := TimeRange{From: start, To: trainEnd}
		testRange := TimeRange{From: trainEnd, To: testEnd}

		// Run Train
		trainRes, err := runner(ctx, trainRange.From, trainRange.To)
		if err != nil {
			return WalkForwardResult{}, fmt.Errorf("failed running train window %d: %w", index, err)
		}
		trainMetrics := computeWin(trainRes)

		// Run Test (Out of sample)
		testRes, err := runner(ctx, testRange.From, testRange.To)
		if err != nil {
			return WalkForwardResult{}, fmt.Errorf("failed running test window %d: %w", index, err)
		}
		testMetrics := computeWin(testRes)

		windows = append(windows, WalkForwardWindow{
			Index:        index,
			TrainRange:   trainRange,
			TestRange:    testRange,
			TrainMetrics: trainMetrics,
			TestMetrics:  testMetrics,
		})

		allOOSTrades = append(allOOSTrades, testRes.Trades...)
		if testRes.MtM != nil {
			oosMtMs = append(oosMtMs, testRes.MtM)
		}

		start = start.Add(cfg.StepSize)
		index++
	}

	if len(windows) == 0 {
		return WalkForwardResult{}, fmt.Errorf("no walk-forward windows generated from the provided range")
	}

	aggMtM := mergeWalkForwardMtM(oosMtMs, startingBalance)
	aggregateOOS := computeWin(ReplayResult{Trades: allOOSTrades, MtM: aggMtM})

	return WalkForwardResult{
		Windows:           windows,
		AggregateOOS:      aggregateOOS,
		AggregateOOSTrade: allOOSTrades,
	}, nil
}

// mergeWalkForwardMtM chains per-window OOS MtM equity series continuously from
// startingBalance so aggregate OOS metrics reflect true compounded MtM DD,
// worst intra-bar wick DD, and benchmark exposure across all test windows.
func mergeWalkForwardMtM(parts []*metrics_provider.MtMSummary, startingBalance float64) *metrics_provider.MtMSummary {
	if len(parts) == 0 {
		return nil
	}
	if startingBalance <= 0 {
		startingBalance = 1000.0
	}
	merged := &metrics_provider.MtMSummary{}
	runningBase := startingBalance
	peak := startingBalance
	var peakTime time.Time

	for _, p := range parts {
		if p == nil {
			continue
		}
		if p.MtMMaxDrawdownPct > merged.MtMMaxDrawdownPct {
			merged.MtMMaxDrawdownPct = p.MtMMaxDrawdownPct
		}
		if p.WickMaxDrawdownPct > merged.WickMaxDrawdownPct {
			merged.WickMaxDrawdownPct = p.WickMaxDrawdownPct
		}
		if p.MaxDrawdownDuration > merged.MaxDrawdownDuration {
			merged.MaxDrawdownDuration = p.MaxDrawdownDuration
		}
		if merged.BenchmarkStartPrice == 0 && p.BenchmarkStartPrice > 0 {
			merged.BenchmarkStartPrice = p.BenchmarkStartPrice
		}
		if p.BenchmarkEndPrice > 0 {
			merged.BenchmarkEndPrice = p.BenchmarkEndPrice
		}
		if p.BenchmarkMaxDrawdownPct > merged.BenchmarkMaxDrawdownPct {
			merged.BenchmarkMaxDrawdownPct = p.BenchmarkMaxDrawdownPct
		}
		merged.BenchmarkDaily = append(merged.BenchmarkDaily, p.BenchmarkDaily...)

		scale := runningBase / startingBalance
		for _, pt := range p.DailyEquity {
			val := pt.Value * scale
			merged.DailyEquity = append(merged.DailyEquity, metrics_provider.EquityPoint{Time: pt.Time, Value: val})
			if peakTime.IsZero() {
				peakTime = pt.Time
			}
			if val >= peak {
				peak = val
				peakTime = pt.Time
			} else if peak > 0 {
				dd := (peak - val) / peak * 100.0
				if dd > merged.MtMMaxDrawdownPct {
					merged.MtMMaxDrawdownPct = dd
				}
				if pt.Time.After(peakTime) {
					if dur := pt.Time.Sub(peakTime); dur > merged.MaxDrawdownDuration {
						merged.MaxDrawdownDuration = dur
					}
				}
			}
		}
		for _, pt := range p.EquityCurve {
			merged.EquityCurve = append(merged.EquityCurve, metrics_provider.EquityPoint{Time: pt.Time, Value: pt.Value * scale})
		}
		if len(p.DailyEquity) > 0 {
			runningBase = p.DailyEquity[len(p.DailyEquity)-1].Value * scale
		} else if len(p.EquityCurve) > 0 {
			runningBase = p.EquityCurve[len(p.EquityCurve)-1].Value * scale
		}
	}
	merged.EquityCurve = downsampleEquity(merged.EquityCurve, maxStoredEquityPoints)
	if merged.WickMaxDrawdownPct < merged.MtMMaxDrawdownPct {
		merged.WickMaxDrawdownPct = merged.MtMMaxDrawdownPct
	}
	return merged
}
