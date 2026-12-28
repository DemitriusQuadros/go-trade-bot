package backtest

import (
	"encoding/json"
	"math"
	"time"

	"go-trade-bot/app/engine"
	"go-trade-bot/app/entities"
	usecase "go-trade-bot/app/usecase/backtest"
	"go-trade-bot/internal/metrics_provider"
)

type RunRequestDTO struct {
	StrategyID     uint              `json:"strategy_id"`
	Symbol         string            `json:"symbol"`
	Timeframe      string            `json:"timeframe"`
	StartDate      time.Time         `json:"start_date"`
	EndDate        time.Time         `json:"end_date"`
	InitialCapital float64           `json:"initial_capital"`
	FillPolicy     engine.FillPolicy `json:"fill_policy"`
	// Async queues the run for cmd/worker and returns 202 with the queued
	// run immediately; poll GET /backtest/{id} for status. Use it for long
	// windows.
	Async bool `json:"async"`
}

func (dto RunRequestDTO) ToUseCase() usecase.RunRequest {
	return usecase.RunRequest{
		StrategyID:     dto.StrategyID,
		Symbol:         dto.Symbol,
		Timeframe:      dto.Timeframe,
		StartDate:      dto.StartDate,
		EndDate:        dto.EndDate,
		InitialCapital: dto.InitialCapital,
		FillPolicy:     dto.FillPolicy,
	}
}

type WalkForwardRequestDTO struct {
	StrategyID     uint              `json:"strategy_id"`
	Symbol         string            `json:"symbol"`
	Timeframe      string            `json:"timeframe"`
	StartDate      time.Time         `json:"start_date"`
	EndDate        time.Time         `json:"end_date"`
	InitialCapital float64           `json:"initial_capital"`
	TrainMonths    int               `json:"train_months"`
	TestMonths     int               `json:"test_months"`
	StepMonths     int               `json:"step_months"`
	FillPolicy     engine.FillPolicy `json:"fill_policy"`
	// Async: see RunRequestDTO.Async. Walk-forward is the heaviest backtest.
	Async bool `json:"async"`
}

func (dto WalkForwardRequestDTO) ToUseCase() usecase.WalkForwardRequest {
	return usecase.WalkForwardRequest{
		StrategyID:     dto.StrategyID,
		Symbol:         dto.Symbol,
		Timeframe:      dto.Timeframe,
		StartDate:      dto.StartDate,
		EndDate:        dto.EndDate,
		InitialCapital: dto.InitialCapital,
		TrainMonths:    dto.TrainMonths,
		TestMonths:     dto.TestMonths,
		StepMonths:     dto.StepMonths,
		FillPolicy:     dto.FillPolicy,
	}
}

type BacktestRunResponse struct {
	ID             uint                           `json:"id"`
	StrategyID     uint                           `json:"strategy_id"`
	StrategyName   string                         `json:"strategy_name"`
	Symbol         string                         `json:"symbol"`
	StartDate      time.Time                      `json:"start_date"`
	EndDate        time.Time                      `json:"end_date"`
	IsWalkForward  bool                           `json:"is_walk_forward"`
	Sharpe         float64                        `json:"sharpe"`
	MaxDrawdownPct float64                        `json:"max_drawdown_pct"`
	WinRatePct     float64                        `json:"win_rate_pct"`
	ProfitFactor   any                            `json:"profit_factor"`
	TotalTrades    int                            `json:"total_trades"`
	TotalReturnPct float64                        `json:"total_return_pct"`
	Passed         bool                           `json:"passed"`
	HTMLReportPath string                         `json:"html_report_path"`
	EquityCurve    []metrics_provider.EquityPoint `json:"equity_curve"`
	TradeLog       any                            `json:"trade_log,omitempty"`
	// ExecutionTrace is the per-cycle script execution trace (backend-07),
	// included only under the same opt-in flag as TradeLog and only when the
	// run actually persisted one (script strategies).
	ExecutionTrace any `json:"execution_trace,omitempty"`
	// Status is queued|running|done|failed (B-02); rows from before async
	// runs existed read as done. ErrorMessage is set only when failed.
	Status           string     `json:"status"`
	ErrorMessage     string     `json:"error_message,omitempty"`
	Timeframe        string     `json:"timeframe,omitempty"`
	MarketType       string     `json:"market_type,omitempty"`
	Leverage         int        `json:"leverage,omitempty"`
	MarginType       string     `json:"margin_type,omitempty"`
	TotalFeesPaid    float64    `json:"total_fees_paid"`
	TotalFundingPaid float64    `json:"total_funding_paid"`
	Liquidations     int        `json:"liquidations"`
	// Phase 1 Institutional Risk, Overfitting & Forensics (populated from MetricsJSON)
	InstitutionalMetrics *InstitutionalMetricsDTO `json:"institutional_metrics,omitempty"`
	StartedAt            *time.Time               `json:"started_at,omitempty"`
	FinishedAt           *time.Time               `json:"finished_at,omitempty"`
	CreatedAt            time.Time                `json:"created_at"`
}

// InstitutionalMetricsDTO carries Phase 1 leverage-aware MtM, risk-adjusted,
// overfitting, benchmark, and attribution metrics alongside BacktestRunResponse.
type InstitutionalMetricsDTO struct {
	ClosedMaxDrawdownPct    float64                              `json:"closed_max_drawdown_pct"`
	MtMMaxDrawdownPct       float64                              `json:"mtm_max_drawdown_pct"`
	WickMaxDrawdownPct      float64                              `json:"wick_max_drawdown_pct"`
	WorstMarginMAEPct       float64                              `json:"worst_margin_mae_pct"`
	MaxDrawdownDurationHrs  float64                              `json:"max_drawdown_duration_hours"`
	UlcerIndex              float64                              `json:"ulcer_index"`
	CalendarSharpe          float64                              `json:"calendar_sharpe"`
	SortinoRatio            float64                              `json:"sortino_ratio"`
	CalmarRatio             float64                              `json:"calmar_ratio"`
	OmegaRatio              float64                              `json:"omega_ratio"`
	RecoveryFactor          float64                              `json:"recovery_factor"`
	Skewness                float64                              `json:"skewness"`
	Kurtosis                float64                              `json:"kurtosis"`
	TailRatio               float64                              `json:"tail_ratio"`
	VaR95Pct                float64                              `json:"var_95_pct"`
	CVaR95Pct               float64                              `json:"cvar_95_pct"`
	PSR                     float64                              `json:"psr"`
	DSR                     float64                              `json:"dsr"`
	NumTrials               int                                  `json:"num_trials"`
	ClosedTradesCount       int                                  `json:"closed_trades_count"`
	OpenAtEndCount          int                                  `json:"open_at_end_count"`
	GrossReturnPct          float64                              `json:"gross_return_pct"`
	GrossWinRatePct         float64                              `json:"gross_win_rate_pct"`
	GrossExpectancyUSD      float64                              `json:"gross_expectancy_usd"`
	NetExpectancyUSD        float64                              `json:"net_expectancy_usd"`
	CostToEdgeRatio         float64                              `json:"cost_to_edge_ratio"`
	BenchmarkReturnPct      float64                              `json:"benchmark_return_pct"`
	BenchmarkMaxDrawdownPct float64                              `json:"benchmark_max_drawdown_pct"`
	ExcessReturnPct         float64                              `json:"excess_return_pct"`
	Beta                    float64                              `json:"beta"`
	AlphaAnnualizedPct      float64                              `json:"alpha_annualized_pct"`
	InformationRatio        float64                              `json:"information_ratio"`
	ExitBreakdown           []metrics_provider.AttributionBucket `json:"exit_breakdown,omitempty"`
	SessionBreakdown        []metrics_provider.AttributionBucket `json:"session_breakdown,omitempty"`
	MAEMFE                  metrics_provider.MAEMFEStats         `json:"mae_mfe"`
}

func ToRunResponse(run entities.BacktestRun, includeTradeLog bool) BacktestRunResponse {
	var pf any = run.ProfitFactor
	if math.IsInf(run.ProfitFactor, 1) || run.ProfitFactor == math.MaxFloat64 || run.ProfitFactor >= 1e15 {
		pf = "Infinity"
	}

	res := BacktestRunResponse{
		ID:               run.ID,
		StrategyID:       run.StrategyID,
		StrategyName:     run.Strategy.Name,
		Symbol:           run.Symbol,
		StartDate:        run.StartDate,
		EndDate:          run.EndDate,
		IsWalkForward:    run.IsWalkForward,
		Sharpe:           run.Sharpe,
		MaxDrawdownPct:   run.MaxDrawdownPct,
		WinRatePct:       run.WinRatePct,
		ProfitFactor:     pf,
		TotalTrades:      run.TotalTrades,
		TotalReturnPct:   run.TotalReturnPct,
		Passed:           run.Passed,
		HTMLReportPath:   run.HTMLReportPath,
		EquityCurve:      []metrics_provider.EquityPoint{},
		Status:           string(run.Status),
		ErrorMessage:     run.ErrorMessage,
		Timeframe:        run.Timeframe,
		MarketType:       run.MarketType,
		Leverage:         run.Leverage,
		MarginType:       run.MarginType,
		TotalFeesPaid:    run.TotalFeesPaid,
		TotalFundingPaid: run.TotalFundingPaid,
		Liquidations:     run.Liquidations,
		StartedAt:        run.StartedAt,
		FinishedAt:       run.FinishedAt,
		CreatedAt:        run.CreatedAt,
	}
	if res.Status == "" {
		res.Status = string(entities.BacktestDone)
	}

	if len(run.MetricsJSON) > 0 {
		var m metrics_provider.BacktestMetrics
		if err := json.Unmarshal(run.MetricsJSON, &m); err == nil {
			if m.EquityCurve != nil {
				res.EquityCurve = m.EquityCurve
			}
			res.InstitutionalMetrics = &InstitutionalMetricsDTO{
				ClosedMaxDrawdownPct:    m.ClosedMaxDrawdownPct,
				MtMMaxDrawdownPct:       m.MtMMaxDrawdownPct,
				WickMaxDrawdownPct:      m.WickMaxDrawdownPct,
				WorstMarginMAEPct:       m.WorstMarginMAEPct,
				MaxDrawdownDurationHrs:  m.MaxDrawdownDuration.Hours(),
				UlcerIndex:              m.UlcerIndex,
				CalendarSharpe:          m.CalendarSharpe,
				SortinoRatio:            m.SortinoRatio,
				CalmarRatio:             m.CalmarRatio,
				OmegaRatio:              m.OmegaRatio,
				RecoveryFactor:          m.RecoveryFactor,
				Skewness:                m.Skewness,
				Kurtosis:                m.Kurtosis,
				TailRatio:               m.TailRatio,
				VaR95Pct:                m.VaR95Pct,
				CVaR95Pct:               m.CVaR95Pct,
				PSR:                     m.PSR,
				DSR:                     m.DSR,
				NumTrials:               m.NumTrials,
				ClosedTradesCount:       m.ClosedTradesCount,
				OpenAtEndCount:          m.OpenAtEndCount,
				GrossReturnPct:          m.GrossReturnPct,
				GrossWinRatePct:         m.GrossWinRatePct,
				GrossExpectancyUSD:      m.GrossExpectancyUSD,
				NetExpectancyUSD:        m.NetExpectancyUSD,
				CostToEdgeRatio:         m.CostToEdgeRatio,
				BenchmarkReturnPct:      m.BenchmarkReturnPct,
				BenchmarkMaxDrawdownPct: m.BenchmarkMaxDrawdownPct,
				ExcessReturnPct:         m.ExcessReturnPct,
				Beta:                    m.Beta,
				AlphaAnnualizedPct:      m.AlphaAnnualizedPct,
				InformationRatio:        m.InformationRatio,
				ExitBreakdown:           m.ExitBreakdown,
				SessionBreakdown:        m.SessionBreakdown,
				MAEMFE:                  m.MAEMFE,
			}
		}
	}

	if includeTradeLog && len(run.TradeLogJSON) > 0 {
		var parsed any
		if err := json.Unmarshal(run.TradeLogJSON, &parsed); err == nil {
			res.TradeLog = parsed
		}
	}

	if includeTradeLog && len(run.ExecutionTraceJSON) > 0 {
		var parsedTrace any
		if err := json.Unmarshal(run.ExecutionTraceJSON, &parsedTrace); err == nil {
			res.ExecutionTrace = parsedTrace
		}
	}

	return res
}
