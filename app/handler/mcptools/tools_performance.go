package mcptools

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	reportuc "go-trade-bot/app/usecase/report"
)

func performanceReportTools(r PerformanceReportReader) []Tool {
	return []Tool{
		{
			Name:        "get_performance_report",
			Description: "Cross-strategy institutional performance & TCA report over live, paper, and dryrun trades. perspective: performance (by mode + MtM/Sortino/Calmar/CVaR/PSR/exit & UTC session breakdown), leaderboard (ranked strategies), fees (TCA fees, funding & slippage bps), correlation (pairwise strategy daily PnL correlation), or agent_costs (LLM token/USD spend). Read-only.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"perspective":{"type":"string","enum":["performance","leaderboard","fees","correlation","agent_costs"],"description":"default performance"},"days":{"type":"integer","description":"trailing days lookback, default 30"},"mode":{"type":"string","enum":["dryrun","paper","live"],"description":"optional execution mode filter"},"strategy_id":{"type":"integer","description":"optional strategy filter"},"symbol":{"type":"string","description":"optional symbol filter"}}}`),
			Run: func(ctx context.Context, raw json.RawMessage) (any, error) {
				var in struct {
					Perspective string `json:"perspective"`
					Days        int    `json:"days"`
					Mode        string `json:"mode"`
					StrategyID  uint   `json:"strategy_id"`
					Symbol      string `json:"symbol"`
				}
				if err := decode("get_performance_report", raw, &in); err != nil {
					return nil, err
				}
				days := clamp(in.Days, 30, 3650)
				now := time.Now().UTC()
				f := reportuc.Filter{
					From:       now.AddDate(0, 0, -days),
					To:         now,
					Mode:       in.Mode,
					StrategyID: in.StrategyID,
					Symbol:     in.Symbol,
				}
				switch in.Perspective {
				case "", "performance":
					return r.PerformanceByMode(ctx, f)
				case "leaderboard":
					return r.Leaderboard(ctx, f)
				case "fees":
					return r.FeeSummary(ctx, f)
				case "correlation":
					return r.CorrelationMatrix(ctx, f)
				case "agent_costs":
					return r.AgentCostSummary(ctx, f)
				default:
					return nil, fmt.Errorf("get_performance_report: unknown perspective %q", in.Perspective)
				}
			},
		},
	}
}
