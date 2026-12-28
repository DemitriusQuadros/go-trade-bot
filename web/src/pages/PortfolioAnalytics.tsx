import React, { useState } from 'react';
import { BarChart3, AlertTriangle, RefreshCw, Layers, ShieldAlert, Coins, Bot } from 'lucide-react';
import { Card, CardHeader, MetricCard } from '@/components/ui/Card';
import {
  useAgentCostReport,
  useCorrelationReport,
  useFeeSummaryReport,
  useLeaderboardReport,
  usePerformanceReport,
} from '@/hooks/queries';
import { PortfolioReportFilter } from '@/api/types';
import { formatNumber, formatPct, formatUsd } from '@/lib/format';
import { useT } from '@/i18n';

const LOOKBACK_OPTIONS = [7, 30, 90, 365] as const;
const MODE_OPTIONS: Array<'' | 'dryrun' | 'paper' | 'live'> = ['', 'dryrun', 'paper', 'live'];

export function PortfolioAnalytics() {
  const t = useT();
  const [days, setDays] = useState<number>(30);
  const [mode, setMode] = useState<'' | 'dryrun' | 'paper' | 'live'>('');

  const filter: PortfolioReportFilter = { days, mode };

  const perf = usePerformanceReport(filter);
  const lb = useLeaderboardReport(filter);
  const fees = useFeeSummaryReport(filter);
  const corr = useCorrelationReport(filter);
  const agentCosts = useAgentCostReport(filter);

  const isLoading = perf.isLoading || lb.isLoading || fees.isLoading;
  const overall = perf.data?.overall;

  const refreshAll = () => {
    perf.refetch();
    lb.refetch();
    fees.refetch();
    corr.refetch();
    agentCosts.refetch();
  };

  return (
    <div className="container-custom space-y-6 pb-10">
      <div className="flex flex-col sm:flex-row sm:items-center sm:justify-between gap-3">
        <div>
          <h1 className="text-xl font-bold tracking-tight text-foreground flex items-center gap-2">
            <BarChart3 className="w-5 h-5 text-primary" />
            <span>{t('portfolio.title')}</span>
          </h1>
          <p className="text-xs text-muted-foreground mt-0.5">{t('portfolio.subtitle')}</p>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <div className="flex items-center bg-card border border-border rounded overflow-hidden text-xs">
            {LOOKBACK_OPTIONS.map((d) => (
              <button
                key={d}
                type="button"
                onClick={() => setDays(d)}
                className={`px-2.5 py-1.5 font-mono transition-colors ${
                  days === d ? 'bg-secondary text-foreground font-semibold' : 'text-muted-foreground hover:text-foreground'
                }`}
              >
                {t('portfolio.daysOption', { days: d })}
              </button>
            ))}
          </div>

          <div className="flex items-center bg-card border border-border rounded overflow-hidden text-xs">
            {MODE_OPTIONS.map((m) => (
              <button
                key={m || 'all'}
                type="button"
                onClick={() => setMode(m)}
                className={`px-2.5 py-1.5 transition-colors ${
                  mode === m ? 'bg-secondary text-foreground font-semibold' : 'text-muted-foreground hover:text-foreground'
                }`}
              >
                {m === '' ? t('portfolio.modeAll') : t.enum('mode', m)}
              </button>
            ))}
          </div>

          <button
            type="button"
            onClick={refreshAll}
            className="bg-card hover:bg-secondary border border-border rounded px-2.5 py-1.5 text-xs text-foreground flex items-center gap-1.5"
          >
            <RefreshCw className={`w-3.5 h-3.5 ${isLoading ? 'animate-spin' : ''}`} />
            <span>{t('common.refresh')}</span>
          </button>
        </div>
      </div>

      {overall && (
        <div className="grid grid-cols-2 lg:grid-cols-4 gap-3">
          <MetricCard
            title={t('portfolio.kpiNetPnl')}
            value={formatUsd(overall.net_pnl, { signed: true, digits: 2 })}
            isPositive={overall.net_pnl >= 0}
            subtitle={t('portfolio.kpiGrossFees', {
              gross: formatUsd(overall.gross_pnl, { signed: true, digits: 2 }),
              fees: formatUsd(overall.total_fees, { digits: 2 }),
            })}
          />
          <MetricCard
            title={t('portfolio.kpiWinRatePf')}
            value={formatPct(overall.win_rate_pct, 1)}
            subtitle={t('portfolio.kpiGrossWrPf', {
              grossWr: formatPct(overall.gross_win_rate_pct, 1),
              pf: formatNumber(overall.profit_factor, { digits: 2 }),
            })}
          />
          <MetricCard
            title={t('portfolio.kpiRiskRatios')}
            value={`${formatNumber(overall.sharpe, { digits: 2 })} / ${formatNumber(overall.sortino, { digits: 2 })}`}
            subtitle={t('portfolio.kpiCalmarPsr', {
              calmar: formatNumber(overall.calmar, { digits: 2 }),
              psr: formatPct(overall.psr * 100, 0),
            })}
          />
          <MetricCard
            title={t('portfolio.kpiTailFriction')}
            value={formatPct(overall.max_drawdown_pct)}
            isPositive={false}
            subtitle={t('portfolio.kpiSlippageMargin', {
              bps: formatNumber(overall.avg_slippage_bps, { digits: 1 }),
              mae: formatPct(overall.worst_margin_mae_pct, 1),
            })}
          />
        </div>
      )}

      {/* Performance By Execution Mode */}
      {perf.data && perf.data.by_mode.length > 0 && (
        <Card>
          <CardHeader
            title={t('portfolio.byModeTitle')}
            subtitle={t('portfolio.byModeSubtitle')}
            action={<Layers className="w-4 h-4 text-muted-foreground" />}
          />
          <div className="overflow-auto rounded border border-border/60">
            <table className="w-full text-xs font-mono border-collapse">
              <thead className="bg-card/60 text-muted-foreground">
                <tr>
                  <th className="px-2.5 py-2 text-left">{t('portfolio.colMode')}</th>
                  <th className="px-2.5 py-2 text-right">{t('portfolio.colTrades')}</th>
                  <th className="px-2.5 py-2 text-right">{t('portfolio.colGrossPnl')}</th>
                  <th className="px-2.5 py-2 text-right">{t('portfolio.colFees')}</th>
                  <th className="px-2.5 py-2 text-right">{t('portfolio.colNetPnl')}</th>
                  <th className="px-2.5 py-2 text-right">{t('portfolio.colGrossNetWr')}</th>
                  <th className="px-2.5 py-2 text-right">{t('portfolio.colPf')}</th>
                  <th className="px-2.5 py-2 text-right">{t('portfolio.colExpectancy')}</th>
                  <th className="px-2.5 py-2 text-right">{t('portfolio.colSlippage')}</th>
                </tr>
              </thead>
              <tbody>
                {perf.data.by_mode.map((row) => (
                  <tr key={row.mode} className="border-t border-border/40">
                    <td className="px-2.5 py-2 font-semibold uppercase text-foreground">{row.mode}</td>
                    <td className="px-2.5 py-2 text-right">{row.trades}</td>
                    <td className={`px-2.5 py-2 text-right ${row.gross_pnl >= 0 ? 'text-success' : 'text-destructive'}`}>
                      {formatUsd(row.gross_pnl, { signed: true, digits: 2 })}
                    </td>
                    <td className="px-2.5 py-2 text-right text-muted-foreground">{formatUsd(row.total_fees, { digits: 2 })}</td>
                    <td className={`px-2.5 py-2 text-right font-semibold ${row.net_pnl >= 0 ? 'text-success' : 'text-destructive'}`}>
                      {formatUsd(row.net_pnl, { signed: true, digits: 2 })}
                    </td>
                    <td className="px-2.5 py-2 text-right">
                      {formatPct(row.gross_win_rate_pct, 1)} → {formatPct(row.win_rate_pct, 1)}
                    </td>
                    <td className="px-2.5 py-2 text-right">{formatNumber(row.profit_factor, { digits: 2 })}</td>
                    <td className={`px-2.5 py-2 text-right ${row.net_expectancy_usd >= 0 ? 'text-success' : 'text-destructive'}`}>
                      {formatUsd(row.net_expectancy_usd, { signed: true, digits: 2 })}
                    </td>
                    <td className="px-2.5 py-2 text-right">{formatNumber(row.avg_slippage_bps, { digits: 1 })} bps</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </Card>
      )}

      {/* Strategy Leaderboard */}
      <Card>
        <CardHeader title={t('portfolio.leaderboardTitle')} subtitle={t('portfolio.leaderboardSubtitle')} />
        {!lb.data || lb.data.entries.length === 0 ? (
          <div className="p-6 text-center text-xs text-muted-foreground">{t('portfolio.noClosedTrades')}</div>
        ) : (
          <div className="overflow-auto rounded border border-border/60">
            <table className="w-full text-xs font-mono border-collapse">
              <thead className="bg-card/60 text-muted-foreground">
                <tr>
                  <th className="px-2.5 py-2 text-left">{t('portfolio.colStrategy')}</th>
                  <th className="px-2.5 py-2 text-left">{t('portfolio.colMode')}</th>
                  <th className="px-2.5 py-2 text-right">{t('portfolio.colTrades')}</th>
                  <th className="px-2.5 py-2 text-right">{t('portfolio.colNetPnl')}</th>
                  <th className="px-2.5 py-2 text-right">{t('portfolio.colFees')}</th>
                  <th className="px-2.5 py-2 text-right">{t('portfolio.colGrossNetWr')}</th>
                  <th className="px-2.5 py-2 text-right">{t('portfolio.colPf')}</th>
                  <th className="px-2.5 py-2 text-right">{t('portfolio.colExpectancy')}</th>
                  <th className="px-2.5 py-2 text-right">{t('portfolio.colMarginMae')}</th>
                </tr>
              </thead>
              <tbody>
                {lb.data.entries.map((entry) => (
                  <tr key={`${entry.strategy_id}-${entry.mode}`} className="border-t border-border/40">
                    <td className="px-2.5 py-2 font-sans font-medium text-foreground">
                      #{entry.strategy_id} {entry.strategy_name}
                    </td>
                    <td className="px-2.5 py-2 uppercase text-muted-foreground">{entry.mode}</td>
                    <td className="px-2.5 py-2 text-right">{entry.trades}</td>
                    <td className={`px-2.5 py-2 text-right font-semibold ${entry.net_pnl >= 0 ? 'text-success' : 'text-destructive'}`}>
                      {formatUsd(entry.net_pnl, { signed: true, digits: 2 })}
                    </td>
                    <td className="px-2.5 py-2 text-right text-muted-foreground">{formatUsd(entry.total_fees, { digits: 2 })}</td>
                    <td className="px-2.5 py-2 text-right">
                      {formatPct(entry.gross_win_rate_pct, 1)} → {formatPct(entry.win_rate_pct, 1)}
                    </td>
                    <td className="px-2.5 py-2 text-right">{formatNumber(entry.profit_factor, { digits: 2 })}</td>
                    <td className={`px-2.5 py-2 text-right ${entry.net_expectancy_usd >= 0 ? 'text-success' : 'text-destructive'}`}>
                      {formatUsd(entry.net_expectancy_usd, { signed: true, digits: 2 })}
                    </td>
                    <td className={`px-2.5 py-2 text-right ${entry.worst_margin_mae_pct >= 50 ? 'text-amber-500 font-semibold' : ''}`}>
                      {formatPct(entry.worst_margin_mae_pct, 1)}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>

      {/* Exit & UTC Session Forensics */}
      {overall && ((overall.exit_breakdown?.length ?? 0) > 0 || (overall.session_breakdown?.length ?? 0) > 0) && (
        <div className="grid grid-cols-1 lg:grid-cols-2 gap-4">
          <Card>
            <CardHeader title={t('backtest.exitBreakdownTitle')} />
            <div className="overflow-auto rounded border border-border/60">
              <table className="w-full text-xs font-mono border-collapse">
                <thead className="bg-card/60 text-muted-foreground">
                  <tr>
                    <th className="px-2.5 py-1.5 text-left">{t('backtest.colCategory')}</th>
                    <th className="px-2.5 py-1.5 text-right">{t('backtest.colCount')}</th>
                    <th className="px-2.5 py-1.5 text-right">{t('backtest.colWinRate')}</th>
                    <th className="px-2.5 py-1.5 text-right">{t('backtest.colAvgPnl')}</th>
                    <th className="px-2.5 py-1.5 text-right">{t('backtest.colNetPnl')}</th>
                  </tr>
                </thead>
                <tbody>
                  {(overall.exit_breakdown || []).map((b) => (
                    <tr key={b.key} className="border-t border-border/40">
                      <td className="px-2.5 py-1.5 text-foreground">{b.key}</td>
                      <td className="px-2.5 py-1.5 text-right">{b.trades}</td>
                      <td className="px-2.5 py-1.5 text-right">{formatPct(b.win_rate_pct, 1)}</td>
                      <td className={`px-2.5 py-1.5 text-right ${b.avg_pnl >= 0 ? 'text-success' : 'text-destructive'}`}>
                        {formatUsd(b.avg_pnl, { signed: true, digits: 2 })}
                      </td>
                      <td className={`px-2.5 py-1.5 text-right font-semibold ${b.net_pnl >= 0 ? 'text-success' : 'text-destructive'}`}>
                        {formatUsd(b.net_pnl, { signed: true, digits: 2 })}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </Card>

          <Card>
            <CardHeader title={t('backtest.sessionBreakdownTitle')} />
            <div className="overflow-auto rounded border border-border/60">
              <table className="w-full text-xs font-mono border-collapse">
                <thead className="bg-card/60 text-muted-foreground">
                  <tr>
                    <th className="px-2.5 py-1.5 text-left">{t('backtest.colCategory')}</th>
                    <th className="px-2.5 py-1.5 text-right">{t('backtest.colCount')}</th>
                    <th className="px-2.5 py-1.5 text-right">{t('backtest.colWinRate')}</th>
                    <th className="px-2.5 py-1.5 text-right">{t('backtest.colAvgPnl')}</th>
                    <th className="px-2.5 py-1.5 text-right">{t('backtest.colNetPnl')}</th>
                  </tr>
                </thead>
                <tbody>
                  {(overall.session_breakdown || []).map((b) => (
                    <tr key={b.key} className="border-t border-border/40">
                      <td className="px-2.5 py-1.5 text-foreground">{b.key}</td>
                      <td className="px-2.5 py-1.5 text-right">{b.trades}</td>
                      <td className="px-2.5 py-1.5 text-right">{formatPct(b.win_rate_pct, 1)}</td>
                      <td className={`px-2.5 py-1.5 text-right ${b.avg_pnl >= 0 ? 'text-success' : 'text-destructive'}`}>
                        {formatUsd(b.avg_pnl, { signed: true, digits: 2 })}
                      </td>
                      <td className={`px-2.5 py-1.5 text-right font-semibold ${b.net_pnl >= 0 ? 'text-success' : 'text-destructive'}`}>
                        {formatUsd(b.net_pnl, { signed: true, digits: 2 })}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </Card>
        </div>
      )}

      {/* Strategy Correlation & TCA Symbol Breakdown */}
      <div className="grid grid-cols-1 lg:grid-cols-2 gap-4">
        <Card>
          <CardHeader
            title={t('portfolio.correlationTitle')}
            subtitle={t('portfolio.correlationSubtitle')}
            action={<ShieldAlert className="w-4 h-4 text-muted-foreground" />}
          />
          {!corr.data || corr.data.pairs.length === 0 ? (
            <div className="p-6 text-center text-xs text-muted-foreground">{t('portfolio.noCorrelation')}</div>
          ) : (
            <div className="overflow-auto rounded border border-border/60">
              <table className="w-full text-xs font-mono border-collapse">
                <thead className="bg-card/60 text-muted-foreground">
                  <tr>
                    <th className="px-2.5 py-1.5 text-left">{t('portfolio.colPair')}</th>
                    <th className="px-2.5 py-1.5 text-right">{t('portfolio.colCorr')}</th>
                    <th className="px-2.5 py-1.5 text-right">{t('portfolio.colSharedDays')}</th>
                  </tr>
                </thead>
                <tbody>
                  {corr.data.pairs.map((p) => (
                    <tr key={`${p.strategy_a_id}-${p.strategy_b_id}`} className="border-t border-border/40">
                      <td className="px-2.5 py-1.5 font-sans text-foreground">
                        #{p.strategy_a_id} {p.strategy_a_name} ↔ #{p.strategy_b_id} {p.strategy_b_name}
                      </td>
                      <td className={`px-2.5 py-1.5 text-right font-semibold ${p.high_overlap ? 'text-destructive' : 'text-foreground'}`}>
                        <span className="inline-flex items-center gap-1">
                          {p.high_overlap && <AlertTriangle className="w-3 h-3" />}
                          {formatNumber(p.correlation, { digits: 2 })}
                        </span>
                      </td>
                      <td className="px-2.5 py-1.5 text-right text-muted-foreground">{p.shared_days}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </Card>

        <Card>
          <CardHeader
            title={t('portfolio.feesBySymbolTitle')}
            subtitle={t('portfolio.feesBySymbolSubtitle')}
            action={<Coins className="w-4 h-4 text-muted-foreground" />}
          />
          {!fees.data || fees.data.by_symbol.length === 0 ? (
            <div className="p-6 text-center text-xs text-muted-foreground">{t('portfolio.noClosedTrades')}</div>
          ) : (
            <div className="overflow-auto rounded border border-border/60">
              <table className="w-full text-xs font-mono border-collapse">
                <thead className="bg-card/60 text-muted-foreground">
                  <tr>
                    <th className="px-2.5 py-1.5 text-left">{t('portfolio.colSymbol')}</th>
                    <th className="px-2.5 py-1.5 text-right">{t('portfolio.colTrades')}</th>
                    <th className="px-2.5 py-1.5 text-right">{t('portfolio.colFees')}</th>
                    <th className="px-2.5 py-1.5 text-right">{t('portfolio.colSlippage')}</th>
                    <th className="px-2.5 py-1.5 text-right">{t('portfolio.colNetPnl')}</th>
                  </tr>
                </thead>
                <tbody>
                  {fees.data.by_symbol.map((row) => (
                    <tr key={row.key} className="border-t border-border/40">
                      <td className="px-2.5 py-1.5 font-semibold text-foreground">{row.key}</td>
                      <td className="px-2.5 py-1.5 text-right">{row.trades}</td>
                      <td className="px-2.5 py-1.5 text-right text-muted-foreground">{formatUsd(row.total_fees, { digits: 2 })}</td>
                      <td className="px-2.5 py-1.5 text-right">{formatNumber(row.avg_slippage_bps, { digits: 1 })} bps</td>
                      <td className={`px-2.5 py-1.5 text-right font-semibold ${row.net_pnl >= 0 ? 'text-success' : 'text-destructive'}`}>
                        {formatUsd(row.net_pnl, { signed: true, digits: 2 })}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </Card>
      </div>

      {/* AI Agent Platform Cost Rollup */}
      {agentCosts.data && agentCosts.data.agents.length > 0 && (
        <Card>
          <CardHeader
            title={t('portfolio.agentCostsTitle')}
            subtitle={t('portfolio.agentCostsSubtitle', {
              runs: agentCosts.data.total_runs,
              cost: formatUsd(agentCosts.data.total_cost_usd, { digits: 3 }),
            })}
            action={<Bot className="w-4 h-4 text-muted-foreground" />}
          />
          <div className="overflow-auto rounded border border-border/60">
            <table className="w-full text-xs font-mono border-collapse">
              <thead className="bg-card/60 text-muted-foreground">
                <tr>
                  <th className="px-2.5 py-1.5 text-left">{t('portfolio.colAgent')}</th>
                  <th className="px-2.5 py-1.5 text-right">{t('portfolio.colRuns')}</th>
                  <th className="px-2.5 py-1.5 text-right">{t('portfolio.colTokens')}</th>
                  <th className="px-2.5 py-1.5 text-right">{t('portfolio.colCostUsd')}</th>
                </tr>
              </thead>
              <tbody>
                {agentCosts.data.agents.map((a) => (
                  <tr key={a.agent_id} className="border-t border-border/40">
                    <td className="px-2.5 py-1.5 font-sans text-foreground">{a.agent_name}</td>
                    <td className="px-2.5 py-1.5 text-right">{a.runs}</td>
                    <td className="px-2.5 py-1.5 text-right text-muted-foreground">
                      {formatNumber(a.input_tokens + a.output_tokens, { digits: 0 })}
                    </td>
                    <td className="px-2.5 py-1.5 text-right font-semibold">{formatUsd(a.cost_usd, { digits: 4 })}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </Card>
      )}
    </div>
  );
}
