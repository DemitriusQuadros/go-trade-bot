import React, { useEffect, useMemo, useState } from 'react';
import { useOutletContext, useParams, useNavigate, useSearchParams } from 'react-router-dom';
import { api, apiErrorMessage } from '@/api/client';
import { useAuth } from '@/context/AuthContext';
import { useBacktest } from '@/hooks/queries';
import { MonteCarloSummary, DrawdownPoint } from '@/api/types';
import { Card, CardHeader, MetricCard } from '@/components/ui/Card';
import { StatusBadge } from '@/components/ui/StatusBadge';
import { LoadingScreen } from '@/components/ui/Spinner';
import { CollapsibleSection } from '@/components/ui/CollapsibleSection';
import { EquityCurveChart } from '@/components/charts/EquityCurveChart';
import { DrawdownChart } from '@/components/charts/DrawdownChart';
import { MonteCarloDistribution } from '@/components/charts/MonteCarloDistribution';
import { BacktestLaunchForm } from '@/components/domain/BacktestLaunchForm';
import { WorkbenchContext } from './WorkbenchShell';
import {
  Download,
  Dices,
  FileText,
  TrendingUp,
  Percent,
  Activity,
  AlertTriangle,
  ExternalLink,
  Shield,
} from 'lucide-react';
import { formatDateTime, formatNumber, formatPct, formatUsd, formatUtcDay } from '@/lib/format';
import { useT } from '@/i18n';

export function BacktestPane() {
  const t = useT();
  const ctx = useOutletContext<WorkbenchContext>();
  const { runId } = useParams<{ runId?: string }>();
  const navigate = useNavigate();
  const [searchParams] = useSearchParams();
  const { setBacktestRun, setActiveTraceSource, strategyId, appendConsoleEntry } = ctx;

  const numericRunId = runId ? Number(runId) : 0;
  const { data: run, isLoading } = useBacktest(numericRunId);

  const [monteCarlo, setMonteCarlo] = useState<MonteCarloSummary | null>(null);
  const [mcLoading, setMcLoading] = useState(false);
  const [mcError, setMcError] = useState<string | null>(null);
  const [activeTab, setActiveTab] = useState<'analytics' | 'report'>('analytics');
  // Launching backtests / Monte Carlo needs `backtest` (auth-02 §4).
  const canBacktest = useAuth().can('backtest');

  useEffect(() => {
    setActiveTraceSource('backtest');
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  useEffect(() => {
    setBacktestRun(run || null);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [run]);

  useEffect(() => {
    if (!numericRunId) return;
    api
      .getMonteCarlo(numericRunId)
      .then((mc) => setMonteCarlo(mc))
      .catch(() => {});
  }, [numericRunId]);

  useEffect(() => {
    if (run?.execution_trace && run.execution_trace.length > 0) {
      // Console log entries for a selected run's own execution trace -
      // last-cycle-only, same volume-shaping rule as Editor/REPL panes.
      const lastRecord = run.execution_trace[run.execution_trace.length - 1];
      lastRecord?.log?.forEach((entry) =>
        appendConsoleEntry({ source: 'backtest', kind: 'debug_log', label: entry.label, message: String(entry.value) })
      );
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [run?.id]);

  const handleRunMonteCarlo = async () => {
    if (!numericRunId) return;
    setMcLoading(true);
    setMcError(null);
    try {
      const res = await api.runMonteCarlo(numericRunId, 1000);
      setMonteCarlo(res);
    } catch (err: any) {
      setMcError(apiErrorMessage(err, t('backtest.mcFailed')));
    } finally {
      setMcLoading(false);
    }
  };

  const drawdownPoints: DrawdownPoint[] = useMemo(() => {
    if (!run || !run.equity_curve || run.equity_curve.length === 0) return [];
    let peak = run.equity_curve[0].value;
    return run.equity_curve.map((pt) => {
      if (pt.value > peak) peak = pt.value;
      const dd = peak > 0 ? ((pt.value - peak) / peak) * 100 : 0;
      return { time: pt.time, drawdownPct: dd };
    });
  }, [run]);

  const handleExportCSV = () => {
    if (!run || !run.trade_log || !Array.isArray(run.trade_log)) return;
    const headers = [
      t('backtest.csvEntryTime'),
      t('backtest.csvExitTime'),
      t('backtest.csvEntryPrice'),
      t('backtest.csvExitPrice'),
      t('backtest.csvQuantity'),
      t('backtest.csvProfit'),
      t('backtest.csvExitReason'),
    ];
    const rows = run.trade_log.map((tr) => [
      tr.entry_time || '',
      tr.exit_time || '',
      tr.entry_price || '',
      tr.exit_price || '',
      tr.quantity || '',
      tr.profit || '',
      `"${(tr.exit_reason || '').replace(/"/g, '""')}"`,
    ]);
    const csvContent = [headers.join(','), ...rows.map((r) => r.join(','))].join('\n');
    const blob = new Blob([csvContent], { type: 'text/csv;charset=utf-8;' });
    const url = URL.createObjectURL(blob);
    const link = document.createElement('a');
    link.href = url;
    link.setAttribute('download', `backtest_${run.id}_tradelog.csv`);
    document.body.appendChild(link);
    link.click();
    document.body.removeChild(link);
  };

  if (!runId) {
    // Launching a backtest for THIS strategy used to mean leaving the
    // Workbench for a standalone /backtest page (frontend-01's original
    // "link out" resolution) - a page-per-object detour both TradingView
    // and MetaTrader avoid (one workspace, tabs for every action on the
    // open object). Embedded here instead; /backtest is now a pure
    // cross-strategy run history browser (BacktestRuns.tsx).
    if (strategyId == null) {
      return (
        <div className="p-8 text-center text-xs text-muted-foreground">
          {t('backtest.saveFirst')}
        </div>
      );
    }
    if (!canBacktest) {
      return (
        <div className="p-8 text-center text-xs text-muted-foreground" data-testid="backtest-no-permission">
          {t('backtest.noPermission')}
        </div>
      );
    }
    return (
      <Card>
        <CardHeader title={t('backtest.launchTitle')} subtitle={t('backtest.launchSubtitle')} />
        <BacktestLaunchForm
          strategyId={strategyId}
          initialSymbol={searchParams.get('symbol') || undefined}
          onLaunched={(newRunId) => navigate(`/strategies/${strategyId}/edit/backtest/${newRunId}`)}
        />
      </Card>
    );
  }

  if (isLoading) {
    return <LoadingScreen message={t('backtest.loadingRun', { id: runId })} />;
  }

  if (!run) {
    return (
      <div className="p-8 text-center text-xs text-destructive bg-destructive/15 border border-destructive/40 rounded-lg">
        {t('backtest.notFound', { id: runId })}
      </div>
    );
  }

  const isReturnPositive = run.total_return_pct >= 0;

  return (
    <div className="space-y-6">
      {/* Was md:flex-row - a viewport-width breakpoint that fires regardless
          of this pane's actual (narrow) container width once squeezed into
          WorkbenchShell's side panel. Always-stacked, tab labels shortened
          to fit. */}
      <div className="flex flex-col gap-3">
        <div>
          <div className="flex flex-wrap items-center gap-2 mb-1">
            <h2 className="text-lg font-bold text-foreground font-mono">
              {t('backtest.runTitle', { id: run.id, symbol: run.symbol })}
            </h2>
            <StatusBadge status={run.passed ? 'passed' : 'failed'} />
            {run.market_type === 'futures' && (
              <span className="inline-flex items-center px-1.5 py-0.5 rounded text-[10px] font-bold uppercase border bg-amber-500/15 text-amber-500 border-amber-500/30">
                {t('settings.optFutures').toUpperCase()}
              </span>
            )}
            {typeof run.leverage === 'number' && run.leverage > 1 && (
              <span className="inline-flex items-center px-1.5 py-0.5 rounded text-[10px] font-bold uppercase border bg-amber-500/15 text-amber-500 border-amber-500/30">
                {run.leverage}x
              </span>
            )}
            {run.is_walk_forward && (
              <span className="inline-flex items-center px-1.5 py-0.5 rounded text-[10px] font-semibold uppercase border bg-accent text-accent-foreground border-border">
                {t('backtest.walkForward')}
              </span>
            )}
          </div>
          <p className="text-xs text-muted-foreground">
            {t('backtest.strategyRef', { id: run.strategy_id })}
            {run.strategy_name ? ` — ${run.strategy_name}` : ''}
          </p>
          <p className="text-xs text-muted-foreground">
            {formatUtcDay(run.start_date)} — {formatUtcDay(run.end_date)}
          </p>
        </div>

        <div className="bg-card/20 p-1 rounded-lg border border-border/30 flex items-center gap-1 w-fit">
          <button
            onClick={() => setActiveTab('analytics')}
            className={`px-3 py-1.5 rounded-md text-xs font-semibold ${
              activeTab === 'analytics' ? 'bg-secondary text-white shadow' : 'text-muted-foreground hover:text-foreground'
            }`}
          >
            {t('backtest.tabAnalytics')}
          </button>
          <button
            onClick={() => setActiveTab('report')}
            className={`px-3 py-1.5 rounded-md text-xs font-semibold flex items-center gap-1.5 ${
              activeTab === 'report' ? 'bg-secondary text-white shadow' : 'text-muted-foreground hover:text-foreground'
            }`}
          >
            <FileText className="w-3.5 h-3.5" />
            <span>{t('backtest.tabReport')}</span>
          </button>
        </div>
      </div>

      {/* Was `.grid-4` - a dead class (no CSS rule ever defined it, same
          issue as `.btn`/`.badge`/`.table` elsewhere in this pane), so these
          4 metric cards rendered in normal block flow with zero grid
          layout. 2 columns fits the narrow side-panel width this pane
          renders in now (see WorkbenchShell). */}
      <div className="grid grid-cols-2 gap-3">
        <MetricCard
          title={t('backtest.totalReturn')}
          value={formatPct(run.total_return_pct, 2, { signed: true })}
          isPositive={isReturnPositive}
          subtitle={t('backtest.tradesExecuted', { count: run.total_trades })}
          icon={<TrendingUp className="w-4 h-4 text-success" />}
        />
        <MetricCard
          title={t('backtest.sharpe')}
          value={formatNumber(run.sharpe, { digits: 2 })}
          subtitle={run.sharpe >= 1.5 ? t('backtest.sharpeStrong') : t('backtest.sharpeModerate')}
          icon={<Activity className="w-4 h-4 text-foreground" />}
        />
        <MetricCard
          title={t('backtest.maxDrawdown')}
          value={formatPct(run.max_drawdown_pct)}
          isPositive={false}
          subtitle={t('backtest.peakToTrough')}
          icon={<AlertTriangle className="w-4 h-4 text-destructive" />}
        />
        <MetricCard
          title={t('backtest.winRatePf')}
          value={formatPct(run.win_rate_pct, 1)}
          subtitle={t('backtest.profitFactor', { value: typeof run.profit_factor === 'number' ? formatNumber(run.profit_factor, { maxDigits: 2 }) : '∞' })}
          icon={<Percent className="w-4 h-4 text-warning" />}
        />
      </div>

      {/* Futures Summary Metrics */}
      {(run.market_type === 'futures' ||
        (typeof run.leverage === 'number' && run.leverage > 1) ||
        (typeof run.liquidations === 'number' && run.liquidations > 0) ||
        (run.total_funding_paid !== undefined && run.total_funding_paid !== 0)) && (
        <Card className="p-3 bg-card/40 border-border">
          <div className="text-xs font-bold uppercase tracking-wider text-amber-500 mb-2.5 flex items-center gap-1.5">
            <Shield className="w-3.5 h-3.5" />
            <span>{t('backtest.futuresSummary')}</span>
          </div>
          <div className="grid grid-cols-2 sm:grid-cols-5 gap-3">
            <div>
              <span className="text-[10px] text-muted-foreground uppercase block font-semibold">
                {t('backtest.marketTypeLabel')}
              </span>
              <span className="text-xs font-bold text-foreground">
                {run.market_type ? run.market_type.toUpperCase() : 'FUTURES'}
              </span>
            </div>
            <div>
              <span className="text-[10px] text-muted-foreground uppercase block font-semibold">
                {t('backtest.leverageLabel')}
              </span>
              <span className="text-xs font-bold text-amber-500 font-mono">
                {run.leverage ? `${run.leverage}x` : '1x'}{run.margin_type ? ` (${run.margin_type})` : ''}
              </span>
            </div>
            <div>
              <span className="text-[10px] text-muted-foreground uppercase block font-semibold">
                {t('backtest.liquidations')}
              </span>
              <span
                className={`text-xs font-bold font-mono ${
                  (run.liquidations || 0) > 0 ? 'text-destructive' : 'text-foreground'
                }`}
              >
                {run.liquidations || 0}
              </span>
            </div>
            <div>
              <span className="text-[10px] text-muted-foreground uppercase block font-semibold">
                {t('backtest.fundingPaid')}
              </span>
              <span className="text-xs font-bold font-mono text-foreground">
                {formatUsd(run.total_funding_paid || 0, { signed: true, digits: 2 })}
              </span>
            </div>
            <div>
              <span className="text-[10px] text-muted-foreground uppercase block font-semibold">
                {t('backtest.totalFees')}
              </span>
              <span className="text-xs font-bold font-mono text-foreground">
                {formatUsd(run.total_fees_paid || 0, { digits: 2 })}
              </span>
            </div>
          </div>
        </Card>
      )}

      {activeTab === 'report' ? (
        <Card className="p-0 overflow-hidden">
          <div className="p-3 bg-card/20 border-b border-border/30 flex items-center justify-between">
            <span className="text-xs font-semibold text-muted-foreground">{t('backtest.htmlReport')}</span>
            <a
              href={api.getReportUrl(run.id)}
              target="_blank"
              rel="noopener noreferrer"
              className="text-xs text-foreground hover:text-foreground flex items-center gap-1 font-medium"
            >
              <span>{t('backtest.openNewTab')}</span>
              <ExternalLink className="w-3 h-3" />
            </a>
          </div>
          <iframe
            src={api.getReportUrl(run.id)}
            title={t('backtest.reportFrame', { id: run.id })}
            className="w-full h-[800px] border-none bg-background"
          />
        </Card>
      ) : (
        <div className="space-y-6">
          {/* Was lg:grid-cols-2 - a viewport-width breakpoint, but this pane
              only renders inside WorkbenchShell's narrow left panel (see
              App.tsx routes), where that breakpoint fires off the window's
              width regardless of how narrow this container actually is. */}
          <div className="grid grid-cols-1 gap-6">
            {run.institutional_metrics && (
              <CollapsibleSection
                id="workbench.backtest.institutional"
                title={t('backtest.institutionalTitle')}
                subtitle={t('backtest.institutionalSubtitle')}
                defaultOpen
              >
                <div className="space-y-4 font-mono text-xs">
                  <div className="grid grid-cols-2 sm:grid-cols-3 gap-3">
                    <div className="p-2.5 rounded bg-background/50 border border-border/50">
                      <span className="text-[10px] text-muted-foreground uppercase block">{t('backtest.mtmWickDd')}</span>
                      <span className="font-bold text-destructive">
                        {formatPct(run.institutional_metrics.mtm_max_drawdown_pct)} / {formatPct(run.institutional_metrics.wick_max_drawdown_pct)}
                      </span>
                      <span className="text-[10px] text-muted-foreground block">
                        {t('backtest.closedDdNote', { value: formatPct(run.institutional_metrics.closed_max_drawdown_pct) })}
                      </span>
                    </div>
                    <div className="p-2.5 rounded bg-background/50 border border-border/50">
                      <span className="text-[10px] text-muted-foreground uppercase block">{t('backtest.worstMarginMae')}</span>
                      <span
                        className={`font-bold ${
                          run.institutional_metrics.worst_margin_mae_pct >= 75
                            ? 'text-destructive'
                            : run.institutional_metrics.worst_margin_mae_pct >= 50
                              ? 'text-amber-500'
                              : 'text-foreground'
                        }`}
                      >
                        {formatPct(run.institutional_metrics.worst_margin_mae_pct)}
                      </span>
                      <span className="text-[10px] text-muted-foreground block">
                        {t('backtest.avgMaeMfe', {
                          mae: formatPct(run.institutional_metrics.mae_mfe.avg_mae_pct),
                          mfe: formatPct(run.institutional_metrics.mae_mfe.avg_mfe_pct),
                        })}
                      </span>
                    </div>
                    <div className="p-2.5 rounded bg-background/50 border border-border/50">
                      <span className="text-[10px] text-muted-foreground uppercase block">{t('backtest.sortinoCalmar')}</span>
                      <span className="font-bold text-foreground">
                        {formatNumber(run.institutional_metrics.sortino_ratio, { digits: 2 })} / {formatNumber(run.institutional_metrics.calmar_ratio, { digits: 2 })}
                      </span>
                      <span className="text-[10px] text-muted-foreground block">
                        {t('backtest.omegaUlcer', {
                          omega: formatNumber(run.institutional_metrics.omega_ratio, { digits: 2 }),
                          ulcer: formatNumber(run.institutional_metrics.ulcer_index, { digits: 2 }),
                        })}
                      </span>
                    </div>
                    <div className="p-2.5 rounded bg-background/50 border border-border/50">
                      <span className="text-[10px] text-muted-foreground uppercase block">{t('backtest.varCvar95')}</span>
                      <span className="font-bold text-destructive">
                        {formatPct(run.institutional_metrics.var_95_pct)} / {formatPct(run.institutional_metrics.cvar_95_pct)}
                      </span>
                      <span className="text-[10px] text-muted-foreground block">
                        {t('backtest.psrDsr', {
                          psr: formatPct(run.institutional_metrics.psr * 100, 0),
                          dsr: formatPct(run.institutional_metrics.dsr * 100, 0),
                        })}
                      </span>
                    </div>
                    <div className="p-2.5 rounded bg-background/50 border border-border/50">
                      <span className="text-[10px] text-muted-foreground uppercase block">{t('backtest.vsBuyAndHold')}</span>
                      <span className={`font-bold ${run.institutional_metrics.excess_return_pct >= 0 ? 'text-success' : 'text-destructive'}`}>
                        {formatPct(run.institutional_metrics.excess_return_pct, 2, { signed: true })}
                      </span>
                      <span className="text-[10px] text-muted-foreground block">
                        {t('backtest.benchmarkBeta', {
                          bh: formatPct(run.institutional_metrics.benchmark_return_pct, 1, { signed: true }),
                          beta: formatNumber(run.institutional_metrics.beta, { digits: 2 }),
                        })}
                      </span>
                    </div>
                    <div className="p-2.5 rounded bg-background/50 border border-border/50">
                      <span className="text-[10px] text-muted-foreground uppercase block">{t('backtest.costEdgeTitle')}</span>
                      <span className={`font-bold ${run.institutional_metrics.net_expectancy_usd >= 0 ? 'text-success' : 'text-destructive'}`}>
                        {formatUsd(run.institutional_metrics.net_expectancy_usd, { signed: true, digits: 2 })}
                      </span>
                      <span className="text-[10px] text-muted-foreground block">
                        {t('backtest.grossToNetWr', {
                          gross: formatPct(run.institutional_metrics.gross_win_rate_pct, 1),
                          net: formatPct(run.win_rate_pct, 1),
                        })}
                      </span>
                    </div>
                  </div>

                  {run.institutional_metrics.exit_breakdown && run.institutional_metrics.exit_breakdown.length > 0 && (
                    <div>
                      <div className="text-[10px] font-semibold uppercase tracking-wider text-muted-foreground mb-1.5">
                        {t('backtest.exitBreakdownTitle')}
                      </div>
                      <div className="overflow-auto rounded border border-border/50">
                        <table className="w-full text-[11px] border-collapse">
                          <thead className="bg-card/50 text-muted-foreground">
                            <tr>
                              <th className="px-2 py-1 text-left font-semibold">{t('backtest.colCategory')}</th>
                              <th className="px-2 py-1 text-right font-semibold">{t('backtest.colCount')}</th>
                              <th className="px-2 py-1 text-right font-semibold">{t('backtest.colWinRate')}</th>
                              <th className="px-2 py-1 text-right font-semibold">{t('backtest.colAvgPnl')}</th>
                              <th className="px-2 py-1 text-right font-semibold">{t('backtest.colNetPnl')}</th>
                            </tr>
                          </thead>
                          <tbody>
                            {run.institutional_metrics.exit_breakdown.map((b) => (
                              <tr key={b.key} className="border-t border-border/40">
                                <td className="px-2 py-1 text-foreground">{b.key}</td>
                                <td className="px-2 py-1 text-right">{b.trades}</td>
                                <td className="px-2 py-1 text-right">{formatPct(b.win_rate_pct, 1)}</td>
                                <td className={`px-2 py-1 text-right ${b.avg_pnl >= 0 ? 'text-success' : 'text-destructive'}`}>
                                  {formatUsd(b.avg_pnl, { signed: true, digits: 2 })}
                                </td>
                                <td className={`px-2 py-1 text-right font-semibold ${b.net_pnl >= 0 ? 'text-success' : 'text-destructive'}`}>
                                  {formatUsd(b.net_pnl, { signed: true, digits: 2 })}
                                </td>
                              </tr>
                            ))}
                          </tbody>
                        </table>
                      </div>
                    </div>
                  )}

                  {run.institutional_metrics.session_breakdown && run.institutional_metrics.session_breakdown.length > 0 && (
                    <div>
                      <div className="text-[10px] font-semibold uppercase tracking-wider text-muted-foreground mb-1.5">
                        {t('backtest.sessionBreakdownTitle')}
                      </div>
                      <div className="overflow-auto rounded border border-border/50">
                        <table className="w-full text-[11px] border-collapse">
                          <thead className="bg-card/50 text-muted-foreground">
                            <tr>
                              <th className="px-2 py-1 text-left font-semibold">{t('backtest.colCategory')}</th>
                              <th className="px-2 py-1 text-right font-semibold">{t('backtest.colCount')}</th>
                              <th className="px-2 py-1 text-right font-semibold">{t('backtest.colWinRate')}</th>
                              <th className="px-2 py-1 text-right font-semibold">{t('backtest.colAvgPnl')}</th>
                              <th className="px-2 py-1 text-right font-semibold">{t('backtest.colNetPnl')}</th>
                            </tr>
                          </thead>
                          <tbody>
                            {run.institutional_metrics.session_breakdown.map((b) => (
                              <tr key={b.key} className="border-t border-border/40">
                                <td className="px-2 py-1 text-foreground">{b.key}</td>
                                <td className="px-2 py-1 text-right">{b.trades}</td>
                                <td className="px-2 py-1 text-right">{formatPct(b.win_rate_pct, 1)}</td>
                                <td className={`px-2 py-1 text-right ${b.avg_pnl >= 0 ? 'text-success' : 'text-destructive'}`}>
                                  {formatUsd(b.avg_pnl, { signed: true, digits: 2 })}
                                </td>
                                <td className={`px-2 py-1 text-right font-semibold ${b.net_pnl >= 0 ? 'text-success' : 'text-destructive'}`}>
                                  {formatUsd(b.net_pnl, { signed: true, digits: 2 })}
                                </td>
                              </tr>
                            ))}
                          </tbody>
                        </table>
                      </div>
                    </div>
                  )}
                </div>
              </CollapsibleSection>
            )}
            <CollapsibleSection id="workbench.backtest.equity" title={t('backtest.equityCurve')} defaultOpen>
              <EquityCurveChart points={run.equity_curve || []} height={260} />
            </CollapsibleSection>
            <CollapsibleSection id="workbench.backtest.drawdown" title={t('backtest.underwater')} defaultOpen>
              <DrawdownChart points={drawdownPoints} height={260} />
            </CollapsibleSection>
          </div>

          <CollapsibleSection
            id="workbench.backtest.montecarlo"
            title={t('backtest.monteCarlo')}
            subtitle={t('backtest.iterations', { count: formatNumber(1000) })}
            defaultOpen
            action={
              canBacktest && (
              <button
                onClick={handleRunMonteCarlo}
                disabled={mcLoading}
                className="bg-card/40 hover:bg-secondary/40 text-foreground rounded border border-border/40 text-xs flex items-center gap-1.5 px-2.5 py-1"
              >
                <Dices className="w-3.5 h-3.5 text-foreground" />
                <span>{mcLoading ? t('backtest.simulating') : t('backtest.runMonteCarlo')}</span>
              </button>
              )
            }
          >
            {mcError && (
              <div className="mb-4 p-3 bg-destructive/15 border border-destructive/40 text-destructive text-xs rounded">{mcError}</div>
            )}
            {monteCarlo ? (
              <MonteCarloDistribution
                totalReturn={monteCarlo.total_return_distribution}
                sharpe={monteCarlo.sharpe_distribution}
                maxDrawdown={monteCarlo.max_drawdown_distribution}
                iterations={monteCarlo.iterations}
                riskOfRuin20Pct={monteCarlo.risk_of_ruin_20_pct}
                riskOfRuin30Pct={monteCarlo.risk_of_ruin_30_pct}
                riskOfRuin50Pct={monteCarlo.risk_of_ruin_50_pct}
                costStress2xReturnPct={monteCarlo.cost_stress_2x_return_pct}
                costStress2xProfitFactor={monteCarlo.cost_stress_2x_profit_factor}
              />
            ) : (
              <div className="p-8 text-center text-xs text-muted-foreground bg-background/40 rounded-lg">
                {t('backtest.mcHint', { count: formatNumber(1000) })}
              </div>
            )}
          </CollapsibleSection>

          <CollapsibleSection
            id="workbench.backtest.tradeLog"
            title={t('backtest.tradeLog')}
            subtitle={`(${run.trade_log && Array.isArray(run.trade_log) ? run.trade_log.length : 0})`}
            defaultOpen
            action={
              run.trade_log && Array.isArray(run.trade_log) && run.trade_log.length > 0 ? (
                <button
                  onClick={handleExportCSV}
                  className="bg-card/40 hover:bg-secondary/40 text-foreground rounded border border-border/40 text-xs flex items-center gap-1.5 px-2.5 py-1"
                >
                  <Download className="w-3.5 h-3.5" />
                  <span>{t('backtest.exportCsv')}</span>
                </button>
              ) : undefined
            }
          >
            {!run.trade_log || !Array.isArray(run.trade_log) || run.trade_log.length === 0 ? (
              <div className="p-8 text-center text-xs text-muted-foreground bg-background/40 rounded-lg">
                {t('backtest.noTrades')}
              </div>
            ) : (
              // `.table`/`.table-container` were dead classes (see the
              // `.btn`/`.badge`/`.grid-4` note above) - this rendered as a
              // bare unstyled HTML table with wrapping cells, which is what
              // made it look broken squeezed into the narrow side panel.
              // Real Tailwind now: whitespace-nowrap cells + horizontal
              // scroll instead of wrapping, compact abbreviated headers, and
              // a shorter timestamp format so the column doesn't dominate.
              <div className="max-h-96 overflow-auto rounded border border-border/60">
                <table className="w-full text-xs border-collapse">
                  <thead className="sticky top-0 bg-card/60">
                    <tr>
                      <th className="px-2 py-1.5 text-left text-foreground uppercase text-[10px] font-semibold whitespace-nowrap">
                        {t('backtest.colEntry')}
                      </th>
                      <th className="px-2 py-1.5 text-left text-foreground uppercase text-[10px] font-semibold whitespace-nowrap">
                        {t('backtest.colExit')}
                      </th>
                      <th className="px-2 py-1.5 text-right text-foreground uppercase text-[10px] font-semibold whitespace-nowrap">
                        {t('backtest.colEntryPrice')}
                      </th>
                      <th className="px-2 py-1.5 text-right text-foreground uppercase text-[10px] font-semibold whitespace-nowrap">
                        {t('backtest.colExitPrice')}
                      </th>
                      <th className="px-2 py-1.5 text-right text-foreground uppercase text-[10px] font-semibold whitespace-nowrap">
                        {t('backtest.colQty')}
                      </th>
                      <th className="px-2 py-1.5 text-right text-foreground uppercase text-[10px] font-semibold whitespace-nowrap">
                        {t('backtest.colMaeMfe')}
                      </th>
                      <th className="px-2 py-1.5 text-right text-foreground uppercase text-[10px] font-semibold whitespace-nowrap">
                        {t('backtest.colProfit')}
                      </th>
                      <th className="px-2 py-1.5 text-left text-foreground uppercase text-[10px] font-semibold whitespace-nowrap">
                        {t('backtest.colReason')}
                      </th>
                    </tr>
                  </thead>
                  <tbody>
                    {run.trade_log.map((trade, idx) => {
                      const isProfit = (trade.profit || 0) >= 0;
                      const formatTs = (ts: string) =>
                        ts
                          ? formatDateTime(ts)
                          : '—';
                      return (
                        <tr key={idx} className="border-t border-border/40 hover:bg-card/10">
                          <td className="px-2 py-1.5 text-muted-foreground font-mono whitespace-nowrap">
                            <div className="flex items-center gap-1">
                              {trade.position_side && (
                                <span
                                  className={`inline-flex items-center px-1 py-0.2 rounded text-[9px] font-bold uppercase ${
                                    trade.position_side === 'SHORT'
                                      ? 'bg-rose-500/15 text-rose-500 border border-rose-500/30'
                                      : 'bg-emerald-500/15 text-emerald-500 border border-emerald-500/30'
                                  }`}
                                >
                                  {trade.position_side}
                                </span>
                              )}
                              <span>{formatTs(trade.entry_time)}</span>
                            </div>
                          </td>
                          <td className="px-2 py-1.5 text-muted-foreground font-mono whitespace-nowrap">
                            {formatTs(trade.exit_time)}
                          </td>
                          <td className="px-2 py-1.5 font-mono text-right whitespace-nowrap">
                            <div>${formatNumber(Number(trade.entry_price || 0), { digits: 2 })}</div>
                            {typeof trade.liquidation_price === 'number' && trade.liquidation_price > 0 && (
                              <div className="text-[10px] text-destructive font-mono">
                                Liq: ${formatNumber(trade.liquidation_price, { digits: 2 })}
                              </div>
                            )}
                          </td>
                          <td className="px-2 py-1.5 font-mono text-right whitespace-nowrap">
                            ${formatNumber(Number(trade.exit_price || 0), { digits: 2 })}
                          </td>
                          <td className="px-2 py-1.5 font-mono text-right whitespace-nowrap">
                            <div>{formatNumber(Number(trade.quantity || 0), { digits: 4 })}</div>
                            {typeof trade.leverage === 'number' && trade.leverage > 1 && (
                              <div className="text-[10px] text-amber-500 font-mono">
                                {trade.leverage}x
                              </div>
                            )}
                          </td>
                          <td className="px-2 py-1.5 font-mono text-right whitespace-nowrap">
                            {typeof trade.mae_pct === 'number' || typeof trade.mfe_pct === 'number' ? (
                              <div>
                                <span className="text-destructive">-{formatNumber(trade.mae_pct || 0, { digits: 2 })}%</span>
                                <span className="text-muted-foreground"> / </span>
                                <span className="text-success">+{formatNumber(trade.mfe_pct || 0, { digits: 2 })}%</span>
                                {typeof trade.margin_mae_pct === 'number' && trade.margin_mae_pct > 0 && typeof trade.leverage === 'number' && trade.leverage > 1 && (
                                  <div className="text-[10px] text-amber-500">
                                    ROE -{formatNumber(trade.margin_mae_pct, { digits: 1 })}%
                                  </div>
                                )}
                              </div>
                            ) : (
                              '—'
                            )}
                          </td>
                          <td className="px-2 py-1.5 font-mono text-right whitespace-nowrap">
                            {trade.profit !== undefined ? (
                              <div>
                                <span className={`font-semibold ${isProfit ? 'text-success' : 'text-destructive'}`}>
                                  {formatUsd(Number(trade.profit), { signed: true, digits: 2 })}
                                </span>
                                {typeof trade.funding_paid === 'number' && trade.funding_paid !== 0 && (
                                  <div className="text-[10px] text-muted-foreground">
                                    Fund: {formatUsd(trade.funding_paid, { signed: true, digits: 2 })}
                                  </div>
                                )}
                              </div>
                            ) : (
                              '—'
                            )}
                          </td>
                          <td className="px-2 py-1.5 text-muted-foreground max-w-[200px] truncate" title={trade.exit_reason || ''}>
                            {trade.exit_reason === 'liquidation' ? (
                              <span className="inline-flex items-center px-1.5 py-0.5 rounded text-[10px] font-bold uppercase tracking-wider bg-destructive text-destructive-foreground animate-pulse">
                                {t.enum('exitReason', 'liquidation').toUpperCase()}
                              </span>
                            ) : trade.exit_reason ? (
                              t.enum('exitReason', trade.exit_reason)
                            ) : (
                              '—'
                            )}
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            )}
          </CollapsibleSection>
        </div>
      )}
    </div>
  );
}
