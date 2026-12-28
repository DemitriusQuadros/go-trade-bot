import React from 'react';
import { MonteCarloDistributionStats } from '@/api/types';
import { formatNumber } from '@/lib/format';
import { useT } from '@/i18n';

interface MonteCarloDistributionProps {
  totalReturn: MonteCarloDistributionStats;
  sharpe: MonteCarloDistributionStats;
  maxDrawdown: MonteCarloDistributionStats;
  iterations: number;
  riskOfRuin20Pct?: number;
  riskOfRuin30Pct?: number;
  riskOfRuin50Pct?: number;
  costStress2xReturnPct?: number;
  costStress2xProfitFactor?: number;
}

// Was built against a histogram (bin/count) shape the backend has never
// actually produced - RunMonteCarlo (app/engine/montecarlo.go) reorders
// the trade log N times and reports percentile summary stats per metric,
// not per-iteration raw values, so a bar histogram was never renderable
// from what /backtest/{id}/montecarlo actually returns (the API call
// itself succeeded every time; nothing ever reached the screen). A range
// bar - Min/Max as the track ends, a shaded P5-P95 band, ticks at Median
// and Mean - is what this data can actually support, and it's a more
// standard way to show a percentile spread than a fabricated histogram
// would have been anyway.
export function MonteCarloDistribution({
  totalReturn,
  sharpe,
  maxDrawdown,
  iterations,
  riskOfRuin20Pct,
  riskOfRuin30Pct,
  riskOfRuin50Pct,
  costStress2xReturnPct,
  costStress2xProfitFactor,
}: MonteCarloDistributionProps) {
  const t = useT();
  const hasStress =
    typeof riskOfRuin20Pct === 'number' ||
    typeof costStress2xReturnPct === 'number';

  return (
    <div className="w-full flex flex-col gap-5 font-mono">
      <div className="text-[11px] text-muted-foreground">
        {t('charts.mcIntro', { count: formatNumber(iterations, { digits: 0 }) })}
      </div>
      <RangeMetric label={t('charts.totalReturn')} unit="%" stats={totalReturn} invert={false} />
      <RangeMetric label={t('charts.sharpeRatio')} unit="" stats={sharpe} invert={false} />
      <RangeMetric label={t('charts.maxDrawdown')} unit="%" stats={maxDrawdown} invert />
      {hasStress && (
        <div className="grid grid-cols-2 sm:grid-cols-4 gap-3 pt-3 border-t border-border/50 text-xs">
          <div>
            <span className="text-[10px] uppercase text-muted-foreground block">{t('charts.mcRor20')}</span>
            <span className={`font-bold ${(riskOfRuin20Pct || 0) > 10 ? 'text-destructive' : 'text-foreground'}`}>
              {formatNumber(riskOfRuin20Pct || 0, { digits: 1 })}%
            </span>
          </div>
          <div>
            <span className="text-[10px] uppercase text-muted-foreground block">{t('charts.mcRor30')}</span>
            <span className={`font-bold ${(riskOfRuin30Pct || 0) > 5 ? 'text-destructive' : 'text-foreground'}`}>
              {formatNumber(riskOfRuin30Pct || 0, { digits: 1 })}%
            </span>
          </div>
          <div>
            <span className="text-[10px] uppercase text-muted-foreground block">{t('charts.mcRor50')}</span>
            <span className={`font-bold ${(riskOfRuin50Pct || 0) > 1 ? 'text-destructive' : 'text-foreground'}`}>
              {formatNumber(riskOfRuin50Pct || 0, { digits: 1 })}%
            </span>
          </div>
          <div>
            <span className="text-[10px] uppercase text-muted-foreground block">{t('charts.mcCostStress2x')}</span>
            <span className={`font-bold ${(costStress2xReturnPct || 0) >= 0 ? 'text-success' : 'text-destructive'}`}>
              {formatNumber(costStress2xReturnPct || 0, { digits: 2 })}%{' '}
              <span className="text-[10px] font-normal text-muted-foreground">
                (PF {formatNumber(costStress2xProfitFactor || 0, { digits: 2 })})
              </span>
            </span>
          </div>
        </div>
      )}
    </div>
  );
}

// invert: for Max Drawdown, smaller is better - the "good" end of the
// track is the left (Min) side instead of the right, so the mean/median
// color-coding flips accordingly (a value near this metric's Min is good).
function RangeMetric({
  label,
  unit,
  stats,
  invert,
}: {
  label: string;
  unit: string;
  stats: MonteCarloDistributionStats;
  invert: boolean;
}) {
  const t = useT();
  const span = stats.Max - stats.Min || 1;
  const pct = (v: number) => ((v - stats.Min) / span) * 100;
  const fmt = (v: number) => `${formatNumber(v, { digits: 2 })}${unit}`;

  const meanIsGood = invert ? stats.Mean <= (stats.Min + stats.Max) / 2 : stats.Mean >= 0;

  return (
    <div className="space-y-2">
      <div className="flex items-baseline justify-between">
        <span className="text-[11px] uppercase tracking-wide text-muted-foreground">{label}</span>
        <span className={`text-sm font-bold ${meanIsGood ? 'text-success' : 'text-destructive'}`}>
          {fmt(stats.Mean)} <span className="text-muted-foreground font-normal text-[10px]">{t('charts.mean')}</span>
        </span>
      </div>

      <div className="relative h-2.5 rounded-full bg-secondary">
        {/* P5-P95 band */}
        <div
          className="absolute inset-y-0 rounded-full bg-primary/30"
          style={{ left: `${pct(stats.P5)}%`, width: `${Math.max(pct(stats.P95) - pct(stats.P5), 1)}%` }}
        />
        {/* Median tick */}
        <div
          className="absolute top-1/2 -translate-y-1/2 -translate-x-1/2 w-0.5 h-4 bg-foreground rounded-full"
          style={{ left: `${pct(stats.Median)}%` }}
          title={t('charts.medianValue', { value: fmt(stats.Median) })}
        />
        {/* Mean marker */}
        <div
          className={`absolute top-1/2 -translate-y-1/2 -translate-x-1/2 w-2 h-2 rounded-full ring-2 ring-background ${
            meanIsGood ? 'bg-success' : 'bg-destructive'
          }`}
          style={{ left: `${pct(stats.Mean)}%` }}
          title={t('charts.meanValue', { value: fmt(stats.Mean) })}
        />
      </div>

      <div className="flex items-center justify-between text-[10px] text-muted-foreground">
        <span>{t('charts.min', { value: fmt(stats.Min) })}</span>
        <span>P5 {fmt(stats.P5)}</span>
        <span>{t('charts.median', { value: fmt(stats.Median) })}</span>
        <span>P95 {fmt(stats.P95)}</span>
        <span>{t('charts.max', { value: fmt(stats.Max) })}</span>
      </div>
    </div>
  );
}
