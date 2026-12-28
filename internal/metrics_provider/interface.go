package metrics_provider

import "time"

// TradeLogEntry records the execution details of a single trade.
type TradeLogEntry struct {
	Symbol           string    `json:"symbol"`
	EntryTime        time.Time `json:"entry_time"`
	EntryPrice       float64   `json:"entry_price"`
	ExitTime         time.Time `json:"exit_time"`
	ExitPrice        float64   `json:"exit_price"`
	Quantity         float64   `json:"quantity"`
	Profit           float64   `json:"profit"` // net of fees and funding
	ExitReason       string    `json:"exit_reason"`
	Side             string    `json:"side,omitempty"`
	Leverage         float64   `json:"leverage,omitempty"`
	MarginType       string    `json:"margin_type,omitempty"`
	InitialMargin    float64   `json:"initial_margin,omitempty"`
	LiquidationPrice float64   `json:"liquidation_price,omitempty"`
	EntryFee         float64   `json:"entry_fee,omitempty"`
	ExitFee          float64   `json:"exit_fee,omitempty"`
	FundingPaid      float64   `json:"funding_paid,omitempty"`
	GrossProfit      float64   `json:"gross_profit,omitempty"`
	// Intra-trade excursion metrics (Phase 1 institutional analytics).
	// MAEPct / MFEPct are unleveraged adverse/favorable price moves (in %, >= 0).
	// MarginMAEPct / MarginMFEPct are leveraged ROE excursions (% of InitialMargin, >= 0).
	MAEPct       float64 `json:"mae_pct,omitempty"`
	MFEPct       float64 `json:"mfe_pct,omitempty"`
	MarginMAEPct float64 `json:"margin_mae_pct,omitempty"`
	MarginMFEPct float64 `json:"margin_mfe_pct,omitempty"`
}

// EquityPoint captures portfolio value at a point in time.
type EquityPoint struct {
	Time  time.Time `json:"time"`
	Value float64   `json:"value"`
}

// AttributionBucket aggregates trade outcomes for a category (exit reason, UTC session, etc.).
type AttributionBucket struct {
	Key        string  `json:"key"`
	Trades     int     `json:"trades"`
	WinRatePct float64 `json:"win_rate_pct"`
	AvgPnL     float64 `json:"avg_pnl"`
	NetPnL     float64 `json:"net_pnl"`
}

// MAEMFEStats summarizes intra-trade excursion across a trade log.
type MAEMFEStats struct {
	AvgMAEPct                  float64 `json:"avg_mae_pct"`
	P95MAEPct                  float64 `json:"p95_mae_pct"`
	AvgMFEPct                  float64 `json:"avg_mfe_pct"`
	P95MFEPct                  float64 `json:"p95_mfe_pct"`
	AvgMarginMAEPct            float64 `json:"avg_margin_mae_pct"`
	WorstMarginMAEPct          float64 `json:"worst_margin_mae_pct"`
	ProfitCaptureEfficiencyPct float64 `json:"profit_capture_efficiency_pct"`
}

// MtMSummary carries bar-by-bar Mark-to-Market equity and benchmark series
// recorded during candle replay (app/engine/mtm_tracker.go).
type MtMSummary struct {
	// EquityCurve is the downsampled close-equity series suitable for charting/persistence.
	EquityCurve []EquityPoint `json:"equity_curve,omitempty"`
	// DailyEquity holds end-of-UTC-day close equity for calendar risk metrics.
	DailyEquity []EquityPoint `json:"daily_equity,omitempty"`
	// Exact full-resolution drawdowns across every replayed candle.
	MtMMaxDrawdownPct   float64       `json:"mtm_max_drawdown_pct"`
	WickMaxDrawdownPct  float64       `json:"wick_max_drawdown_pct"`
	MaxDrawdownDuration time.Duration `json:"max_drawdown_duration"`
	UlcerIndex          float64       `json:"ulcer_index"`
	// Benchmark (Buy & Hold underlying asset over the exact replay window).
	BenchmarkDaily          []EquityPoint `json:"benchmark_daily,omitempty"`
	BenchmarkStartPrice     float64       `json:"benchmark_start_price,omitempty"`
	BenchmarkEndPrice       float64       `json:"benchmark_end_price,omitempty"`
	BenchmarkMaxDrawdownPct float64       `json:"benchmark_max_drawdown_pct,omitempty"`
}

// DetailedComputeInput feeds ComputeDetailed with full replay telemetry.
type DetailedComputeInput struct {
	Trades             []TradeLogEntry
	MtM                *MtMSummary
	StartingBalance    float64
	PeriodsPerYear     float64
	NumTrials          int     // >= 1; set to optimizer grid size for DSR penalty
	RiskFreeRateAnnual float64 // e.g. 0.045 (4.5%); <= 0 means 0%
}

// BacktestMetrics summarizes the performance of a backtest run.
type BacktestMetrics struct {
	SharpeRatio      float64       `json:"sharpe_ratio"`
	MaxDrawdownPct   float64       `json:"max_drawdown_pct"`
	WinRatePct       float64       `json:"win_rate_pct"`
	ProfitFactor     float64       `json:"profit_factor"` // +Inf if zero losing trades
	TotalTrades      int           `json:"total_trades"`
	AvgTradeDuration time.Duration `json:"avg_trade_duration"`
	TotalReturnPct   float64       `json:"total_return_pct"`
	EquityCurve      []EquityPoint `json:"equity_curve"`
	TotalFeesPaid    float64       `json:"total_fees_paid,omitempty"`
	TotalFundingPaid float64       `json:"total_funding_paid,omitempty"`
	Liquidations     int           `json:"liquidations,omitempty"`

	// --- Phase 1 Institutional Risk, Overfitting & Forensics ---
	ClosedMaxDrawdownPct float64       `json:"closed_max_drawdown_pct,omitempty"`
	MtMMaxDrawdownPct    float64       `json:"mtm_max_drawdown_pct,omitempty"`
	WickMaxDrawdownPct   float64       `json:"wick_max_drawdown_pct,omitempty"`
	WorstMarginMAEPct    float64       `json:"worst_margin_mae_pct,omitempty"`
	MaxDrawdownDuration  time.Duration `json:"max_drawdown_duration,omitempty"`
	UlcerIndex           float64       `json:"ulcer_index,omitempty"`

	CalendarSharpe float64 `json:"calendar_sharpe,omitempty"`
	SortinoRatio   float64 `json:"sortino_ratio,omitempty"`
	CalmarRatio    float64 `json:"calmar_ratio,omitempty"`
	OmegaRatio     float64 `json:"omega_ratio,omitempty"`
	RecoveryFactor float64 `json:"recovery_factor,omitempty"`
	Skewness       float64 `json:"skewness,omitempty"`
	Kurtosis       float64 `json:"kurtosis,omitempty"` // excess kurtosis (0 = normal)
	TailRatio      float64 `json:"tail_ratio,omitempty"`
	VaR95Pct       float64 `json:"var_95_pct,omitempty"`
	CVaR95Pct      float64 `json:"cvar_95_pct,omitempty"`
	PSR            float64 `json:"psr,omitempty"`
	DSR            float64 `json:"dsr,omitempty"`
	NumTrials      int     `json:"num_trials,omitempty"`

	ClosedTradesCount  int     `json:"closed_trades_count,omitempty"`
	OpenAtEndCount     int     `json:"open_at_end_count,omitempty"`
	GrossReturnPct     float64 `json:"gross_return_pct,omitempty"`
	GrossWinRatePct    float64 `json:"gross_win_rate_pct,omitempty"`
	GrossExpectancyUSD float64 `json:"gross_expectancy_usd,omitempty"`
	NetExpectancyUSD   float64 `json:"net_expectancy_usd,omitempty"`
	CostToEdgeRatio    float64 `json:"cost_to_edge_ratio,omitempty"`

	BenchmarkReturnPct      float64 `json:"benchmark_return_pct,omitempty"`
	BenchmarkMaxDrawdownPct float64 `json:"benchmark_max_drawdown_pct,omitempty"`
	ExcessReturnPct         float64 `json:"excess_return_pct,omitempty"`
	Beta                    float64 `json:"beta,omitempty"`
	AlphaAnnualizedPct      float64 `json:"alpha_annualized_pct,omitempty"`
	InformationRatio        float64 `json:"information_ratio,omitempty"`

	ExitBreakdown    []AttributionBucket `json:"exit_breakdown,omitempty"`
	SessionBreakdown []AttributionBucket `json:"session_breakdown,omitempty"`
	MAEMFE           MAEMFEStats         `json:"mae_mfe,omitempty"`
}

// MetricsProvider defines the interface for calculating trading performance metrics.
//
// SharpeRatio is computed from per-trade returns and annualized by the
// observed number of trades per year (trade span floored at 30 days).
// periodsPerYear is only a fallback for trade logs without timestamps.
type MetricsProvider interface {
	Compute(trades []TradeLogEntry, startingBalance float64, periodsPerYear float64) BacktestMetrics
}

// DetailedMetricsProvider is an optional capability interface implemented by
// CinarMetricsAdapter that incorporates bar-by-bar Mark-to-Market equity,
// benchmark Buy-and-Hold series, risk-free rate, and multiple-testing trials.
type DetailedMetricsProvider interface {
	MetricsProvider
	ComputeDetailed(in DetailedComputeInput) BacktestMetrics
}
