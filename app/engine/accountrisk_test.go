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
