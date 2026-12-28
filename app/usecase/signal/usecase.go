package usecase

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"strings"
	"time"

	"go-trade-bot/app/entities"
	"go-trade-bot/internal/exchange"
	"go-trade-bot/internal/futuresmath"
	"go-trade-bot/internal/metrics"
	"go-trade-bot/internal/notifier"
)

const (
	metricOrderDuration = "order_execution_duration_seconds"
	metricOrderErrors   = "order_execution_errors_total"
)

// ExitReasonSimulatedStopLoss is the ExitSignal.ExitReason the dryrun
// simulated-stop evaluator (app/engine.SimulatedStopEvaluator) closes a
// position with (fix-01).
const ExitReasonSimulatedStopLoss = "simulated_stop_loss"

type EntrySignal struct {
	Symbol     string
	StrategyID uint
	// StrategyName/Mode are used for metric labels and webhook payloads
	// (Spec 09/11) - not persisted on Signal/Order, which key on StrategyID.
	StrategyName string
	Mode         string
	PositionSide entities.PositionSideType // default entities.PositionSideLong
	Leverage     float32                   // default 1
	MarketType   string                    // "spot" (default) or "futures"
	EntryPrice   float32
	MarginType   entities.MarginType
	// StopLossPct is the strategy's configured stop_loss_pct, used to submit
	// the real exchange STOP_MARKET order at fill time (Spec 03). A value
	// <= 0 means "no stop-loss configured" - no STOP_MARKET is submitted,
	// unless StopLossPrice below is set.
	StopLossPct float64
	// StopLossPrice, if non-nil, is an explicit stop price supplied by the
	// strategy itself (Spec 05's GoLong hook contract: "if present, engine
	// uses the strategy-supplied price instead" of the stop_loss_pct
	// computation). No Phase 1 ported strategy sets this - the hook
	// contract is honored for forward-compatibility with future strategies.
	StopLossPrice *float64
	// TakeProfitPrice, if non-nil, is the strategy's take-profit level. It is
	// persisted on the order (only when above the fill price) and enforced
	// by the engine each cycle, not by a resting exchange order.
	TakeProfitPrice *float64
	// PositionSizing, if non-nil, specifies pluggable position sizing (fixed amount or % of capital).
	PositionSizing *PositionSizingConfig
	// RequestedQty is the quantity the strategy script asked for (buy.qty).
	// 0 means "no preference": size comes from PositionSizing / the per-order
	// slot. A positive value is honoured but clamped to a ceiling the script
	// cannot change (B-03, see ResolveEntryQty).
	RequestedQty float64
	// OnClamp, if set, is called when RequestedQty was reduced to the size
	// ceiling (requested and allowed are base-asset quantities). The engine
	// uses it to put the clamp in the script execution trace.
	OnClamp func(requested, allowed float64)
}

type ExitSignal struct {
	Symbol       string
	StrategyID   uint
	StrategyName string
	Mode         string
	PositionSide entities.PositionSideType // optional
	ExitPrice    float32
	// ExitReason documents why the position is being closed - "take_profit" |
	// "stop_loss" | "manual" | "band_cross" (Spec 09's position.closed
	// payload). Defaults to "manual" when unset.
	ExitReason string
}

type SignalRepository interface {
	Create(signal entities.Signal) error
	GetOpenSignals(symbol string, strategyId uint) (entities.Signal, error)
	GetAllOpenSignals() ([]entities.Signal, error)
	GetAllClosedSignals() ([]entities.Signal, error)
	// ListClosedBetween returns strategyID's closed signals (with orders)
	// whose close time is in [from, to).
	ListClosedBetween(ctx context.Context, strategyID uint, from, to time.Time) ([]entities.Signal, error)
	Update(signal entities.Signal) error
	GetByID(id uint) (entities.Signal, error)
	GetAll() ([]entities.Signal, error)
}
type AccountUseCase interface {
	DeductOrder(entryPrice float32) error
	AddOrder(exitPrice float32) error
	GetDisponibleAmout() (float32, error)
	CanOpenOrder() (bool, error)
	// GetAccount exposes the full free balance (Amount), the basis for
	// ctx.account.available and for the ceiling on a script-requested qty.
	GetAccount() (entities.Account, error)
}

// SignalUseCase orchestrates trade signal persistence AND real order
// execution (Spec 02). Exchange replaces the old local `Broker` interface
// (Spec 01) - no github.com/adshao/go-binance/v2 type is referenced anywhere
// in this package anymore.
type SignalUseCase struct {
	Repository     SignalRepository
	AccountUseCase AccountUseCase
	Exchange       exchange.ExchangeClient
	Notifier       notifier.NotificationSender
	Metrics        *metrics.MetricsCollector
	Sizer          PositionSizer
	FeePct         float64 // optional override (DryRun), defaults to 0.1% if <= 0
}

func NewSignalUseCase(
	repository SignalRepository,
	ac AccountUseCase,
	exchangeClient exchange.ExchangeClient,
	notifySender notifier.NotificationSender,
	collector *metrics.MetricsCollector,
	sizer PositionSizer,
) SignalUseCase {
	if sizer == nil {
		sizer = NewDefaultPositionSizer()
	}
	return SignalUseCase{
		Repository:     repository,
		AccountUseCase: ac,
		Exchange:       exchangeClient,
		Notifier:       notifySender,
		Metrics:        collector,
		Sizer:          sizer,
		FeePct:         0.1,
	}
}

// GenerateBuySignal places a real market BUY order (Spec 02), submits the
// protective STOP_MARKET order immediately after the fill (Spec 03), and
// only then persists the Signal/Order rows - sized to what the exchange
// actually filled, not the caller's pre-trade estimate.
func (s SignalUseCase) GenerateBuySignal(e EntrySignal) error {
	e.PositionSide = entities.PositionSideLong
	return s.executeEntrySignal(e, entities.PositionSideLong)
}

// GenerateShortSignal places a real market SELL order to open a short position,
// submits the protective STOP_MARKET order (BUY side) immediately after fill,
// and persists the Signal/Order rows with position_side="SHORT".
func (s SignalUseCase) GenerateShortSignal(e EntrySignal) error {
	e.PositionSide = entities.PositionSideShort
	return s.executeEntrySignal(e, entities.PositionSideShort)
}

func (s SignalUseCase) feeRateForMarket(marketType string) float64 {
	if strings.EqualFold(marketType, "futures") && s.FeePct == 0.1 {
		return futuresmath.DefaultFuturesTakerFeeBps / 100.0 // 0.05%
	}
	if s.FeePct <= 0 {
		return 0.1
	}
	return s.FeePct
}

func (s SignalUseCase) calculateEntryFeeForMarket(notional float32, marketType string) float32 {
	feePct := s.feeRateForMarket(marketType)
	return float32(float64(notional) * feePct / 100.0)
}

func (s SignalUseCase) configureFuturesIfSupported(ctx context.Context, e EntrySignal) {
	if strings.EqualFold(e.MarketType, "futures") || e.Leverage > 1 || e.PositionSide == entities.PositionSideShort {
		if fc, ok := s.Exchange.(exchange.FuturesClient); ok {
			marginMode := exchange.MarginModeIsolated
			if e.MarginType == entities.Cross {
				marginMode = exchange.MarginModeCross
			}
			_ = fc.SetMarginType(ctx, e.Symbol, marginMode)
			lev := int(math.Round(float64(e.Leverage)))
			if lev < 1 {
				lev = 1
			}
			_ = fc.SetLeverage(ctx, e.Symbol, lev)
		}
	}
}

func (s SignalUseCase) executeEntrySignal(e EntrySignal, side entities.PositionSideType) error {
	ctx := context.Background()

	canOpen, err := s.AccountUseCase.CanOpenOrder()
	if err != nil {
		return fmt.Errorf("failed to check if order can be opened: %w", err)
	}

	if !canOpen {
		return nil
	}

	openSignal, err := s.Repository.GetOpenSignals(e.Symbol, e.StrategyID)
	if err != nil {
		return err
	}

	if openSignal.ID != 0 {
		return nil
	}

	leverage := float64(e.Leverage)
	if leverage < 1 {
		leverage = 1
	}
	e.Leverage = float32(leverage)

	if e.MarginType == "" {
		e.MarginType = entities.Isolated
	}

	available, _ := s.AccountUseCase.GetDisponibleAmout()
	sizer := s.Sizer
	if sizer == nil {
		sizer = NewDefaultPositionSizer()
	}
	marginCommitted, err := sizer.Size(e.PositionSizing, float64(available))
	if err != nil {
		return fmt.Errorf("failed to compute position sizing: %w", err)
	}
	notionalBudget := marginCommitted * leverage
	if e.EntryPrice <= 0 {
		return fmt.Errorf("invalid entry price %.8f", e.EntryPrice)
	}
	requestedQty := notionalBudget / float64(e.EntryPrice)
	if e.RequestedQty > 0 {
		requestedQty, err = s.resolveScriptQty(ctx, e, sizer, notionalBudget)
		if err != nil {
			return err
		}
	}

	s.configureFuturesIfSupported(ctx, e)

	ordinal := time.Now().UnixNano()
	var clientOrderID string
	var orderSide exchange.OrderSide
	var posSide exchange.PositionSide
	var durationSide string

	if side == entities.PositionSideShort {
		clientOrderID = fmt.Sprintf("gtb-%d-short-%d", e.StrategyID, ordinal)
		orderSide = exchange.SideSell
		posSide = exchange.PositionSideShort
		durationSide = "sell"
	} else {
		clientOrderID = fmt.Sprintf("gtb-%d-buy-%d", e.StrategyID, ordinal)
		orderSide = exchange.SideBuy
		posSide = exchange.PositionSideLong
		durationSide = "buy"
	}

	start := time.Now()
	result, err := s.Exchange.PlaceOrder(ctx, exchange.PlaceOrderRequest{
		Symbol:        e.Symbol,
		Side:          orderSide,
		PositionSide:  posSide,
		Type:          exchange.OrderTypeMarket,
		Quantity:      requestedQty,
		ClientOrderID: clientOrderID,
	})
	s.observeOrderDuration(e.StrategyName, durationSide, start)

	if err != nil {
		s.incrementOrderError(e.StrategyName, classifyOrderErrorReason(err))
		s.notify(ctx, s.errorEvent(e, fmt.Sprintf("PlaceOrder %s failed: %v", durationSide, err)))
		return fmt.Errorf("failed to place %s order for %s: %w", durationSide, e.Symbol, err)
	}

	if result.Status == exchange.OrderStatusRejected || result.ExecutedQty == 0 {
		s.incrementOrderError(e.StrategyName, "rejected")
		s.notify(ctx, s.errorEvent(e, fmt.Sprintf("%s order rejected for %s (status=%s)", durationSide, e.Symbol, result.Status)))
		return fmt.Errorf("%s order rejected for symbol %s (status=%s)", durationSide, e.Symbol, result.Status)
	}

	filledQty := result.ExecutedQty
	fillPrice := result.AvgFillPrice
	notional := filledQty * fillPrice
	initialMargin := float32(futuresmath.InitialMargin(notional, leverage))
	entryFee := s.calculateEntryFeeForMarket(float32(notional), e.MarketType)

	// result.FilledAt carries the exchange/engine's own notion of "now" (real
	// fill time live, simulated candle time in a backtest) - time.Now() here
	// would stamp every backtest trade with today's wall-clock date instead of
	// the date it actually occurred in simulated history.
	filledAt := result.FilledAt
	if filledAt.IsZero() {
		filledAt = time.Now()
	}

	stopLossOrderID, stopLossPrice := s.submitStopLoss(ctx, e, ordinal, filledQty, fillPrice)

	var slPrice float32
	if stopLossPrice != nil {
		slPrice = float32(*stopLossPrice)
	}
	var tpPrice float32
	if e.TakeProfitPrice != nil {
		tp := *e.TakeProfitPrice
		if side == entities.PositionSideShort {
			if tp > 0 && tp < fillPrice {
				tpPrice = float32(tp)
			} else {
				log.Printf("[signal] %s/%s: take-profit %.8f is not below fill price %.8f for short - ignored", e.StrategyName, e.Symbol, tp, fillPrice)
			}
		} else {
			if tp > fillPrice {
				tpPrice = float32(tp)
			} else {
				log.Printf("[signal] %s/%s: take-profit %.8f is not above fill price %.8f - ignored", e.StrategyName, e.Symbol, tp, fillPrice)
			}
		}
	}

	var liqPrice float64
	if strings.EqualFold(e.MarketType, "futures") || leverage > 1 || side == entities.PositionSideShort {
		fmSide := futuresmath.SideLong
		if side == entities.PositionSideShort {
			fmSide = futuresmath.SideShort
		}
		if e.MarginType == entities.Cross {
			liqPrice = futuresmath.CrossLiquidationPrice(e.Symbol, fmSide, fillPrice, filledQty, leverage, math.Max(0, float64(available)-float64(initialMargin)), 0)
		} else {
			liqPrice = futuresmath.IsolatedLiquidationPrice(e.Symbol, fmSide, fillPrice, filledQty, leverage, 0, 0)
		}
	}

	// Capture TCA decision price and signed adverse entry slippage (bps).
	decisionPrice := float64(e.EntryPrice)
	var slippageBps float64
	if decisionPrice > 0 && fillPrice > 0 {
		if side == entities.PositionSideShort {
			slippageBps = (decisionPrice - fillPrice) / decisionPrice * 10000.0
		} else {
			slippageBps = (fillPrice - decisionPrice) / decisionPrice * 10000.0
		}
	}

	signal := entities.Signal{
		Symbol:       e.Symbol,
		Status:       entities.Open,
		StrategyID:   e.StrategyID,
		Mode:         e.Mode,
		PositionSide: side,
		CreatedAt:    filledAt,
		UpdatedAt:    filledAt,
		Orders: []entities.Order{
			{
				BrokerOrderID:    result.BrokerOrderID,
				StopLossOrderID:  stopLossOrderID,
				StopLossPrice:    slPrice,
				TakeProfitPrice:  tpPrice,
				EntryPrice:       float32(fillPrice),
				DecisionPrice:    float32(decisionPrice),
				SlippageBps:      float32(slippageBps),
				ExitPrice:        0,
				Quantity:         float32(filledQty),
				InvestedAmount:   initialMargin,
				InitialMargin:    initialMargin,
				MarginType:       e.MarginType,
				EntryFee:         entryFee,
				ExitFee:          0,
				Leverage:         float32(leverage),
				LiquidationPrice: float32(liqPrice),
				PositionSide:     side,
				ExecutedQty:      float32(filledQty),
				IsClosing:        false,
				CreatedAt:        filledAt,
				UpdatedAt:        filledAt,
			},
		},
	}

	err = s.Repository.Create(signal)
	if err != nil {
		return err
	}

	s.AccountUseCase.DeductOrder(initialMargin)

	data := map[string]any{
		"entry_price":     fillPrice,
		"quantity":        filledQty,
		"broker_order_id": result.BrokerOrderID,
		"position_side":   string(side),
		"leverage":        leverage,
	}
	if stopLossPrice != nil {
		data["stop_loss_price"] = *stopLossPrice
	}
	if liqPrice > 0 {
		data["liquidation_price"] = liqPrice
	}
	s.notify(ctx, notifier.Event{
		Type:       notifier.EventPositionOpened,
		Timestamp:  time.Now(),
		StrategyID: e.StrategyID,
		Strategy:   e.StrategyName,
		Symbol:     e.Symbol,
		Mode:       e.Mode,
		Message:    fmt.Sprintf("Position opened for %s (%s)", e.Symbol, side),
		Data:       data,
	})

	return nil
}

// resolveScriptQty applies the B-03 contract to a script-requested qty. The
// ceiling is the full free balance (the same number scripts see as
// ctx.account.available), further limited by the strategy's configured
// position_sizing when there is one. A clamp is logged and notified, never
// silent.
func (s SignalUseCase) resolveScriptQty(ctx context.Context, e EntrySignal, sizer PositionSizer, fallbackAmount float64) (float64, error) {
	acc, err := s.AccountUseCase.GetAccount()
	if err != nil {
		return 0, fmt.Errorf("failed to read account for position sizing: %w", err)
	}
	ceiling := float64(acc.Amount)
	if e.PositionSizing != nil {
		ceiling, err = sizer.Size(e.PositionSizing, ceiling)
		if err != nil {
			return 0, fmt.Errorf("failed to compute position sizing ceiling: %w", err)
		}
	}
	leverage := float64(e.Leverage)
	if leverage < 1 {
		leverage = 1
	}
	leveragedCeiling := ceiling * leverage
	d := ResolveEntryQty(e.RequestedQty, float64(e.EntryPrice), fallbackAmount, leveragedCeiling)
	if d.Clamped {
		msg := fmt.Sprintf("script asked for qty %.8f on %s but the size ceiling allows %.8f (%.2f quote); using the ceiling",
			d.Requested, e.Symbol, d.Qty, leveragedCeiling)
		log.Printf("[signal] %s/%s: %s", e.StrategyName, e.Symbol, msg)
		s.notify(ctx, s.errorEvent(e, msg))
		if e.OnClamp != nil {
			e.OnClamp(d.Requested, d.Qty)
		}
	}
	return d.Qty, nil
}

// submitStopLoss places the protective STOP_MARKET order at position-open
// time (Spec 03). On failure it retries once immediately with the same
// ClientOrderID (a stop placement retry can't cause an unwanted fill, unlike
// a blind entry-order retry), and fires a strategy.error webhook identifying
// the position as unprotected if both attempts fail. It never fails the
// entry order itself - the entry position is not rolled back.
func (s SignalUseCase) submitStopLoss(ctx context.Context, e EntrySignal, ordinal int64, filledQty, fillPrice float64) (string, *float64) {
	stopPrice := 0.0
	isShort := e.PositionSide == entities.PositionSideShort

	if e.StopLossPrice != nil {
		p := *e.StopLossPrice
		if isShort {
			if p > fillPrice {
				stopPrice = p
			} else {
				log.Printf("[signal] %s/%s: strategy stop price %.8f is not above fill price %.8f for short - using stop_loss_pct (%.4f%%) instead", e.StrategyName, e.Symbol, p, fillPrice, e.StopLossPct)
				s.notify(ctx, s.errorEvent(e, fmt.Sprintf(
					"strategy stop-loss price %.8f is not above the fill price %.8f for short %s; falling back to stop_loss_pct", p, fillPrice, e.Symbol,
				)))
			}
		} else {
			if p > 0 && p < fillPrice {
				stopPrice = p
			} else {
				log.Printf("[signal] %s/%s: strategy stop price %.8f is not below fill price %.8f - using stop_loss_pct (%.4f%%) instead", e.StrategyName, e.Symbol, p, fillPrice, e.StopLossPct)
				s.notify(ctx, s.errorEvent(e, fmt.Sprintf(
					"strategy stop-loss price %.8f is not below the fill price %.8f for %s; falling back to stop_loss_pct", p, fillPrice, e.Symbol,
				)))
			}
		}
	}

	if stopPrice == 0 && e.StopLossPct > 0 {
		if isShort {
			stopPrice = fillPrice * (1 + e.StopLossPct/100)
		} else {
			stopPrice = fillPrice * (1 - e.StopLossPct/100)
		}
	}
	if stopPrice == 0 {
		return "", nil
	}

	stopClientOrderID := fmt.Sprintf("gtb-%d-stop-%d", e.StrategyID, ordinal)

	var stopSide exchange.OrderSide
	var stopPosSide exchange.PositionSide
	if isShort {
		stopSide = exchange.SideBuy
		stopPosSide = exchange.PositionSideShort
	} else {
		stopSide = exchange.SideSell
		stopPosSide = exchange.PositionSideLong
	}

	req := exchange.PlaceOrderRequest{
		Symbol:        e.Symbol,
		Side:          stopSide,
		PositionSide:  stopPosSide,
		ReduceOnly:    true,
		Type:          exchange.OrderTypeStopMarket,
		Quantity:      filledQty,
		StopPrice:     stopPrice,
		ClientOrderID: stopClientOrderID,
	}

	result, err := s.placeStopMarket(ctx, e.StrategyName, req)
	if err != nil || result.Status != exchange.OrderStatusNew {
		// One immediate retry, same ClientOrderID (Spec 03).
		result, err = s.placeStopMarket(ctx, e.StrategyName, req)
	}

	if err != nil || result.Status != exchange.OrderStatusNew {
		reason := "rejected"
		if err != nil {
			reason = classifyOrderErrorReason(err)
		}
		s.incrementOrderError(e.StrategyName, reason)
		s.notify(ctx, s.errorEvent(e, fmt.Sprintf(
			"position opened WITHOUT stop-loss protection for %s after retry", e.Symbol,
		)))
		return "", nil
	}

	return result.BrokerOrderID, &stopPrice
}

func (s SignalUseCase) placeStopMarket(ctx context.Context, strategyName string, req exchange.PlaceOrderRequest) (exchange.OrderResult, error) {
	start := time.Now()
	result, err := s.Exchange.PlaceOrder(ctx, req)
	s.observeOrderDuration(strategyName, "stop_market", start)
	return result, err
}

// GenerateSellSignal closes an open position with a real market order
// (SELL for long, BUY for short) (Spec 02). If a stop-loss order still rests
// on the exchange, it is cancelled first (Spec 03) - if the cancel fails
// because the stop already triggered on the exchange, the position is
// reconciled as closed via the stop's own fill data instead of placing a
// second order.
func (s SignalUseCase) GenerateSellSignal(e ExitSignal) error {
	ctx := context.Background()

	openSignal, err := s.Repository.GetOpenSignals(e.Symbol, e.StrategyID)
	if err != nil {
		return err
	}

	if openSignal.ID == 0 {
		return fmt.Errorf("signal not found for symbol %s and strategy ID %d", e.Symbol, e.StrategyID)
	}

	order := openSignal.Orders[0]
	isShort := openSignal.PositionSide == entities.PositionSideShort || order.PositionSide == entities.PositionSideShort

	// fix-01: a simulated (SIM-) position must never be closed with a real
	// order, and a real position must never be "closed" by the simulator
	// while its coins (and possibly its real stop) stay on the exchange.
	// Refuse before touching the exchange. Pre-fix-01 rows and every
	// live/paper row have non-SIM IDs and a real client, so this never fires
	// on the live path.
	if exchange.IsSimulatedOrderID(order.BrokerOrderID) != exchange.IsSimulatedClient(s.Exchange) {
		msg := fmt.Sprintf("refusing to close %s signal %d: order %q is %s but this exchange client is %s",
			e.Symbol, openSignal.ID, order.BrokerOrderID,
			simulatedLabel(exchange.IsSimulatedOrderID(order.BrokerOrderID)),
			simulatedLabel(exchange.IsSimulatedClient(s.Exchange)))
		s.notify(ctx, s.errorEventExit(e, msg))
		return fmt.Errorf("%s", msg)
	}

	if order.StopLossOrderID != "" {
		cancelErr := s.Exchange.CancelOrder(ctx, e.Symbol, order.StopLossOrderID)
		if cancelErr != nil {
			if errors.Is(cancelErr, exchange.ErrOrderNotFound) {
				return s.reconcileAlreadyStoppedPosition(ctx, e, openSignal)
			}
			s.notify(ctx, s.errorEventExit(e, fmt.Sprintf(
				"failed to cancel resting stop-loss order for %s: %v", e.Symbol, cancelErr,
			)))
			return fmt.Errorf("failed to cancel resting stop-loss order for %s: %w", e.Symbol, cancelErr)
		}
	}

	closeClientOrderID := fmt.Sprintf("gtb-%d-close-%d", e.StrategyID, openSignal.ID)

	var closeSide exchange.OrderSide
	var closePosSide exchange.PositionSide
	if isShort {
		closeSide = exchange.SideBuy
		closePosSide = exchange.PositionSideShort
	} else {
		closeSide = exchange.SideSell
		closePosSide = exchange.PositionSideLong
	}

	start := time.Now()
	result, err := s.Exchange.PlaceOrder(ctx, exchange.PlaceOrderRequest{
		Symbol:        e.Symbol,
		Side:          closeSide,
		PositionSide:  closePosSide,
		ReduceOnly:    true,
		Type:          exchange.OrderTypeMarket,
		Quantity:      float64(order.Quantity),
		ClientOrderID: closeClientOrderID,
	})
	s.observeOrderDuration(e.StrategyName, string(closeSide), start)

	if err != nil {
		if errors.Is(err, exchange.ErrReduceOnlyRejected) && order.StopLossOrderID != "" {
			return s.reconcileAlreadyStoppedPosition(ctx, e, openSignal)
		}
		s.incrementOrderError(e.StrategyName, classifyOrderErrorReason(err))
		s.notify(ctx, s.errorEventExit(e, "PlaceOrder close failed: "+err.Error()))
		// Signal.Status remains Open - a subsequent cycle retries the close.
		return fmt.Errorf("failed to place close order for %s: %w", e.Symbol, err)
	}

	if result.Status == exchange.OrderStatusRejected || result.ExecutedQty == 0 {
		s.incrementOrderError(e.StrategyName, "rejected")
		s.notify(ctx, s.errorEventExit(e, fmt.Sprintf("close order rejected for %s (status=%s)", e.Symbol, result.Status)))
		return fmt.Errorf("close order rejected for symbol %s (status=%s)", e.Symbol, result.Status)
	}

	exitPrice := float32(result.AvgFillPrice)
	exitReason := exitReasonOrDefault(e.ExitReason)
	if exitReason == entities.ExitReasonLiquidation && e.ExitPrice > 0 {
		exitPrice = e.ExitPrice
	}

	exitFilledAt := result.FilledAt
	if exitFilledAt.IsZero() {
		exitFilledAt = time.Now()
	}

	openSignal.Status = entities.SignalStatus(entities.Closed)
	openSignal.Orders[0].ExitPrice = exitPrice
	openSignal.Orders[0].ExitFee = s.calculateExitFee(openSignal.Orders[0], exitPrice)
	openSignal.Orders[0].UpdatedAt = exitFilledAt
	openSignal.Orders[0].IsClosing = true
	openSignal.Orders[0].ExitReason = exitReason

	var gross float32
	if isShort {
		gross = (openSignal.Orders[0].EntryPrice - exitPrice) * float32(openSignal.Orders[0].Quantity)
	} else {
		gross = (exitPrice - openSignal.Orders[0].EntryPrice) * float32(openSignal.Orders[0].Quantity)
	}
	profit := gross - (openSignal.Orders[0].ExitFee + openSignal.Orders[0].EntryFee + openSignal.Orders[0].AccumulatedFunding)
	if exitReason == entities.ExitReasonLiquidation && openSignal.Orders[0].MarginType != entities.Cross {
		if profit < -openSignal.Orders[0].InvestedAmount {
			profit = -openSignal.Orders[0].InvestedAmount
		}
	}
	openSignal.Orders[0].Profit = profit

	err = s.Repository.Update(openSignal)
	if err != nil {
		return err
	}

	credit := openSignal.Orders[0].InvestedAmount + profit
	if credit < 0 {
		credit = 0
	}
	if err := s.AccountUseCase.AddOrder(credit); err != nil {
		return err
	}

	s.notify(ctx, notifier.Event{
		Type:       notifier.EventPositionClosed,
		Timestamp:  time.Now(),
		StrategyID: e.StrategyID,
		Strategy:   e.StrategyName,
		Symbol:     e.Symbol,
		Mode:       e.Mode,
		Message:    fmt.Sprintf("Position closed for %s", e.Symbol),
		Data: map[string]any{
			"entry_price": openSignal.Orders[0].EntryPrice,
			"exit_price":  exitPrice,
			"quantity":    openSignal.Orders[0].Quantity,
			"profit":      profit,
			"exit_reason": exitReason,
		},
	})

	return nil
}

// reconcileAlreadyStoppedPosition handles the race where the resting stop
// already triggered on the exchange between the last price read and the
// cancel attempt (Spec 03). It queries the stop order's own fill data and
// closes the Signal using it, rather than placing a second sell.
func (s SignalUseCase) reconcileAlreadyStoppedPosition(ctx context.Context, e ExitSignal, openSignal entities.Signal) error {
	order := openSignal.Orders[0]

	stopResult, err := s.Exchange.GetOrder(ctx, e.Symbol, order.StopLossOrderID)
	if err != nil {
		s.notify(ctx, s.errorEventExit(e, fmt.Sprintf(
			"could not reconcile already-triggered stop-loss for %s: %v", e.Symbol, err,
		)))
		return fmt.Errorf("failed to reconcile stop-loss order for %s: %w", e.Symbol, err)
	}

	exitPrice := float32(stopResult.AvgFillPrice)
	if e.ExitReason == entities.ExitReasonLiquidation && e.ExitPrice > 0 {
		exitPrice = e.ExitPrice
	}

	exitFilledAt := stopResult.FilledAt
	if exitFilledAt.IsZero() {
		exitFilledAt = time.Now()
	}

	isShort := openSignal.PositionSide == entities.PositionSideShort || order.PositionSide == entities.PositionSideShort

	openSignal.Status = entities.SignalStatus(entities.Closed)
	openSignal.Orders[0].ExitPrice = exitPrice
	openSignal.Orders[0].ExitFee = s.calculateExitFee(openSignal.Orders[0], exitPrice)
	openSignal.Orders[0].UpdatedAt = exitFilledAt
	openSignal.Orders[0].IsClosing = true
	message := fmt.Sprintf("Position closed for %s via exchange stop-loss (reconciled on race)", e.Symbol)
	exitReason := "stop_loss"
	if e.ExitReason == ExitReasonSimulatedStopLoss {
		message = fmt.Sprintf("Position closed for %s via simulated stop-loss (dryrun)", e.Symbol)
		exitReason = ExitReasonSimulatedStopLoss
	} else if e.ExitReason == entities.ExitReasonLiquidation {
		message = fmt.Sprintf("Position closed for %s via liquidation", e.Symbol)
		exitReason = entities.ExitReasonLiquidation
	} else if e.ExitReason != "" {
		exitReason = e.ExitReason
	}
	openSignal.Orders[0].ExitReason = exitReason

	var gross float32
	if isShort {
		gross = (openSignal.Orders[0].EntryPrice - exitPrice) * float32(openSignal.Orders[0].Quantity)
	} else {
		gross = (exitPrice - openSignal.Orders[0].EntryPrice) * float32(openSignal.Orders[0].Quantity)
	}
	profit := gross - (openSignal.Orders[0].ExitFee + openSignal.Orders[0].EntryFee + openSignal.Orders[0].AccumulatedFunding)
	if exitReason == entities.ExitReasonLiquidation && openSignal.Orders[0].MarginType != entities.Cross {
		if profit < -openSignal.Orders[0].InvestedAmount {
			profit = -openSignal.Orders[0].InvestedAmount
		}
	}
	openSignal.Orders[0].Profit = profit

	if err := s.Repository.Update(openSignal); err != nil {
		return err
	}
	credit := openSignal.Orders[0].InvestedAmount + profit
	if credit < 0 {
		credit = 0
	}
	if err := s.AccountUseCase.AddOrder(credit); err != nil {
		return err
	}

	s.notify(ctx, notifier.Event{
		Type:       notifier.EventPositionClosed,
		Timestamp:  time.Now(),
		StrategyID: e.StrategyID,
		Strategy:   e.StrategyName,
		Symbol:     e.Symbol,
		Mode:       e.Mode,
		Message:    message,
		Data: map[string]any{
			"entry_price": openSignal.Orders[0].EntryPrice,
			"exit_price":  exitPrice,
			"quantity":    openSignal.Orders[0].Quantity,
			"profit":      profit,
			"exit_reason": exitReason,
			"reconciled":  true,
		},
	})

	return nil
}

// SettleFunding records an 8-hour funding payment, updates accumulated funding and liquidation price,
// and stamps the last funding time.
func (s SignalUseCase) SettleFunding(symbol string, strategyID uint, fundingPayment float32, newLiqPrice float32, fundingTime time.Time) error {
	openSignal, err := s.Repository.GetOpenSignals(symbol, strategyID)
	if err != nil {
		return err
	}
	if openSignal.ID == 0 || len(openSignal.Orders) == 0 {
		return nil
	}
	openSignal.Orders[0].AccumulatedFunding += fundingPayment
	openSignal.Orders[0].LiquidationPrice = newLiqPrice
	openSignal.Orders[0].LastFundingTime = &fundingTime
	return s.Repository.Update(openSignal)
}

func simulatedLabel(simulated bool) string {
	if simulated {
		return "simulated"
	}
	return "real"
}

func exitReasonOrDefault(reason string) string {
	if reason == "" {
		return "manual"
	}
	return reason
}

func (s SignalUseCase) calculateEntryFee(investedAmount float32) float32 {
	return s.calculateEntryFeeForMarket(investedAmount, "spot")
}

func (s SignalUseCase) calculateExitFee(order entities.Order, exitPrice float32) float32 {
	marketType := "spot"
	if order.Leverage > 1 || order.PositionSide == entities.PositionSideShort || order.LiquidationPrice > 0 {
		marketType = "futures"
	}
	feePct := s.feeRateForMarket(marketType)
	total := float64(order.Quantity) * float64(exitPrice)
	return float32(total * feePct / 100.0)
}

// RealizedPnL sums the net profit (Order.Profit, fees included) of
// strategyID's signals closed in [from, to). Backs the engine's daily loss
// limit (R-01).
func (s SignalUseCase) RealizedPnL(strategyID uint, from, to time.Time) (float64, error) {
	closed, err := s.Repository.ListClosedBetween(context.Background(), strategyID, from, to)
	if err != nil {
		return 0, err
	}
	var total float64
	for _, sig := range closed {
		for _, o := range sig.Orders {
			total += float64(o.Profit)
		}
	}
	return total, nil
}

// closedByModeLister is implemented by the concrete signal repository. It is
// an optional capability (not part of SignalRepository) so existing mocks and
// the in-memory backtest repository keep compiling; without it the account
// circuit breaker reports an error instead of silently passing.
type closedByModeLister interface {
	ListClosedBetweenByMode(ctx context.Context, mode string, from, to time.Time) ([]entities.Signal, error)
}

// AccountRealizedPnL sums the net profit (Order.Profit, fees included) of ALL
// strategies' signals opened under mode and closed in [from, to). Backs the
// engine's account-wide circuit breaker.
func (s SignalUseCase) AccountRealizedPnL(mode string, from, to time.Time) (float64, error) {
	lister, ok := s.Repository.(closedByModeLister)
	if !ok {
		return 0, fmt.Errorf("signal repository cannot aggregate realized PnL by mode")
	}
	closed, err := lister.ListClosedBetweenByMode(context.Background(), mode, from, to)
	if err != nil {
		return 0, err
	}
	var total float64
	for _, sig := range closed {
		for _, o := range sig.Orders {
			total += float64(o.Profit)
		}
	}
	return total, nil
}

type openByModeLister interface {
	ListOpenByMode(ctx context.Context, mode string) ([]entities.Signal, error)
}

// OpenPositionsByMode returns every currently open signal opened under mode
// ("dryrun", "paper", "live"). Backs global concurrency, anti-duplicate
// symbol, and unrealized MtM circuit breakers.
func (s SignalUseCase) OpenPositionsByMode(mode string) ([]entities.Signal, error) {
	lister, ok := s.Repository.(openByModeLister)
	if !ok {
		return nil, fmt.Errorf("signal repository cannot list open positions by mode")
	}
	return lister.ListOpenByMode(context.Background(), mode)
}

type orderExcursionUpdater interface {
	UpdateOrderExcursion(orderID uint, maePct, mfePct, marginMAEPct, marginMFEPct float32) error
}

// UpdateOpenExcursion updates the running intra-trade MAE/MFE (unleveraged %
// and leveraged margin ROE %) on an open live/dryrun order when candleHigh,
// candleLow, or currentClose sets a new extreme. No-op when flat or unchanged.
func (s SignalUseCase) UpdateOpenExcursion(symbol string, strategyID uint, candleHigh, candleLow, currentClose float64) error {
	updater, ok := s.Repository.(orderExcursionUpdater)
	if !ok {
		return nil
	}
	openSig, err := s.Repository.GetOpenSignals(symbol, strategyID)
	if err != nil || openSig.ID == 0 || len(openSig.Orders) == 0 {
		return err
	}
	ord := openSig.Orders[0]
	entry := float64(ord.EntryPrice)
	if entry <= 0 {
		return nil
	}
	isShort := openSig.PositionSide == entities.PositionSideShort || ord.PositionSide == entities.PositionSideShort

	pWorst := candleLow
	pBest := candleHigh
	if isShort {
		pWorst = candleHigh
		pBest = candleLow
	}
	if pWorst <= 0 {
		pWorst = currentClose
	}
	if pBest <= 0 {
		pBest = currentClose
	}
	if pWorst <= 0 || pBest <= 0 {
		return nil
	}

	var advPct, favPct float64
	if !isShort {
		if pWorst < entry {
			advPct = (entry - pWorst) / entry * 100.0
		}
		if pBest > entry {
			favPct = (pBest - entry) / entry * 100.0
		}
	} else {
		if pWorst > entry {
			advPct = (pWorst - entry) / entry * 100.0
		}
		if pBest < entry {
			favPct = (entry - pBest) / entry * 100.0
		}
	}

	qty := float64(ord.Quantity)
	margin := float64(ord.InitialMargin)
	if margin <= 0 {
		margin = float64(ord.InvestedAmount)
	}
	if margin <= 0 {
		lev := float64(ord.Leverage)
		if lev < 1 {
			lev = 1
		}
		margin = (entry * qty) / lev
	}

	var worstPnL, bestPnL float64
	if !isShort {
		worstPnL = (pWorst-entry)*qty - float64(ord.EntryFee) - float64(ord.AccumulatedFunding)
		bestPnL = (pBest-entry)*qty - float64(ord.EntryFee) - float64(ord.AccumulatedFunding)
	} else {
		worstPnL = (entry-pWorst)*qty - float64(ord.EntryFee) - float64(ord.AccumulatedFunding)
		bestPnL = (entry-pBest)*qty - float64(ord.EntryFee) - float64(ord.AccumulatedFunding)
	}

	var marginMAE, marginMFE float64
	if margin > 0 {
		if worstPnL < 0 {
			marginMAE = (-worstPnL / margin) * 100.0
			if ord.MarginType != entities.Cross && marginMAE > 100.0 {
				marginMAE = 100.0
			}
		}
		if bestPnL > 0 {
			marginMFE = (bestPnL / margin) * 100.0
		}
	}

	newMAE := math.Max(float64(ord.MAEPct), advPct)
	newMFE := math.Max(float64(ord.MFEPct), favPct)
	newMarginMAE := math.Max(float64(ord.MarginMAEPct), marginMAE)
	newMarginMFE := math.Max(float64(ord.MarginMFEPct), marginMFE)

	// Skip DB write when no new excursion extreme occurred.
	if float32(newMAE) <= ord.MAEPct && float32(newMFE) <= ord.MFEPct &&
		float32(newMarginMAE) <= ord.MarginMAEPct && float32(newMarginMFE) <= ord.MarginMFEPct {
		return nil
	}
	return updater.UpdateOrderExcursion(ord.ID, float32(newMAE), float32(newMFE), float32(newMarginMAE), float32(newMarginMFE))
}

func (s SignalUseCase) GetOpenSignal(symbol string, strategyId uint) (entities.Signal, error) {
	openSignal, err := s.Repository.GetOpenSignals(symbol, strategyId)
	if err != nil {
		return entities.Signal{}, err
	}
	if openSignal.ID == 0 {
		return entities.Signal{}, nil
	}
	return openSignal, nil
}

func (s SignalUseCase) GetAll(ctx context.Context) ([]entities.Signal, error) {
	signals, err := s.Repository.GetAll()
	return signals, err
}

func (s SignalUseCase) GetAllOpen(ctx context.Context) ([]entities.Signal, error) {
	return s.Repository.GetAllOpenSignals()
}

func (s SignalUseCase) GetAllClosed(ctx context.Context) ([]entities.Signal, error) {
	return s.Repository.GetAllClosedSignals()
}

func (s SignalUseCase) GetByID(ctx context.Context, id uint) (entities.Signal, error) {
	signal, err := s.Repository.GetByID(id)
	return signal, err
}

func (s SignalUseCase) Close(ctx context.Context, id uint) error {
	signal, err := s.Repository.GetByID(id)

	if err != nil {
		return err
	}

	if signal.Status == entities.SignalStatus(entities.Closed) {
		return fmt.Errorf("Signal is already closed")
	}

	prices, err := s.Exchange.ListTickerPrices(ctx, signal.Symbol)
	if err != nil {
		return err
	}
	if len(prices) == 0 {
		return fmt.Errorf("no ticker prices found for symbol %s", signal.Symbol)
	}

	uc := s
	if len(signal.Orders) > 0 && exchange.IsSimulatedOrderID(signal.Orders[0].BrokerOrderID) && !exchange.IsSimulatedClient(s.Exchange) {
		dryEx := exchange.NewDryRunExchange(s.Exchange, 0.05, s.Metrics)
		uc = NewSignalUseCase(s.Repository, s.AccountUseCase, dryEx, s.Notifier, nil, s.Sizer)
		uc.FeePct = s.FeePct
	}

	return uc.GenerateSellSignal(ExitSignal{
		Symbol:       signal.Symbol,
		StrategyID:   signal.StrategyID,
		StrategyName: signal.Strategy.Name,
		Mode:         signal.Mode,
		ExitPrice:    float32(prices[0].Price),
		ExitReason:   "manual",
	})
}

func (s SignalUseCase) observeOrderDuration(strategyName, side string, start time.Time) {
	if s.Metrics == nil {
		return
	}
	s.Metrics.ObserveHistogram(metricOrderDuration, map[string]string{
		"strategy": strategyName,
		"side":     side,
	}, time.Since(start).Seconds())
}

func (s SignalUseCase) incrementOrderError(strategyName, reason string) {
	if s.Metrics == nil {
		return
	}
	s.Metrics.IncrementCounter(metricOrderErrors, map[string]string{
		"strategy": strategyName,
		"reason":   reason,
	})
}

func (s SignalUseCase) notify(ctx context.Context, event notifier.Event) {
	if s.Notifier == nil {
		return
	}
	_ = s.Notifier.Send(ctx, event)
}

func (s SignalUseCase) errorEvent(e EntrySignal, message string) notifier.Event {
	return notifier.Event{
		Type:       notifier.EventStrategyError,
		Timestamp:  time.Now(),
		StrategyID: e.StrategyID,
		Strategy:   e.StrategyName,
		Symbol:     e.Symbol,
		Mode:       e.Mode,
		Message:    message,
		Data:       map[string]any{"error": message, "context": "GenerateBuySignal"},
	}
}

func (s SignalUseCase) errorEventExit(e ExitSignal, message string) notifier.Event {
	return notifier.Event{
		Type:       notifier.EventStrategyError,
		Timestamp:  time.Now(),
		StrategyID: e.StrategyID,
		Strategy:   e.StrategyName,
		Symbol:     e.Symbol,
		Mode:       e.Mode,
		Message:    message,
		Data:       map[string]any{"error": message, "context": "GenerateSellSignal"},
	}
}

// classifyOrderErrorReason derives an order_execution_errors_total{reason}
// label from an ExchangeClient error without importing any exchange SDK
// type - the ACL sentinel errors (internal/exchange/errors.go) are the only
// contract this package depends on (Spec 11's "reason: derived from ... the
// error type").
func classifyOrderErrorReason(err error) string {
	switch {
	case errors.Is(err, exchange.ErrInsufficientBalance):
		return "insufficient_balance"
	case errors.Is(err, exchange.ErrFilterViolation):
		return "filter_violation"
	case errors.Is(err, exchange.ErrOrderRejected):
		return "rejected"
	default:
		return "network_error"
	}
}
