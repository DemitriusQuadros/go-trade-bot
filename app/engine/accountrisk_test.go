package engine_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"go-trade-bot/app/engine"
	"go-trade-bot/app/engine/mocks"
	"go-trade-bot/app/entities"
	"go-trade-bot/app/strategies"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// accountPnLUseCase adds the optional AccountRealizedPnL capability to the
// engine's SignalUseCase mock.
type accountPnLUseCase struct {
	*mocks.SignalUseCase
	pnl   float64
	err   error
	calls int
}

func (a *accountPnLUseCase) AccountRealizedPnL(mode string, from, to time.Time) (float64, error) {
	a.calls++
	return a.pnl, a.err
}

func accountRiskStrategy() *mocks.Strategy {
	s := new(mocks.Strategy)
	s.On("Before", mock.Anything).Return()
	s.On("After", mock.Anything).Return()
	return s
}

func TestEngine_Run_AccountCircuitBreaker_BlocksEntries(t *testing.T) {
	e, signalUC, accountReader, exchangeClient, notifySender := newTestEngine()
	stubCandleFetches(exchangeClient, "BTCUSDT")
	accountReader.On("GetAccount").Return(entities.Account{Amount: 1000}, nil)
	signalUC.On("GetOpenSignal", "BTCUSDT", uint(1)).Return(entities.Signal{}, nil)
	notifySender.On("Send", mock.Anything, mock.Anything).Return(nil).Maybe()

	wrapped := &accountPnLUseCase{SignalUseCase: signalUC, pnl: -25}
	e.SignalUseCase = wrapped
	e.Risk = engine.RiskLimits{MaxAccountDailyLossUSD: 20}

	strategy := accountRiskStrategy()
	require.NoError(t, e.Run(context.Background(), strategy, dbStrategyFixture(), "BTCUSDT", strategies.ModeDryRun))

	strategy.AssertNotCalled(t, "ShouldLong", mock.Anything)
	signalUC.AssertNotCalled(t, "GenerateBuySignal", mock.Anything)
	require.Equal(t, 1, wrapped.calls)
}

func TestEngine_Run_AccountCircuitBreaker_BelowLimitStillTrades(t *testing.T) {
	e, signalUC, accountReader, exchangeClient, _ := newTestEngine()
	stubCandleFetches(exchangeClient, "BTCUSDT")
	accountReader.On("GetAccount").Return(entities.Account{Amount: 1000}, nil)
	signalUC.On("GetOpenSignal", "BTCUSDT", uint(1)).Return(entities.Signal{}, nil)
	signalUC.On("GenerateBuySignal", mock.Anything).Return(nil).Once()

	e.SignalUseCase = &accountPnLUseCase{SignalUseCase: signalUC, pnl: -19.99}
	e.Risk = engine.RiskLimits{MaxAccountDailyLossUSD: 20}

	strategy := accountRiskStrategy()
	strategy.On("ShouldLong", mock.Anything).Return(true)
	strategy.On("GoLong", mock.Anything).Return(strategies.Signal{Buy: &strategies.Order{Qty: 1, Price: 100}})

	require.NoError(t, e.Run(context.Background(), strategy, dbStrategyFixture(), "BTCUSDT", strategies.ModeDryRun))
	signalUC.AssertCalled(t, "GenerateBuySignal", mock.Anything)
}

// A failed ledger read must block entries (fail closed) and surface the error.
func TestEngine_Run_AccountCircuitBreaker_FailsClosed(t *testing.T) {
	e, signalUC, accountReader, exchangeClient, _ := newTestEngine()
	stubCandleFetches(exchangeClient, "BTCUSDT")
	accountReader.On("GetAccount").Return(entities.Account{Amount: 1000}, nil)
	signalUC.On("GetOpenSignal", "BTCUSDT", uint(1)).Return(entities.Signal{}, nil)

	e.SignalUseCase = &accountPnLUseCase{SignalUseCase: signalUC, err: errors.New("db down")}
	e.Risk = engine.RiskLimits{MaxAccountDailyLossUSD: 20}

	strategy := accountRiskStrategy()
	err := e.Run(context.Background(), strategy, dbStrategyFixture(), "BTCUSDT", strategies.ModeDryRun)
	require.Error(t, err)
	strategy.AssertNotCalled(t, "ShouldLong", mock.Anything)
	signalUC.AssertNotCalled(t, "GenerateBuySignal", mock.Anything)
}

// Limit unset: the account ledger is never queried.
func TestEngine_Run_AccountCircuitBreaker_DisabledDoesNotQuery(t *testing.T) {
	e, signalUC, accountReader, exchangeClient, _ := newTestEngine()
	stubCandleFetches(exchangeClient, "BTCUSDT")
	accountReader.On("GetAccount").Return(entities.Account{Amount: 1000}, nil)
	signalUC.On("GetOpenSignal", "BTCUSDT", uint(1)).Return(entities.Signal{}, nil)

	wrapped := &accountPnLUseCase{SignalUseCase: signalUC, pnl: -1000}
	e.SignalUseCase = wrapped

	strategy := accountRiskStrategy()
	strategy.On("ShouldLong", mock.Anything).Return(false)
	strategy.On("ShouldShort", mock.Anything).Return(false)

	require.NoError(t, e.Run(context.Background(), strategy, dbStrategyFixture(), "BTCUSDT", strategies.ModeDryRun))
	require.Equal(t, 0, wrapped.calls)
}

type accountRiskUseCase struct {
	*mocks.SignalUseCase
	pnl     float64
	pnlErr  error
	open    []entities.Signal
	openErr error
}

func (a *accountRiskUseCase) AccountRealizedPnL(mode string, from, to time.Time) (float64, error) {
	return a.pnl, a.pnlErr
}

func (a *accountRiskUseCase) OpenPositionsByMode(mode string) ([]entities.Signal, error) {
	return a.open, a.openErr
}

func TestEngine_Run_GlobalRiskGuards_MaxPositionsAndDuplicateSymbol(t *testing.T) {
	// 1. MaxConcurrentPositions reached -> blocks entries.
	e, signalUC, accountReader, exchangeClient, _ := newTestEngine()
	stubCandleFetches(exchangeClient, "ETHUSDT")
	accountReader.On("GetAccount").Return(entities.Account{Amount: 1000}, nil)
	signalUC.On("GetOpenSignal", "ETHUSDT", uint(1)).Return(entities.Signal{}, nil)

	e.SignalUseCase = &accountRiskUseCase{
		SignalUseCase: signalUC,
		open: []entities.Signal{
			{ID: 1, Symbol: "SOLUSDT", StrategyID: 5, Status: entities.Open},
			{ID: 2, Symbol: "NEARUSDT", StrategyID: 7, Status: entities.Open},
		},
	}
	e.Risk = engine.RiskLimits{MaxConcurrentPositions: 2}
	strat := accountRiskStrategy()
	require.NoError(t, e.Run(context.Background(), strat, dbStrategyFixture(), "ETHUSDT", strategies.ModeDryRun))
	strat.AssertNotCalled(t, "ShouldLong", mock.Anything)

	// 2. PreventDuplicateSymbol blocks SOLUSDT when another strategy holds SOLUSDT.
	e2, signalUC2, accountReader2, exchangeClient2, _ := newTestEngine()
	stubCandleFetches(exchangeClient2, "SOLUSDT")
	accountReader2.On("GetAccount").Return(entities.Account{Amount: 1000}, nil)
	signalUC2.On("GetOpenSignal", "SOLUSDT", uint(1)).Return(entities.Signal{}, nil)

	e2.SignalUseCase = &accountRiskUseCase{
		SignalUseCase: signalUC2,
		open: []entities.Signal{
			{ID: 1, Symbol: "SOLUSDT", StrategyID: 5, Status: entities.Open},
		},
	}
	e2.Risk = engine.RiskLimits{PreventDuplicateSymbol: true}
	strat2 := accountRiskStrategy()
	require.NoError(t, e2.Run(context.Background(), strat2, dbStrategyFixture(), "SOLUSDT", strategies.ModeDryRun))
	strat2.AssertNotCalled(t, "ShouldLong", mock.Anything)
}

func TestEngine_Run_GlobalRiskGuards_UnrealizedMtMDailyLossHalts(t *testing.T) {
	e, signalUC, accountReader, exchangeClient, notifySender := newTestEngine()
	// stubCandleFetches returns candle Close=100 for BTCUSDT.
	stubCandleFetches(exchangeClient, "BTCUSDT")
	accountReader.On("GetAccount").Return(entities.Account{Amount: 1000}, nil)
	signalUC.On("GetOpenSignal", "BTCUSDT", uint(1)).Return(entities.Signal{}, nil)
	notifySender.On("Send", mock.Anything, mock.Anything).Return(nil).Maybe()

	// Realized daily loss is only -$10 (below $20 limit), but open BTCUSDT long
	// entered at 215 vs latest candle close 199 is down -$16 unrealized -> total -$26 >= $20 limit!
	e.SignalUseCase = &accountRiskUseCase{
		SignalUseCase: signalUC,
		pnl:           -10,
		open: []entities.Signal{{
			ID: 99, Symbol: "BTCUSDT", StrategyID: 7, Status: entities.Open, PositionSide: entities.PositionSideLong,
			Orders: []entities.Order{{
				PositionSide:  entities.PositionSideLong,
				EntryPrice:    215,
				Quantity:      1,
				InitialMargin: 215,
				MarginType:    entities.Isolated,
			}},
		}},
	}
	e.Risk = engine.RiskLimits{
		MaxAccountDailyLossUSD:       20,
		IncludeUnrealizedInDailyLoss: true,
	}

	strat := accountRiskStrategy()
	require.NoError(t, e.Run(context.Background(), strat, dbStrategyFixture(), "BTCUSDT", strategies.ModeDryRun))
	strat.AssertNotCalled(t, "ShouldLong", mock.Anything)
	signalUC.AssertNotCalled(t, "GenerateBuySignal", mock.Anything)
}
