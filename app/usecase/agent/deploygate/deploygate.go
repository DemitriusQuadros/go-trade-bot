// Package deploygate is the hard metric gate an agent's code change must
// pass before it is auto-deployed to a non-live strategy (agents-platform
// Phase B-01 §3). Pure Go, no I/O: the caller (app/usecase/agent's
// GateRunner) supplies metrics read from PERSISTED walk-forward backtest
// runs and thresholds read from entities.DeployGateConfig - never numbers
// supplied by the model.
package deploygate

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
)

// Metrics is the subset of a walk-forward run's aggregate OOS metrics the
// gate evaluates.
type Metrics struct {
	Sharpe            float64
	MaxDrawdownPct    float64
	ProfitFactor      float64
	TotalReturnPct    float64
	Trades            int
	ClosedTrades      int
	OpenAtEndTrades   int
	PSR               float64
	WorstMarginMAEPct float64
	Calmar            float64
}

// Thresholds come only from entities.DeployGateConfig.
type Thresholds struct {
	MinSharpeDelta   float64
	MaxDrawdownRatio float64
	MinProfitFactor  float64
	MinTrades        int
	// Optional Phase 1 institutional thresholds (0 = disabled).
	MinPSR          float64
	MaxMarginMAEPct float64
	MinCalmar       float64
}

// Check is one rule's outcome.
type Check struct {
	Name      string
	Passed    bool
	Candidate float64
	Baseline  float64
	Threshold float64
	Detail    string
}

// GateResult is the gate's verdict. Passed is true only if every check
// passed (and there is at least one check).
type GateResult struct {
	Passed         bool
	Checks         []Check
	BaselineRunID  uint
	CandidateRunID uint
}

// Check names.
const (
	CheckTrades              = "trades"
	CheckSharpe              = "sharpe"
	CheckMaxDrawdown         = "max_drawdown"
	CheckProfitFactor        = "profit_factor"
	CheckPSR                 = "psr"
	CheckMaxMarginMAE        = "max_margin_mae"
	CheckCalmar              = "calmar"
	CheckFiniteMetrics       = "finite_metrics"
	CheckInsufficientHistory = "insufficient_history"
	CheckGateError           = "gate_error"
)

// Evaluate applies every rule; all must pass:
//   - candidate trades >= MinTrades
//   - Sharpe_c >= Sharpe_b + MinSharpeDelta
//   - MaxDD_c <= MaxDD_b * MaxDrawdownRatio; if MaxDD_b == 0, MaxDD_c must be 0
//   - PF_c >= MinProfitFactor (+Inf passes)
//   - any NaN (metric or threshold) fails, with detail
//
// A baseline with 0 trades is treated as Sharpe 0, max drawdown 0.
func Evaluate(candidate, baseline Metrics, t Thresholds) GateResult {
	// Count only real closed trades when OpenAtEndTrades is reported so
	// phantom open_at_end holds cannot satisfy MinTrades.
	candTrades := candidate.Trades
	if candidate.OpenAtEndTrades > 0 {
		candTrades = candidate.ClosedTrades
		if candTrades == 0 && candidate.Trades > candidate.OpenAtEndTrades {
			candTrades = candidate.Trades - candidate.OpenAtEndTrades
		}
	}
	baseTrades := baseline.Trades
	if baseline.OpenAtEndTrades > 0 {
		baseTrades = baseline.ClosedTrades
		if baseTrades == 0 && baseline.Trades > baseline.OpenAtEndTrades {
			baseTrades = baseline.Trades - baseline.OpenAtEndTrades
		}
	}
	if baseTrades == 0 {
		baseline.Sharpe = 0
		baseline.MaxDrawdownPct = 0
	}

	var checks []Check

	tradesDetail := fmt.Sprintf("candidate out-of-sample trades %d, need >= %d", candTrades, t.MinTrades)
	if candidate.OpenAtEndTrades > 0 {
		tradesDetail = fmt.Sprintf("candidate closed out-of-sample trades %d (%d open_at_end excluded), need >= %d", candTrades, candidate.OpenAtEndTrades, t.MinTrades)
	}
	checks = append(checks, Check{
		Name:      CheckTrades,
		Passed:    candTrades >= t.MinTrades,
		Candidate: float64(candTrades),
		Baseline:  float64(baseTrades),
		Threshold: float64(t.MinTrades),
		Detail:    tradesDetail,
	})

	sharpeNeed := baseline.Sharpe + t.MinSharpeDelta
	checks = append(checks, Check{
		Name:      CheckSharpe,
		Passed:    candidate.Sharpe >= sharpeNeed, // false for NaN
		Candidate: candidate.Sharpe,
		Baseline:  baseline.Sharpe,
		Threshold: sharpeNeed,
		Detail:    fmt.Sprintf("candidate Sharpe %.4f, need >= baseline %.4f + delta %.4f", candidate.Sharpe, baseline.Sharpe, t.MinSharpeDelta),
	})

	var ddPass bool
	var ddLimit float64
	var ddDetail string
	if baseline.MaxDrawdownPct == 0 {
		ddLimit = 0
		ddPass = candidate.MaxDrawdownPct == 0
		ddDetail = fmt.Sprintf("baseline max drawdown is 0%%, so the candidate's must be 0%% too (got %.2f%%)", candidate.MaxDrawdownPct)
	} else {
		ddLimit = baseline.MaxDrawdownPct * t.MaxDrawdownRatio
		ddPass = candidate.MaxDrawdownPct <= ddLimit // false for NaN
		ddDetail = fmt.Sprintf("candidate max drawdown %.2f%%, need <= baseline %.2f%% x %.2f = %.2f%%", candidate.MaxDrawdownPct, baseline.MaxDrawdownPct, t.MaxDrawdownRatio, ddLimit)
	}
	checks = append(checks, Check{
		Name:      CheckMaxDrawdown,
		Passed:    ddPass,
		Candidate: candidate.MaxDrawdownPct,
		Baseline:  baseline.MaxDrawdownPct,
		Threshold: ddLimit,
		Detail:    ddDetail,
	})

	pfPass := math.IsInf(candidate.ProfitFactor, 1) || candidate.ProfitFactor >= t.MinProfitFactor
	if math.IsNaN(t.MinProfitFactor) {
		pfPass = false
	}
	checks = append(checks, Check{
		Name:      CheckProfitFactor,
		Passed:    pfPass,
		Candidate: candidate.ProfitFactor,
		Baseline:  baseline.ProfitFactor,
		Threshold: t.MinProfitFactor,
		Detail:    fmt.Sprintf("candidate profit factor %s, need >= %.4f (+Inf passes)", fmtFloat(candidate.ProfitFactor), t.MinProfitFactor),
	})

	if t.MinPSR > 0 {
		checks = append(checks, Check{
			Name:      CheckPSR,
			Passed:    candidate.PSR >= t.MinPSR,
			Candidate: candidate.PSR,
			Baseline:  baseline.PSR,
			Threshold: t.MinPSR,
			Detail:    fmt.Sprintf("candidate Probabilistic Sharpe Ratio %.4f, need >= %.4f", candidate.PSR, t.MinPSR),
		})
	}

	if t.MaxMarginMAEPct > 0 {
		checks = append(checks, Check{
			Name:      CheckMaxMarginMAE,
			Passed:    candidate.WorstMarginMAEPct <= t.MaxMarginMAEPct,
			Candidate: candidate.WorstMarginMAEPct,
			Baseline:  baseline.WorstMarginMAEPct,
			Threshold: t.MaxMarginMAEPct,
			Detail:    fmt.Sprintf("candidate worst leveraged margin MAE %.2f%%, need <= %.2f%%", candidate.WorstMarginMAEPct, t.MaxMarginMAEPct),
		})
	}

	if t.MinCalmar > 0 {
		checks = append(checks, Check{
			Name:      CheckCalmar,
			Passed:    candidate.Calmar >= t.MinCalmar,
			Candidate: candidate.Calmar,
			Baseline:  baseline.Calmar,
			Threshold: t.MinCalmar,
			Detail:    fmt.Sprintf("candidate Calmar ratio %.4f, need >= %.4f", candidate.Calmar, t.MinCalmar),
		})
	}

	if nans := nanFields(candidate, baseline, t); len(nans) > 0 {
		checks = append(checks, Check{
			Name:   CheckFiniteMetrics,
			Passed: false,
			Detail: fmt.Sprintf("NaN in %v - the gate never passes on undefined metrics", nans),
		})
	}

	return result(checks)
}

// InsufficientHistory is the failing result when there is not enough
// candle history to run the gate. It never passes.
func InsufficientHistory(detail string) GateResult {
	return result([]Check{{Name: CheckInsufficientHistory, Passed: false, Detail: detail}})
}

// Errored is the failing result when the gate could not be computed (e.g.
// a backtest error). It never passes.
func Errored(detail string) GateResult {
	return result([]Check{{Name: CheckGateError, Passed: false, Detail: detail}})
}

func result(checks []Check) GateResult {
	passed := len(checks) > 0
	for _, c := range checks {
		passed = passed && c.Passed
	}
	return GateResult{Passed: passed, Checks: checks}
}

func nanFields(c, b Metrics, t Thresholds) []string {
	var out []string
	for name, v := range map[string]float64{
		"candidate.sharpe": c.Sharpe, "candidate.max_drawdown_pct": c.MaxDrawdownPct, "candidate.profit_factor": c.ProfitFactor,
		"baseline.sharpe": b.Sharpe, "baseline.max_drawdown_pct": b.MaxDrawdownPct,
		"thresholds.min_sharpe_delta": t.MinSharpeDelta, "thresholds.max_drawdown_ratio": t.MaxDrawdownRatio,
		"thresholds.min_profit_factor": t.MinProfitFactor,
	} {
		if math.IsNaN(v) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func fmtFloat(v float64) string {
	switch {
	case math.IsInf(v, 1):
		return "+Inf"
	case math.IsInf(v, -1):
		return "-Inf"
	case math.IsNaN(v):
		return "NaN"
	}
	return fmt.Sprintf("%.4f", v)
}

// JSONFloat marshals non-finite values as the strings "+Inf", "-Inf" and
// "NaN" (JSON has no representation for them).
type JSONFloat float64

// MarshalJSON implements json.Marshaler.
func (f JSONFloat) MarshalJSON() ([]byte, error) {
	v := float64(f)
	if math.IsInf(v, 0) || math.IsNaN(v) {
		return json.Marshal(fmtFloat(v))
	}
	return json.Marshal(v)
}

// MarshalJSON renders the snake_case evidence shape:
// {"name","passed","candidate","baseline","threshold","detail"}.
func (c Check) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Name      string    `json:"name"`
		Passed    bool      `json:"passed"`
		Candidate JSONFloat `json:"candidate"`
		Baseline  JSONFloat `json:"baseline"`
		Threshold JSONFloat `json:"threshold"`
		Detail    string    `json:"detail"`
	}{c.Name, c.Passed, JSONFloat(c.Candidate), JSONFloat(c.Baseline), JSONFloat(c.Threshold), c.Detail})
}

// MarshalJSON renders {"passed","checks","baseline_run_id","candidate_run_id"}.
func (g GateResult) MarshalJSON() ([]byte, error) {
	checks := g.Checks
	if checks == nil {
		checks = []Check{}
	}
	return json.Marshal(struct {
		Passed         bool    `json:"passed"`
		Checks         []Check `json:"checks"`
		BaselineRunID  uint    `json:"baseline_run_id"`
		CandidateRunID uint    `json:"candidate_run_id"`
	}{g.Passed, checks, g.BaselineRunID, g.CandidateRunID})
}
