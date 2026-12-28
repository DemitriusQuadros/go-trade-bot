package metrics_provider

import (
	"math"
	"sort"
	"time"
)

const (
	// DefaultRiskFreeRateAnnual is used for CalendarSharpe / Sortino / Alpha
	// when a caller leaves RiskFreeRateAnnual unset in DetailedComputeInput.
	DefaultRiskFreeRateAnnual = 0.045
	// maxFiniteRatio caps ratios like Omega/Calmar/Sortino when denominator is 0
	// so metrics always serialize safely to JSON (no +Inf/NaN except ProfitFactor).
	maxFiniteRatio = 99.99
	// eulerMascheroni gamma for Bailey & Lopez de Prado DSR expected max Sharpe.
	eulerMascheroni = 0.5772156649015329
)

// ComputeDetailed computes the full institutional BacktestMetrics suite,
// combining closed trade logs with optional bar-by-bar Mark-to-Market equity,
// intra-bar wick drawdown, leverage MAE/MFE, and Buy-and-Hold benchmark series.
func (a *CinarMetricsAdapter) ComputeDetailed(in DetailedComputeInput) BacktestMetrics {
	startingBalance := in.StartingBalance
	if startingBalance <= 0 {
		startingBalance = 1000.0
	}
	numTrials := in.NumTrials
	if numTrials <= 0 {
		numTrials = 1
	}
	rfAnnual := in.RiskFreeRateAnnual
	if rfAnnual < 0 {
		rfAnnual = 0
	}

	m := a.Compute(in.Trades, startingBalance, in.PeriodsPerYear)
	m.NumTrials = numTrials
	m.ClosedMaxDrawdownPct = m.MaxDrawdownPct

	// Enrich with MtM series if provided.
	if in.MtM != nil {
		m.MtMMaxDrawdownPct = sanitizeFinite(in.MtM.MtMMaxDrawdownPct)
		m.WickMaxDrawdownPct = sanitizeFinite(in.MtM.WickMaxDrawdownPct)
		m.MaxDrawdownDuration = in.MtM.MaxDrawdownDuration
		m.UlcerIndex = sanitizeFinite(in.MtM.UlcerIndex)

		// Promote MtM Max Drawdown as the primary MaxDrawdownPct (never smaller
		// than closed-trade DD, ensuring hidden intra-trade drawdowns surface).
		if m.MtMMaxDrawdownPct > m.MaxDrawdownPct {
			m.MaxDrawdownPct = m.MtMMaxDrawdownPct
		}
		if m.WickMaxDrawdownPct < m.MtMMaxDrawdownPct {
			m.WickMaxDrawdownPct = m.MtMMaxDrawdownPct
		}
		if len(in.MtM.EquityCurve) > 0 {
			m.EquityCurve = in.MtM.EquityCurve
		}

		// Calendar-based metrics from daily MtM equity.
		if len(in.MtM.DailyEquity) >= 2 {
			dailyReturns := equityToReturns(in.MtM.DailyEquity)
			if len(dailyReturns) >= 2 {
				calSharpe, sortino, omega, skew, kurt, tail, var95, cvar95, psr, dsr := computeReturnDistributionMetrics(
					dailyReturns, 365.0, rfAnnual, numTrials,
				)
				m.CalendarSharpe = calSharpe
				m.SortinoRatio = sortino
				m.OmegaRatio = omega
				m.Skewness = skew
				m.Kurtosis = kurt
				m.TailRatio = tail
				m.VaR95Pct = var95
				m.CVaR95Pct = cvar95
				m.PSR = psr
				m.DSR = dsr
			}
			if m.UlcerIndex == 0 {
				m.UlcerIndex = computeUlcerIndex(in.MtM.DailyEquity)
			}
			// Calmar Ratio = CAGR / MaxDrawdownPct
			m.CalmarRatio = computeCalmar(startingBalance, in.MtM.DailyEquity, m.MaxDrawdownPct)
		}

		// Benchmark attribution (Buy & Hold underlying over the exact window).
		if in.MtM.BenchmarkStartPrice > 0 && in.MtM.BenchmarkEndPrice > 0 {
			m.BenchmarkReturnPct = sanitizeFinite(((in.MtM.BenchmarkEndPrice - in.MtM.BenchmarkStartPrice) / in.MtM.BenchmarkStartPrice) * 100.0)
			m.BenchmarkMaxDrawdownPct = sanitizeFinite(in.MtM.BenchmarkMaxDrawdownPct)
			m.ExcessReturnPct = sanitizeFinite(m.TotalReturnPct - m.BenchmarkReturnPct)
		}
		if len(in.MtM.DailyEquity) >= 3 && len(in.MtM.BenchmarkDaily) >= 3 {
			beta, alphaPct, ir := computeBenchmarkRegression(in.MtM.DailyEquity, in.MtM.BenchmarkDaily, rfAnnual)
			m.Beta = beta
			m.AlphaAnnualizedPct = alphaPct
			m.InformationRatio = ir
		}
	} else {
		// Trade-only fallback for calendar-free callers (e.g., unit tests, MC).
		m.MtMMaxDrawdownPct = m.ClosedMaxDrawdownPct
		m.WickMaxDrawdownPct = m.ClosedMaxDrawdownPct
		if len(m.EquityCurve) >= 3 {
			tradeReturns := equityToReturns(m.EquityCurve)
			ann := estimateTradesPerYear(m.EquityCurve, in.PeriodsPerYear)
			_, sortino, omega, skew, kurt, tail, var95, cvar95, psr, dsr := computeReturnDistributionMetrics(
				tradeReturns, ann, rfAnnual, numTrials,
			)
			m.SortinoRatio = sortino
			m.OmegaRatio = omega
			m.Skewness = skew
			m.Kurtosis = kurt
			m.TailRatio = tail
			m.VaR95Pct = var95
			m.CVaR95Pct = cvar95
			m.PSR = psr
			m.DSR = dsr
			m.UlcerIndex = computeUlcerIndex(m.EquityCurve)
			m.CalmarRatio = computeCalmar(startingBalance, m.EquityCurve, m.MaxDrawdownPct)
		}
	}

	// Recovery factor = TotalReturnPct / MaxDrawdownPct
	if m.MaxDrawdownPct > 0 {
		m.RecoveryFactor = clampRatio(m.TotalReturnPct / m.MaxDrawdownPct)
	} else if m.TotalReturnPct > 0 {
		m.RecoveryFactor = maxFiniteRatio
	}

	return m
}

// enrichTradeForensics populates trade-level forensics (fees, gross vs net,
// MAE/MFE, exit reason & UTC session breakdowns) directly inside Compute.
func enrichTradeForensics(m *BacktestMetrics, trades []TradeLogEntry, startingBalance float64) {
	if len(trades) == 0 {
		return
	}

	var totalFees, totalGross, totalNet, grossWinners float64
	grossWins := 0
	closedCount := 0
	openAtEndCount := 0

	exitMap := make(map[string]*bucketAccum)
	sessionMap := make(map[string]*bucketAccum)

	maes := make([]float64, 0, len(trades))
	mfes := make([]float64, 0, len(trades))
	marginMAEs := make([]float64, 0, len(trades))
	var worstMarginMAE float64
	var captureSum float64
	captureCount := 0

	for _, t := range trades {
		fees := t.EntryFee + t.ExitFee
		totalFees += fees

		gross := t.GrossProfit
		if gross == 0 && (fees != 0 || t.FundingPaid != 0) {
			gross = t.Profit + fees + t.FundingPaid
		} else if gross == 0 {
			gross = t.Profit
		}
		totalGross += gross
		totalNet += t.Profit
		if gross > 0 {
			grossWins++
			grossWinners += gross
		}

		if t.ExitReason == "open_at_end" {
			openAtEndCount++
		} else {
			closedCount++
		}

		reason := t.ExitReason
		if reason == "" {
			reason = "unknown"
		}
		eb := getBucket(exitMap, reason)
		eb.add(t.Profit)

		if !t.EntryTime.IsZero() {
			sess := utcSessionLabel(t.EntryTime.UTC().Hour())
			sb := getBucket(sessionMap, sess)
			sb.add(t.Profit)
		}

		if t.MAEPct > 0 {
			maes = append(maes, t.MAEPct)
		}
		if t.MFEPct > 0 {
			mfes = append(mfes, t.MFEPct)
			// Profit capture efficiency = realized price return % / MFE %
			if t.EntryPrice > 0 && t.ExitPrice > 0 {
				var priceRetPct float64
				if t.Side == "SHORT" || t.Side == "short" {
					priceRetPct = (t.EntryPrice - t.ExitPrice) / t.EntryPrice * 100.0
				} else {
					priceRetPct = (t.ExitPrice - t.EntryPrice) / t.EntryPrice * 100.0
				}
				eff := (priceRetPct / t.MFEPct) * 100.0
				if eff < -100 {
					eff = -100
				} else if eff > 100 {
					eff = 100
				}
				captureSum += eff
				captureCount++
			}
		}
		if t.MarginMAEPct > 0 {
			marginMAEs = append(marginMAEs, t.MarginMAEPct)
			if t.MarginMAEPct > worstMarginMAE {
				worstMarginMAE = t.MarginMAEPct
			}
		}
	}

	n := float64(len(trades))
	m.TotalFeesPaid = sanitizeFinite(totalFees)
	m.ClosedTradesCount = closedCount
	m.OpenAtEndCount = openAtEndCount
	m.GrossReturnPct = sanitizeFinite((totalGross / startingBalance) * 100.0)
	m.GrossWinRatePct = sanitizeFinite((float64(grossWins) / n) * 100.0)
	m.GrossExpectancyUSD = sanitizeFinite(totalGross / n)
	m.NetExpectancyUSD = sanitizeFinite(totalNet / n)

	totalCosts := totalFees + math.Max(0, m.TotalFundingPaid)
	if grossWinners > 0 {
		m.CostToEdgeRatio = sanitizeFinite(totalCosts / grossWinners)
	}

	m.WorstMarginMAEPct = sanitizeFinite(worstMarginMAE)
	m.MAEMFE = MAEMFEStats{
		AvgMAEPct:         sanitizeFinite(meanSlice(maes)),
		P95MAEPct:         sanitizeFinite(percentileSlice(maes, 95)),
		AvgMFEPct:         sanitizeFinite(meanSlice(mfes)),
		P95MFEPct:         sanitizeFinite(percentileSlice(mfes, 95)),
		AvgMarginMAEPct:   sanitizeFinite(meanSlice(marginMAEs)),
		WorstMarginMAEPct: sanitizeFinite(worstMarginMAE),
	}
	if captureCount > 0 {
		m.MAEMFE.ProfitCaptureEfficiencyPct = sanitizeFinite(captureSum / float64(captureCount))
	}

	// Deterministic ExitBreakdown sorted by trade count desc, then key.
	m.ExitBreakdown = make([]AttributionBucket, 0, len(exitMap))
	for k, acc := range exitMap {
		m.ExitBreakdown = append(m.ExitBreakdown, acc.toBucket(k))
	}
	sort.Slice(m.ExitBreakdown, func(i, j int) bool {
		if m.ExitBreakdown[i].Trades != m.ExitBreakdown[j].Trades {
			return m.ExitBreakdown[i].Trades > m.ExitBreakdown[j].Trades
		}
		return m.ExitBreakdown[i].Key < m.ExitBreakdown[j].Key
	})

	// Fixed chronological order for 6h UTC sessions.
	sessionOrder := []string{
		"00-06 UTC (Asia)",
		"06-12 UTC (London)",
		"12-18 UTC (US)",
		"18-24 UTC (Late US)",
	}
	m.SessionBreakdown = make([]AttributionBucket, 0, len(sessionOrder))
	for _, key := range sessionOrder {
		if acc, ok := sessionMap[key]; ok {
			m.SessionBreakdown = append(m.SessionBreakdown, acc.toBucket(key))
		}
	}
}

type bucketAccum struct {
	trades int
	wins   int
	netPnL float64
}

func getBucket(m map[string]*bucketAccum, key string) *bucketAccum {
	b, ok := m[key]
	if !ok {
		b = &bucketAccum{}
		m[key] = b
	}
	return b
}

func (b *bucketAccum) add(pnl float64) {
	b.trades++
	if pnl > 0 {
		b.wins++
	}
	b.netPnL += pnl
}

func (b *bucketAccum) toBucket(key string) AttributionBucket {
	wr := 0.0
	avg := 0.0
	if b.trades > 0 {
		wr = float64(b.wins) / float64(b.trades) * 100.0
		avg = b.netPnL / float64(b.trades)
	}
	return AttributionBucket{
		Key:        key,
		Trades:     b.trades,
		WinRatePct: sanitizeFinite(wr),
		AvgPnL:     sanitizeFinite(avg),
		NetPnL:     sanitizeFinite(b.netPnL),
	}
}

func utcSessionLabel(hour int) string {
	switch {
	case hour < 6:
		return "00-06 UTC (Asia)"
	case hour < 12:
		return "06-12 UTC (London)"
	case hour < 18:
		return "12-18 UTC (US)"
	default:
		return "18-24 UTC (Late US)"
	}
}

func equityToReturns(curve []EquityPoint) []float64 {
	if len(curve) < 2 {
		return nil
	}
	out := make([]float64, 0, len(curve)-1)
	for i := 1; i < len(curve); i++ {
		prev := curve[i-1].Value
		curr := curve[i].Value
		if prev > 0 {
			out = append(out, (curr-prev)/prev)
		}
	}
	return out
}

func estimateTradesPerYear(curve []EquityPoint, fallback float64) float64 {
	if len(curve) < 2 {
		if fallback > 0 {
			return fallback
		}
		return 365.0
	}
	first, last := curve[0].Time, curve[len(curve)-1].Time
	if !first.IsZero() && !last.IsZero() && last.After(first) {
		const minSpan = 30 * 24 * time.Hour
		span := last.Sub(first)
		if span < minSpan {
			span = minSpan
		}
		years := span.Hours() / (365.25 * 24)
		return float64(len(curve)-1) / years
	}
	if fallback > 0 {
		return fallback
	}
	return 365.0
}

func computeReturnDistributionMetrics(
	returns []float64,
	periodsPerYear float64,
	rfAnnual float64,
	numTrials int,
) (calSharpe, sortino, omega, skew, excessKurt, tailRatio, var95Pct, cvar95Pct, psr, dsr float64) {
	n := len(returns)
	if n < 2 || periodsPerYear <= 0 {
		return
	}

	rfPeriod := rfAnnual / periodsPerYear
	excess := make([]float64, n)
	sum := 0.0
	for i, r := range returns {
		ex := r - rfPeriod
		excess[i] = ex
		sum += ex
	}
	meanEx := sum / float64(n)

	varSum := 0.0
	downsideSqSum := 0.0
	gainSum := 0.0
	lossSum := 0.0
	for _, ex := range excess {
		d := ex - meanEx
		varSum += d * d
		if ex < 0 {
			downsideSqSum += ex * ex
			lossSum += -ex
		} else {
			gainSum += ex
		}
	}
	variance := varSum / float64(n-1)
	stddev := math.Sqrt(variance)

	var srPeriod float64
	if stddev > 0 && !math.IsNaN(stddev) {
		srPeriod = meanEx / stddev
		calSharpe = clampRatio(srPeriod * math.Sqrt(periodsPerYear))
	}

	downsideDev := math.Sqrt(downsideSqSum / float64(n))
	if downsideDev > 0 {
		sortino = clampRatio((meanEx / downsideDev) * math.Sqrt(periodsPerYear))
	} else if meanEx > 0 {
		sortino = maxFiniteRatio
	}

	if lossSum > 0 {
		omega = clampRatio(gainSum / lossSum)
	} else if gainSum > 0 {
		omega = maxFiniteRatio
	}

	// Higher moments (skewness and Pearson kurtosis).
	pearsonKurt := 3.0
	if stddev > 0 && n >= 3 {
		m3 := 0.0
		m4 := 0.0
		for _, ex := range excess {
			z := (ex - meanEx) / stddev
			z2 := z * z
			m3 += z2 * z
			m4 += z2 * z2
		}
		skew = sanitizeFinite(m3 / float64(n))
		pearsonKurt = m4 / float64(n)
		excessKurt = sanitizeFinite(pearsonKurt - 3.0)
	}

	// Percentiles for Tail Ratio, Historical VaR 95% and CVaR 95%.
	sorted := make([]float64, n)
	copy(sorted, returns)
	sort.Float64s(sorted)

	p5 := percentileSorted(sorted, 5)
	p95 := percentileSorted(sorted, 95)
	if p5 < 0 && p95 > 0 {
		tailRatio = clampRatio(p95 / math.Abs(p5))
	}
	if p5 < 0 {
		var95Pct = sanitizeFinite(math.Abs(p5) * 100.0)
	}

	// CVaR 95%: mean of the worst 5% observations (at least 1).
	tailCount := int(math.Ceil(0.05 * float64(n)))
	if tailCount < 1 {
		tailCount = 1
	}
	tailSum := 0.0
	for i := 0; i < tailCount; i++ {
		tailSum += sorted[i]
	}
	meanTail := tailSum / float64(tailCount)
	if meanTail < 0 {
		cvar95Pct = sanitizeFinite(math.Abs(meanTail) * 100.0)
	}

	// Probabilistic Sharpe Ratio (PSR) and Deflated Sharpe Ratio (DSR)
	// per Bailey & Lopez de Prado (2012, 2014).
	if stddev > 0 {
		denomInner := 1.0 - skew*srPeriod + ((pearsonKurt-1.0)/4.0)*srPeriod*srPeriod
		if denomInner < 1e-12 {
			denomInner = 1e-12
		}
		denom := math.Sqrt(denomInner)
		sqrtTm1 := math.Sqrt(float64(n - 1))

		psrZ := (srPeriod * sqrtTm1) / denom
		psr = clampUnit(normCDF(psrZ))

		if numTrials <= 1 {
			dsr = psr
		} else {
			nf := float64(numTrials)
			z1 := normInvCDF(1.0 - 1.0/nf)
			z2 := normInvCDF(1.0 - 1.0/(nf*math.E))
			expectedMaxSR := (1.0 / sqrtTm1) * ((1.0-eulerMascheroni)*z1 + eulerMascheroni*z2)
			dsrZ := ((srPeriod - expectedMaxSR) * sqrtTm1) / denom
			dsr = clampUnit(normCDF(dsrZ))
		}
	}

	return
}

func computeUlcerIndex(curve []EquityPoint) float64 {
	if len(curve) < 2 {
		return 0
	}
	peak := curve[0].Value
	sqSum := 0.0
	for _, pt := range curve {
		if pt.Value > peak {
			peak = pt.Value
		}
		if peak > 0 {
			ddPct := (peak - pt.Value) / peak * 100.0
			sqSum += ddPct * ddPct
		}
	}
	return sanitizeFinite(math.Sqrt(sqSum / float64(len(curve))))
}

func computeCalmar(startingBalance float64, curve []EquityPoint, maxDDPct float64) float64 {
	if len(curve) < 2 || startingBalance <= 0 {
		return 0
	}
	endVal := curve[len(curve)-1].Value
	if endVal <= 0 {
		return 0
	}
	first, last := curve[0].Time, curve[len(curve)-1].Time
	if first.IsZero() || last.IsZero() || !last.After(first) {
		return 0
	}
	const minSpan = 30 * 24 * time.Hour
	span := last.Sub(first)
	if span < minSpan {
		span = minSpan
	}
	years := span.Hours() / (365.25 * 24)
	cagrPct := (math.Pow(endVal/startingBalance, 1.0/years) - 1.0) * 100.0
	if maxDDPct <= 0 {
		if cagrPct > 0 {
			return maxFiniteRatio
		}
		return 0
	}
	return clampRatio(cagrPct / maxDDPct)
}

func computeBenchmarkRegression(stratDaily, benchDaily []EquityPoint, rfAnnual float64) (beta, alphaAnnualizedPct, infoRatio float64) {
	// Align by UTC calendar day (YYYY-MM-DD).
	benchByDay := make(map[string]float64, len(benchDaily))
	for _, pt := range benchDaily {
		if pt.Value > 0 {
			benchByDay[pt.Time.UTC().Format("2006-01-02")] = pt.Value
		}
	}
	type pair struct{ s, b float64 }
	aligned := make([]pair, 0, len(stratDaily))
	for _, pt := range stratDaily {
		day := pt.Time.UTC().Format("2006-01-02")
		if bv, ok := benchByDay[day]; ok && pt.Value > 0 {
			aligned = append(aligned, pair{s: pt.Value, b: bv})
		}
	}
	if len(aligned) < 3 {
		return 0, 0, 0
	}

	n := len(aligned) - 1
	rs := make([]float64, n)
	rb := make([]float64, n)
	active := make([]float64, n)
	var sumS, sumB, sumAct float64
	for i := 0; i < n; i++ {
		rs[i] = (aligned[i+1].s - aligned[i].s) / aligned[i].s
		rb[i] = (aligned[i+1].b - aligned[i].b) / aligned[i].b
		active[i] = rs[i] - rb[i]
		sumS += rs[i]
		sumB += rb[i]
		sumAct += active[i]
	}
	meanS := sumS / float64(n)
	meanB := sumB / float64(n)
	meanAct := sumAct / float64(n)

	var cov, varB, varAct float64
	for i := 0; i < n; i++ {
		ds := rs[i] - meanS
		db := rb[i] - meanB
		da := active[i] - meanAct
		cov += ds * db
		varB += db * db
		varAct += da * da
	}

	if varB > 1e-18 {
		beta = sanitizeFinite(cov / varB)
	}

	rfDaily := rfAnnual / 365.0
	alphaDaily := (meanS - rfDaily) - beta*(meanB-rfDaily)
	alphaAnnualizedPct = sanitizeFinite(alphaDaily * 365.0 * 100.0)

	if n > 1 && varAct > 1e-18 {
		trackingErr := math.Sqrt(varAct / float64(n-1))
		infoRatio = clampRatio((meanAct / trackingErr) * math.Sqrt(365.0))
	}
	return beta, alphaAnnualizedPct, infoRatio
}

func normCDF(z float64) float64 {
	return 0.5 * math.Erfc(-z/math.Sqrt2)
}

// normInvCDF computes the inverse standard normal CDF (Acklam's rational
// approximation, max relative error < 1.15e-9 across (0, 1)).
func normInvCDF(p float64) float64 {
	if p <= 0 {
		return -8.0
	}
	if p >= 1 {
		return 8.0
	}
	const (
		a1 = -3.969683028665376e+01
		a2 = 2.209460984245205e+02
		a3 = -2.759285104469687e+02
		a4 = 1.383577518672690e+02
		a5 = -3.066479806614716e+01
		a6 = 2.506628277459239e+00

		b1 = -5.447609879822406e+01
		b2 = 1.615858368580409e+02
		b3 = -1.556989798598866e+02
		b4 = 6.680131188771972e+01
		b5 = -1.328068155288572e+01

		c1 = -7.784894002430293e-03
		c2 = -3.223964580411365e-01
		c3 = -2.400758277161838e+00
		c4 = -2.549732539343734e+00
		c5 = 4.374664141464968e+00
		c6 = 2.938163982698783e+00

		d1 = 7.784695709041462e-03
		d2 = 3.224671290700398e-01
		d3 = 2.445134137142996e+00
		d4 = 3.754408661907416e+00

		pLow  = 0.02425
		pHigh = 1 - pLow
	)

	var q, r float64
	switch {
	case p < pLow:
		q = math.Sqrt(-2 * math.Log(p))
		return (((((c1*q+c2)*q+c3)*q+c4)*q+c5)*q + c6) / ((((d1*q+d2)*q+d3)*q+d4)*q + 1)
	case p <= pHigh:
		q = p - 0.5
		r = q * q
		return (((((a1*r+a2)*r+a3)*r+a4)*r+a5)*r + a6) * q / (((((b1*r+b2)*r+b3)*r+b4)*r+b5)*r + 1)
	default:
		q = math.Sqrt(-2 * math.Log(1-p))
		return -(((((c1*q+c2)*q+c3)*q+c4)*q+c5)*q + c6) / ((((d1*q+d2)*q+d3)*q+d4)*q + 1)
	}
}

func meanSlice(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	s := 0.0
	for _, v := range vals {
		s += v
	}
	return s / float64(len(vals))
}

func percentileSlice(vals []float64, p float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	cp := make([]float64, len(vals))
	copy(cp, vals)
	sort.Float64s(cp)
	return percentileSorted(cp, p)
}

func percentileSorted(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if len(sorted) == 1 {
		return sorted[0]
	}
	idx := p / 100.0 * float64(len(sorted)-1)
	lo := int(math.Floor(idx))
	hi := int(math.Ceil(idx))
	if lo == hi {
		return sorted[lo]
	}
	return sorted[lo] + (sorted[hi]-sorted[lo])*(idx-float64(lo))
}

func sanitizeFinite(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

func clampRatio(v float64) float64 {
	if math.IsNaN(v) {
		return 0
	}
	if v > maxFiniteRatio {
		return maxFiniteRatio
	}
	if v < -maxFiniteRatio {
		return -maxFiniteRatio
	}
	return v
}

func clampUnit(v float64) float64 {
	if math.IsNaN(v) || v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// DeflateMetricsDSR recomputes the Deflated Sharpe Ratio (0..1) for an already
// computed BacktestMetrics when selected from numTrials parameter combinations
// (e.g., OptimizeUseCase grid search).
func DeflateMetricsDSR(m BacktestMetrics, numTrials int) float64 {
	if numTrials <= 1 {
		return clampUnit(m.PSR)
	}
	if len(m.EquityCurve) >= 3 {
		rets := equityToReturns(m.EquityCurve)
		if len(rets) >= 2 {
			_, _, _, _, _, _, _, _, _, dsr := computeReturnDistributionMetrics(
				rets, estimateTradesPerYear(m.EquityCurve, 365.0), DefaultRiskFreeRateAnnual, numTrials,
			)
			return dsr
		}
	}
	n := m.TotalTrades
	if n < 3 {
		return 0
	}
	sr := m.CalendarSharpe
	if sr == 0 {
		sr = m.SharpeRatio
	}
	if math.IsNaN(sr) || math.IsInf(sr, 0) {
		return 0
	}
	// Approximate per-trade Sharpe from annualized Sharpe.
	srPeriod := sr / math.Sqrt(float64(n))
	pearsonKurt := m.Kurtosis + 3.0
	denomInner := 1.0 - m.Skewness*srPeriod + ((pearsonKurt-1.0)/4.0)*srPeriod*srPeriod
	if denomInner < 1e-12 {
		denomInner = 1e-12
	}
	sqrtTm1 := math.Sqrt(float64(n - 1))
	nf := float64(numTrials)
	z1 := normInvCDF(1.0 - 1.0/nf)
	z2 := normInvCDF(1.0 - 1.0/(nf*math.E))
	expectedMaxSR := (1.0 / sqrtTm1) * ((1.0-eulerMascheroni)*z1 + eulerMascheroni*z2)
	return clampUnit(normCDF(((srPeriod - expectedMaxSR) * sqrtTm1) / math.Sqrt(denomInner)))
}
