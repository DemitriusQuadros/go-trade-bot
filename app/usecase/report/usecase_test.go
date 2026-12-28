package report

import (
	"context"
	"testing"
	"time"

	"go-trade-bot/app/entities"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeSignalReader struct {
	signals []entities.Signal
}

func (f fakeSignalReader) ListClosedFiltered(_ context.Context, mode string, strategyID uint, symbol string, from, to time.Time) ([]entities.Signal, error) {
	var out []entities.Signal
	for _, s := range f.signals {
		if mode != "" && s.Mode != mode {
			continue
		}
		if strategyID > 0 && s.StrategyID != strategyID {
			continue
		}
		if symbol != "" && s.Symbol != symbol {
			continue
		}
		if !from.IsZero() && s.UpdatedAt.Before(from) {
			continue
		}
		if !to.IsZero() && !s.UpdatedAt.Before(to) {
			continue
		}
		out = append(out, s)
	}
	return out, nil
}

type fakeAgentUsageReader struct {
	agents []entities.Agent
	usage  map[uint][]entities.AgentUsage
}

func (f fakeAgentUsageReader) ListAgents(context.Context) ([]entities.Agent, error) {
	return f.agents, nil
}
func (f fakeAgentUsageReader) ListUsage(_ context.Context, agentID uint, _, _ time.Time) ([]entities.AgentUsage, error) {
	return f.usage[agentID], nil
}

func TestUseCase_PerformanceLeaderboardFeesCorrelationAndAgentCosts(t *testing.T) {
	d1 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	d2 := time.Date(2026, 12, 23, 19, 0, 0, 0, time.UTC)
	d3 := time.Date(2026, 12, 24, 21, 0, 0, 0, time.UTC)

	sigs := []entities.Signal{
		// Strategy 5 & Strategy 7 move identically on days 1, 2, 3 -> correlation ~ +1.0!
		{
			ID: 1, StrategyID: 5, Strategy: entities.Strategy{ID: 5, Name: "Scalper 5m"},
			Symbol: "SOLUSDT", Mode: "dryrun", Status: entities.Closed, CreatedAt: d1, UpdatedAt: d1.Add(time.Hour),
			Orders: []entities.Order{{
				EntryPrice: 100.05, DecisionPrice: 100.00, SlippageBps: 5.0, ExitPrice: 101.20, Quantity: 1.5,
				EntryFee: 0.075, ExitFee: 0.075, Profit: 1.55, ExitReason: "take_profit", Leverage: 10, InitialMargin: 15,
				MAEPct: 0.4, MFEPct: 1.3, MarginMAEPct: 4.5, CreatedAt: d1, UpdatedAt: d1.Add(time.Hour),
			}},
		},
		{
			ID: 2, StrategyID: 5, Strategy: entities.Strategy{ID: 5, Name: "Scalper 5m"},
			Symbol: "SOLUSDT", Mode: "dryrun", Status: entities.Closed, CreatedAt: d2, UpdatedAt: d2.Add(time.Hour),
			Orders: []entities.Order{{
				EntryPrice: 100.05, DecisionPrice: 100.00, SlippageBps: 5.0, ExitPrice: 99.10, Quantity: 1.5,
				EntryFee: 0.075, ExitFee: 0.075, Profit: -1.65, ExitReason: "simulated_stop_loss", Leverage: 10, InitialMargin: 15,
				MAEPct: 0.9, MFEPct: 0.1, MarginMAEPct: 11.0, CreatedAt: d2, UpdatedAt: d2.Add(time.Hour),
			}},
		},
		{
			ID: 3, StrategyID: 5, Strategy: entities.Strategy{ID: 5, Name: "Scalper 5m"},
			Symbol: "NEARUSDT", Mode: "dryrun", Status: entities.Closed, CreatedAt: d3, UpdatedAt: d3.Add(time.Hour),
			Orders: []entities.Order{{
				EntryPrice: 2.00, DecisionPrice: 2.00, SlippageBps: 0.0, ExitPrice: 1.98, Quantity: 75,
				EntryFee: 0.075, ExitFee: 0.075, Profit: -1.65, ExitReason: "simulated_stop_loss", Leverage: 10, InitialMargin: 15,
				MAEPct: 1.0, MarginMAEPct: 11.5, CreatedAt: d3, UpdatedAt: d3.Add(time.Hour),
			}},
		},
		{
			ID: 4, StrategyID: 7, Strategy: entities.Strategy{ID: 7, Name: "Scalper 15m"},
			Symbol: "SOLUSDT", Mode: "dryrun", Status: entities.Closed, CreatedAt: d1, UpdatedAt: d1.Add(time.Hour),
			Orders: []entities.Order{{
				EntryPrice: 100, DecisionPrice: 100, SlippageBps: 0, ExitPrice: 101.2, Quantity: 1.5,
				EntryFee: 0.075, ExitFee: 0.075, Profit: 1.65, ExitReason: "take_profit", Leverage: 10, InitialMargin: 15,
				CreatedAt: d1, UpdatedAt: d1.Add(time.Hour),
			}},
		},
		{
			ID: 5, StrategyID: 7, Strategy: entities.Strategy{ID: 7, Name: "Scalper 15m"},
			Symbol: "SOLUSDT", Mode: "dryrun", Status: entities.Closed, CreatedAt: d2, UpdatedAt: d2.Add(time.Hour),
			Orders: []entities.Order{{
				EntryPrice: 100, DecisionPrice: 100, SlippageBps: 0, ExitPrice: 99.1, Quantity: 1.5,
				EntryFee: 0.075, ExitFee: 0.075, Profit: -1.55, ExitReason: "simulated_stop_loss", Leverage: 10, InitialMargin: 15,
				CreatedAt: d2, UpdatedAt: d2.Add(time.Hour),
			}},
		},
		{
			ID: 6, StrategyID: 7, Strategy: entities.Strategy{ID: 7, Name: "Scalper 15m"},
			Symbol: "NEARUSDT", Mode: "dryrun", Status: entities.Closed, CreatedAt: d3, UpdatedAt: d3.Add(time.Hour),
			Orders: []entities.Order{{
				EntryPrice: 2.0, DecisionPrice: 2.0, SlippageBps: 0, ExitPrice: 1.98, Quantity: 75,
				EntryFee: 0.075, ExitFee: 0.075, Profit: -1.55, ExitReason: "simulated_stop_loss", Leverage: 10, InitialMargin: 15,
				CreatedAt: d3, UpdatedAt: d3.Add(time.Hour),
			}},
		},
	}

	uc := NewUseCase(
		fakeSignalReader{signals: sigs},
		fakeAgentUsageReader{
			agents: []entities.Agent{{ID: 1, Name: "Copilot"}, {ID: 4, Name: "Advisor"}},
			usage: map[uint][]entities.AgentUsage{
				1: {{AgentID: 1, Runs: 5, InputTokens: 10000, OutputTokens: 2000, CostUSD: 0.12}},
				4: {{AgentID: 4, Runs: 3, InputTokens: 8000, OutputTokens: 1500, CostUSD: 0.08}},
			},
		},
	)
	f := Filter{From: d1.Add(-time.Hour), To: d3.Add(24 * time.Hour), StartingCapital: 1000}

	perf, err := uc.PerformanceByMode(context.Background(), f)
	require.NoError(t, err)
	assert.Equal(t, 6, perf.Overall.Trades)
	assert.InDelta(t, 0.90, perf.Overall.TotalFees, 0.001)
	assert.InDelta(t, 11.5, perf.Overall.WorstMarginMAEPct, 0.01)
	assert.Len(t, perf.ByMode, 1)
	assert.Equal(t, "dryrun", perf.ByMode[0].Mode)
	assert.NotEmpty(t, perf.Overall.ExitBreakdown)
	assert.NotEmpty(t, perf.Overall.SessionBreakdown)

	lb, err := uc.Leaderboard(context.Background(), f)
	require.NoError(t, err)
	require.Len(t, lb.Entries, 2)
	assert.Equal(t, uint(7), lb.Entries[0].StrategyID, "strategy 7 lost slightly less than 5 so ranks first")

	fees, err := uc.FeeSummary(context.Background(), f)
	require.NoError(t, err)
	assert.InDelta(t, 0.90, fees.TotalFees, 0.001)
	assert.Len(t, fees.BySymbol, 2)

	corr, err := uc.CorrelationMatrix(context.Background(), f)
	require.NoError(t, err)
	require.Len(t, corr.Pairs, 1)
	assert.Greater(t, corr.Pairs[0].Correlation, 0.99, "clone strategies must show ~1.0 correlation")
	assert.True(t, corr.Pairs[0].HighOverlap)

	costs, err := uc.AgentCostSummary(context.Background(), f)
	require.NoError(t, err)
	assert.Equal(t, 8, costs.TotalRuns)
	assert.InDelta(t, 0.20, costs.TotalCostUSD, 0.0001)
}
