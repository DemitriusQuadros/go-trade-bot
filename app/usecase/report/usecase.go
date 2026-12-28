// Package report implements cross-strategy, cross-mode institutional portfolio
// and execution forensics (PerformanceByMode, Leaderboard, FeeSummary / TCA,
// Strategy Correlation Matrix, and AgentCostSummary) directly over live, paper,
// and dryrun Signal/Order/AgentUsage rows. Read-only across REST, AI agents,
// and MCP.
package report

import (
	"context"
	"math"
	"sort"
	"strings"
	"time"

	"go-trade-bot/app/entities"
	"go-trade-bot/internal/metrics_provider"
)

// SignalReader is the narrow read-only slice of app/repository/signal needed
// for cross-strategy portfolio analytics.
type SignalReader interface {
	ListClosedFiltered(ctx context.Context, mode string, strategyID uint, symbol string, from, to time.Time) ([]entities.Signal, error)
}

// AgentUsageReader is the narrow read-only slice of app/repository/agentplatform
// needed for agent cost rollups. Optional (may be nil in tests).
type AgentUsageReader interface {
	ListAgents(ctx context.Context) ([]entities.Agent, error)
	ListUsage(ctx context.Context, agentID uint, from, to time.Time) ([]entities.AgentUsage, error)
}

// Filter scopes every report query over [From, To). Zero From/To defaults to
// the trailing 30 days ending at Now.
type Filter struct {
	From            time.Time
	To              time.Time
	Mode            string // optional: "dryrun" | "paper" | "live"
	StrategyID      uint   // optional
	Symbol          string // optional
	StartingCapital float64
}

type ModePerformance struct {
	Mode               string                               `json:"mode"`
	Trades             int                                  `json:"trades"`
	NetPnL             float64                              `json:"net_pnl"`
	GrossPnL           float64                              `json:"gross_pnl"`
	TotalFees          float64                              `json:"total_fees"`
	TotalFunding       float64                              `json:"total_funding"`
	AvgSlippageBps     float64                              `json:"avg_slippage_bps"`
	WinRatePct         float64                              `json:"win_rate_pct"`
	GrossWinRatePct    float64                              `json:"gross_win_rate_pct"`
	ProfitFactor       float64                              `json:"profit_factor"`
	Sharpe             float64                              `json:"sharpe"`
	CalendarSharpe     float64                              `json:"calendar_sharpe"`
	Sortino            float64                              `json:"sortino"`
	Calmar             float64                              `json:"calmar"`
	MaxDrawdownPct     float64                              `json:"max_drawdown_pct"`
	CVaR95Pct          float64                              `json:"cvar_95_pct"`
	PSR                float64                              `json:"psr"`
	NetExpectancyUSD   float64                              `json:"net_expectancy_usd"`
	GrossExpectancyUSD float64                              `json:"gross_expectancy_usd"`
	CostToEdgeRatio    float64                              `json:"cost_to_edge_ratio"`
	WorstMarginMAEPct  float64                              `json:"worst_margin_mae_pct"`
	MAEMFE             metrics_provider.MAEMFEStats         `json:"mae_mfe"`
	ExitBreakdown      []metrics_provider.AttributionBucket `json:"exit_breakdown,omitempty"`
	SessionBreakdown   []metrics_provider.AttributionBucket `json:"session_breakdown,omitempty"`
}

type PerformanceByModeReport struct {
	From    time.Time         `json:"from"`
	To      time.Time         `json:"to"`
	Overall ModePerformance   `json:"overall"`
	ByMode  []ModePerformance `json:"by_mode"`
}

type LeaderboardEntry struct {
	StrategyID        uint    `json:"strategy_id"`
	StrategyName      string  `json:"strategy_name"`
	Mode              string  `json:"mode"`
	Trades            int     `json:"trades"`
	NetPnL            float64 `json:"net_pnl"`
	GrossPnL          float64 `json:"gross_pnl"`
	TotalFees         float64 `json:"total_fees"`
	TotalFunding      float64 `json:"total_funding"`
	AvgSlippageBps    float64 `json:"avg_slippage_bps"`
	WinRatePct        float64 `json:"win_rate_pct"`
	GrossWinRatePct   float64 `json:"gross_win_rate_pct"`
	ProfitFactor      float64 `json:"profit_factor"`
	Sharpe            float64 `json:"sharpe"`
	Sortino           float64 `json:"sortino"`
	MaxDrawdownPct    float64 `json:"max_drawdown_pct"`
	NetExpectancyUSD  float64 `json:"net_expectancy_usd"`
	WorstMarginMAEPct float64 `json:"worst_margin_mae_pct"`
}

type LeaderboardReport struct {
	From    time.Time          `json:"from"`
	To      time.Time          `json:"to"`
	Entries []LeaderboardEntry `json:"entries"`
}

type FeeBreakdownRow struct {
	Key            string  `json:"key"`
	Trades         int     `json:"trades"`
	GrossPnL       float64 `json:"gross_pnl"`
	TotalFees      float64 `json:"total_fees"`
	TotalFunding   float64 `json:"total_funding"`
	NetPnL         float64 `json:"net_pnl"`
	AvgSlippageBps float64 `json:"avg_slippage_bps"`
}

type FeeSummaryReport struct {
	From           time.Time         `json:"from"`
	To             time.Time         `json:"to"`
	Trades         int               `json:"trades"`
	TotalFees      float64           `json:"total_fees"`
	TotalFunding   float64           `json:"total_funding"`
	TotalGrossPnL  float64           `json:"total_gross_pnl"`
	TotalNetPnL    float64           `json:"total_net_pnl"`
	AvgSlippageBps float64           `json:"avg_slippage_bps"`
	ByMode         []FeeBreakdownRow `json:"by_mode"`
	ByStrategy     []FeeBreakdownRow `json:"by_strategy"`
	BySymbol       []FeeBreakdownRow `json:"by_symbol"`
}

type CorrelationPair struct {
	StrategyAID   uint    `json:"strategy_a_id"`
	StrategyAName string  `json:"strategy_a_name"`
	StrategyBID   uint    `json:"strategy_b_id"`
	StrategyBName string  `json:"strategy_b_name"`
	Correlation   float64 `json:"correlation"`
	SharedDays    int     `json:"shared_days"`
	HighOverlap   bool    `json:"high_overlap"` // true when |r| >= 0.70
}

type CorrelationReport struct {
	From  time.Time         `json:"from"`
	To    time.Time         `json:"to"`
	Pairs []CorrelationPair `json:"pairs"`
}

type AgentCostRow struct {
	AgentID      uint    `json:"agent_id"`
	AgentName    string  `json:"agent_name"`
	Runs         int     `json:"runs"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	CostUSD      float64 `json:"cost_usd"`
}

type AgentCostReport struct {
	From              time.Time      `json:"from"`
	To                time.Time      `json:"to"`
	TotalRuns         int            `json:"total_runs"`
	TotalInputTokens  int64          `json:"total_input_tokens"`
	TotalOutputTokens int64          `json:"total_output_tokens"`
	TotalCostUSD      float64        `json:"total_cost_usd"`
	Agents            []AgentCostRow `json:"agents"`
}

// UseCase computes on-demand institutional reports over live, paper, and dryrun data.
type UseCase struct {
	signals SignalReader
	agents  AgentUsageReader
	metrics metrics_provider.DetailedMetricsProvider
	now     func() time.Time
}

func NewUseCase(signals SignalReader, agents AgentUsageReader) *UseCase {
	return &UseCase{
		signals: signals,
		agents:  agents,
		metrics: metrics_provider.NewCinarMetricsAdapter(),
		now:     func() time.Time { return time.Now().UTC() },
	}
}

func (u *UseCase) normalizeFilter(f Filter) Filter {
	now := u.now().UTC()
	if f.To.IsZero() {
		f.To = now
	}
	if f.From.IsZero() {
		f.From = f.To.AddDate(0, 0, -30)
	}
	f.Mode = strings.ToLower(strings.TrimSpace(f.Mode))
	f.Symbol = strings.ToUpper(strings.TrimSpace(f.Symbol))
	if f.StartingCapital <= 0 {
		f.StartingCapital = 1000.0
	}
	return f
}

func (u *UseCase) PerformanceByMode(ctx context.Context, filter Filter) (PerformanceByModeReport, error) {
	f := u.normalizeFilter(filter)
	sigs, err := u.signals.ListClosedFiltered(ctx, f.Mode, f.StrategyID, f.Symbol, f.From, f.To)
	if err != nil {
		return PerformanceByModeReport{}, err
	}

	byMode := map[string][]entities.Signal{}
	for _, s := range sigs {
		m := normalizeMode(s.Mode)
		byMode[m] = append(byMode[m], s)
	}

	modes := make([]string, 0, len(byMode))
	for m := range byMode {
		modes = append(modes, m)
	}
	sort.Strings(modes)

	out := PerformanceByModeReport{
		From:    f.From,
		To:      f.To,
		Overall: u.computeModePerf("all", sigs, f.StartingCapital),
		ByMode:  make([]ModePerformance, 0, len(modes)),
	}
	for _, m := range modes {
		out.ByMode = append(out.ByMode, u.computeModePerf(m, byMode[m], f.StartingCapital))
	}
	return out, nil
}

func (u *UseCase) Leaderboard(ctx context.Context, filter Filter) (LeaderboardReport, error) {
	f := u.normalizeFilter(filter)
	sigs, err := u.signals.ListClosedFiltered(ctx, f.Mode, f.StrategyID, f.Symbol, f.From, f.To)
	if err != nil {
		return LeaderboardReport{}, err
	}

	type key struct {
		sid  uint
		mode string
	}
	grouped := map[key][]entities.Signal{}
	names := map[uint]string{}
	for _, s := range sigs {
		k := key{sid: s.StrategyID, mode: normalizeMode(s.Mode)}
		grouped[k] = append(grouped[k], s)
		if s.Strategy.Name != "" {
			names[s.StrategyID] = s.Strategy.Name
		}
	}

	entries := make([]LeaderboardEntry, 0, len(grouped))
	for k, rows := range grouped {
		mp := u.computeModePerf(k.mode, rows, f.StartingCapital)
		name := names[k.sid]
		if name == "" {
			name = "Strategy"
		}
		entries = append(entries, LeaderboardEntry{
			StrategyID:        k.sid,
			StrategyName:      name,
			Mode:              k.mode,
			Trades:            mp.Trades,
			NetPnL:            mp.NetPnL,
			GrossPnL:          mp.GrossPnL,
			TotalFees:         mp.TotalFees,
			TotalFunding:      mp.TotalFunding,
			AvgSlippageBps:    mp.AvgSlippageBps,
			WinRatePct:        mp.WinRatePct,
			GrossWinRatePct:   mp.GrossWinRatePct,
			ProfitFactor:      mp.ProfitFactor,
			Sharpe:            mp.Sharpe,
			Sortino:           mp.Sortino,
			MaxDrawdownPct:    mp.MaxDrawdownPct,
			NetExpectancyUSD:  mp.NetExpectancyUSD,
			WorstMarginMAEPct: mp.WorstMarginMAEPct,
		})
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].NetPnL != entries[j].NetPnL {
			return entries[i].NetPnL > entries[j].NetPnL
		}
		return entries[i].StrategyID < entries[j].StrategyID
	})

	return LeaderboardReport{From: f.From, To: f.To, Entries: entries}, nil
}

func (u *UseCase) FeeSummary(ctx context.Context, filter Filter) (FeeSummaryReport, error) {
	f := u.normalizeFilter(filter)
	sigs, err := u.signals.ListClosedFiltered(ctx, f.Mode, f.StrategyID, f.Symbol, f.From, f.To)
	if err != nil {
		return FeeSummaryReport{}, err
	}

	type acc struct {
		trades       int
		gross, net   float64
		fees, fund   float64
		slipSum      float64
		slipCount    int
	}
	add := func(m map[string]*acc, key string, gross, net, fees, fund, slip float64, hasSlip bool) {
		a, ok := m[key]
		if !ok {
			a = &acc{}
			m[key] = a
		}
		a.trades++
		a.gross += gross
		a.net += net
		a.fees += fees
		a.fund += fund
		if hasSlip {
			a.slipSum += slip
			a.slipCount++
		}
	}
	toRows := func(m map[string]*acc) []FeeBreakdownRow {
		out := make([]FeeBreakdownRow, 0, len(m))
		for k, a := range m {
			avgSlip := 0.0
			if a.slipCount > 0 {
				avgSlip = a.slipSum / float64(a.slipCount)
			}
			out = append(out, FeeBreakdownRow{
				Key:            k,
				Trades:         a.trades,
				GrossPnL:       a.gross,
				TotalFees:      a.fees,
				TotalFunding:   a.fund,
				NetPnL:         a.net,
				AvgSlippageBps: avgSlip,
			})
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].TotalFees != out[j].TotalFees {
				return out[i].TotalFees > out[j].TotalFees
			}
			return out[i].Key < out[j].Key
		})
		return out
	}

	byMode := map[string]*acc{}
	byStrat := map[string]*acc{}
	bySym := map[string]*acc{}
	var tot acc

	for _, s := range sigs {
		for _, o := range s.Orders {
			fees := float64(o.EntryFee + o.ExitFee)
			fund := float64(o.AccumulatedFunding)
			net := float64(o.Profit)
			gross := net + fees + fund
			slip := float64(o.SlippageBps)
			hasSlip := o.DecisionPrice > 0

			tot.trades++
			tot.gross += gross
			tot.net += net
			tot.fees += fees
			tot.fund += fund
			if hasSlip {
				tot.slipSum += slip
				tot.slipCount++
			}

			add(byMode, normalizeMode(s.Mode), gross, net, fees, fund, slip, hasSlip)
			stratLabel := s.Strategy.Name
			if stratLabel == "" {
				stratLabel = "Strategy"
			}
			add(byStrat, stratLabel, gross, net, fees, fund, slip, hasSlip)
			add(bySym, s.Symbol, gross, net, fees, fund, slip, hasSlip)
		}
	}

	avgSlip := 0.0
	if tot.slipCount > 0 {
		avgSlip = tot.slipSum / float64(tot.slipCount)
	}
	return FeeSummaryReport{
		From:           f.From,
		To:             f.To,
		Trades:         tot.trades,
		TotalFees:      tot.fees,
		TotalFunding:   tot.fund,
		TotalGrossPnL:  tot.gross,
		TotalNetPnL:    tot.net,
		AvgSlippageBps: avgSlip,
		ByMode:         toRows(byMode),
		ByStrategy:     toRows(byStrat),
		BySymbol:       toRows(bySym),
	}, nil
}

// CorrelationMatrix computes pairwise Pearson correlations of daily UTC PnL
// across strategies to surface duplicate or highly correlated exposure.
func (u *UseCase) CorrelationMatrix(ctx context.Context, filter Filter) (CorrelationReport, error) {
	f := u.normalizeFilter(filter)
	sigs, err := u.signals.ListClosedFiltered(ctx, f.Mode, 0, f.Symbol, f.From, f.To)
	if err != nil {
		return CorrelationReport{}, err
	}

	dailyPnL := map[uint]map[string]float64{}
	names := map[uint]string{}
	allDays := map[string]bool{}
	for _, s := range sigs {
		if len(s.Orders) == 0 {
			continue
		}
		if s.Strategy.Name != "" {
			names[s.StrategyID] = s.Strategy.Name
		}
		if _, ok := dailyPnL[s.StrategyID]; !ok {
			dailyPnL[s.StrategyID] = map[string]float64{}
		}
		closeTime := s.UpdatedAt
		if !s.Orders[0].UpdatedAt.IsZero() {
			closeTime = s.Orders[0].UpdatedAt
		}
		day := closeTime.UTC().Format("2006-01-02")
		allDays[day] = true
		for _, o := range s.Orders {
			dailyPnL[s.StrategyID][day] += float64(o.Profit)
		}
	}

	sids := make([]uint, 0, len(dailyPnL))
	for id := range dailyPnL {
		sids = append(sids, id)
	}
	sort.Slice(sids, func(i, j int) bool { return sids[i] < sids[j] })

	days := make([]string, 0, len(allDays))
	for d := range allDays {
		days = append(days, d)
	}
	sort.Strings(days)

	pairs := make([]CorrelationPair, 0)
	for i := 0; i < len(sids); i++ {
		for j := i + 1; j < len(sids); j++ {
			aID, bID := sids[i], sids[j]
			xs := make([]float64, 0, len(days))
			ys := make([]float64, 0, len(days))
			activeDays := 0
			for _, d := range days {
				va, okA := dailyPnL[aID][d]
				vb, okB := dailyPnL[bID][d]
				if okA || okB {
					xs = append(xs, va)
					ys = append(ys, vb)
					if okA && okB {
						activeDays++
					}
				}
			}
			r := pearson(xs, ys)
			pairs = append(pairs, CorrelationPair{
				StrategyAID:   aID,
				StrategyAName: fallbackName(names[aID]),
				StrategyBID:   bID,
				StrategyBName: fallbackName(names[bID]),
				Correlation:   r,
				SharedDays:    activeDays,
				HighOverlap:   math.Abs(r) >= 0.70 && len(xs) >= 3,
			})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		return math.Abs(pairs[i].Correlation) > math.Abs(pairs[j].Correlation)
	})
	return CorrelationReport{From: f.From, To: f.To, Pairs: pairs}, nil
}

func (u *UseCase) AgentCostSummary(ctx context.Context, filter Filter) (AgentCostReport, error) {
	f := u.normalizeFilter(filter)
	out := AgentCostReport{From: f.From, To: f.To, Agents: []AgentCostRow{}}
	if u.agents == nil {
		return out, nil
	}
	agents, err := u.agents.ListAgents(ctx)
	if err != nil {
		return AgentCostReport{}, err
	}
	for _, a := range agents {
		usage, err := u.agents.ListUsage(ctx, a.ID, f.From, f.To)
		if err != nil {
			return AgentCostReport{}, err
		}
		row := AgentCostRow{AgentID: a.ID, AgentName: a.Name}
		for _, uRow := range usage {
			row.Runs += uRow.Runs
			row.InputTokens += uRow.InputTokens
			row.OutputTokens += uRow.OutputTokens
			row.CostUSD += uRow.CostUSD
		}
		out.TotalRuns += row.Runs
		out.TotalInputTokens += row.InputTokens
		out.TotalOutputTokens += row.OutputTokens
		out.TotalCostUSD += row.CostUSD
		out.Agents = append(out.Agents, row)
	}
	sort.Slice(out.Agents, func(i, j int) bool {
		if out.Agents[i].CostUSD != out.Agents[j].CostUSD {
			return out.Agents[i].CostUSD > out.Agents[j].CostUSD
		}
		return out.Agents[i].AgentID < out.Agents[j].AgentID
	})
	return out, nil
}

func (u *UseCase) computeModePerf(mode string, sigs []entities.Signal, startingCapital float64) ModePerformance {
	trades := make([]metrics_provider.TradeLogEntry, 0, len(sigs))
	var netSum, grossSum, feeSum, fundSum, slipSum float64
	slipCount := 0

	// Build daily UTC equity curve from closed trades for calendar risk ratios.
	dailyPnL := map[string]float64{}
	var days []string

	for _, s := range sigs {
		for _, o := range s.Orders {
			fees := float64(o.EntryFee + o.ExitFee)
			fund := float64(o.AccumulatedFunding)
			net := float64(o.Profit)
			gross := net + fees + fund
			netSum += net
			grossSum += gross
			feeSum += fees
			fundSum += fund
			if o.DecisionPrice > 0 {
				slipSum += float64(o.SlippageBps)
				slipCount++
			}

			entryTime := o.CreatedAt
			if entryTime.IsZero() {
				entryTime = s.CreatedAt
			}
			exitTime := o.UpdatedAt
			if exitTime.IsZero() {
				exitTime = s.UpdatedAt
			}
			side := string(o.PositionSide)
			if side == "" {
				side = string(s.PositionSide)
			}
			if side == "" {
				side = "LONG"
			}
			reason := o.ExitReason
			if reason == "" {
				reason = "unknown"
			}
			trades = append(trades, metrics_provider.TradeLogEntry{
				Symbol:           s.Symbol,
				EntryTime:        entryTime,
				EntryPrice:       float64(o.EntryPrice),
				ExitTime:         exitTime,
				ExitPrice:        float64(o.ExitPrice),
				Quantity:         float64(o.Quantity),
				Profit:           net,
				ExitReason:       reason,
				Side:             side,
				Leverage:         float64(o.Leverage),
				MarginType:       string(o.MarginType),
				InitialMargin:    float64(o.InitialMargin),
				LiquidationPrice: float64(o.LiquidationPrice),
				EntryFee:         float64(o.EntryFee),
				ExitFee:          float64(o.ExitFee),
				FundingPaid:      fund,
				GrossProfit:      gross,
				MAEPct:           float64(o.MAEPct),
				MFEPct:           float64(o.MFEPct),
				MarginMAEPct:     float64(o.MarginMAEPct),
				MarginMFEPct:     float64(o.MarginMFEPct),
			})
			if !exitTime.IsZero() {
				day := exitTime.UTC().Format("2006-01-02")
				if _, seen := dailyPnL[day]; !seen {
					days = append(days, day)
				}
				dailyPnL[day] += net
			}
		}
	}

	var mtm *metrics_provider.MtMSummary
	if len(days) >= 2 {
		sort.Strings(days)
		dailyEq := make([]metrics_provider.EquityPoint, 0, len(days)+1)
		firstDay, _ := time.Parse("2006-01-02", days[0])
		eq := startingCapital
		peak := eq
		maxDD := 0.0
		dailyEq = append(dailyEq, metrics_provider.EquityPoint{Time: firstDay.AddDate(0, 0, -1), Value: eq})
		for _, d := range days {
			dt, _ := time.Parse("2006-01-02", d)
			eq += dailyPnL[d]
			if eq < 0 {
				eq = 0
			}
			if eq > peak {
				peak = eq
			} else if peak > 0 {
				if dd := (peak - eq) / peak * 100.0; dd > maxDD {
					maxDD = dd
				}
			}
			dailyEq = append(dailyEq, metrics_provider.EquityPoint{Time: dt, Value: eq})
		}
		mtm = &metrics_provider.MtMSummary{
			DailyEquity:       dailyEq,
			MtMMaxDrawdownPct: maxDD,
		}
	}

	bm := u.metrics.ComputeDetailed(metrics_provider.DetailedComputeInput{
		Trades:             trades,
		MtM:                mtm,
		StartingBalance:    startingCapital,
		PeriodsPerYear:     365.0,
		NumTrials:          1,
		RiskFreeRateAnnual: metrics_provider.DefaultRiskFreeRateAnnual,
	})

	pf := bm.ProfitFactor
	if math.IsInf(pf, 1) || pf > 99.99 {
		pf = 99.99
	}
	if math.IsNaN(pf) {
		pf = 0
	}

	avgSlip := 0.0
	if slipCount > 0 {
		avgSlip = slipSum / float64(slipCount)
	}

	return ModePerformance{
		Mode:               mode,
		Trades:             len(trades),
		NetPnL:             netSum,
		GrossPnL:           grossSum,
		TotalFees:          feeSum,
		TotalFunding:       fundSum,
		AvgSlippageBps:     avgSlip,
		WinRatePct:         bm.WinRatePct,
		GrossWinRatePct:    bm.GrossWinRatePct,
		ProfitFactor:       pf,
		Sharpe:             bm.SharpeRatio,
		CalendarSharpe:     bm.CalendarSharpe,
		Sortino:            bm.SortinoRatio,
		Calmar:             bm.CalmarRatio,
		MaxDrawdownPct:     bm.MaxDrawdownPct,
		CVaR95Pct:          bm.CVaR95Pct,
		PSR:                bm.PSR,
		NetExpectancyUSD:   bm.NetExpectancyUSD,
		GrossExpectancyUSD: bm.GrossExpectancyUSD,
		CostToEdgeRatio:    bm.CostToEdgeRatio,
		WorstMarginMAEPct:  bm.WorstMarginMAEPct,
		MAEMFE:             bm.MAEMFE,
		ExitBreakdown:      bm.ExitBreakdown,
		SessionBreakdown:   bm.SessionBreakdown,
	}
}

func normalizeMode(m string) string {
	m = strings.ToLower(strings.TrimSpace(m))
	if m == "" {
		return "unknown"
	}
	return m
}

func fallbackName(n string) string {
	if n == "" {
		return "Strategy"
	}
	return n
}

func pearson(xs, ys []float64) float64 {
	n := len(xs)
	if n < 2 || len(ys) != n {
		return 0
	}
	var sumX, sumY float64
	for i := 0; i < n; i++ {
		sumX += xs[i]
		sumY += ys[i]
	}
	mx := sumX / float64(n)
	my := sumY / float64(n)
	var num, dx2, dy2 float64
	for i := 0; i < n; i++ {
		dx := xs[i] - mx
		dy := ys[i] - my
		num += dx * dy
		dx2 += dx * dx
		dy2 += dy * dy
	}
	den := math.Sqrt(dx2 * dy2)
	if den <= 1e-18 {
		return 0
	}
	r := num / den
	if math.IsNaN(r) || math.IsInf(r, 0) {
		return 0
	}
	return r
}
