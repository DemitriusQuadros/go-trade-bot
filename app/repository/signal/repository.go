package repository

import (
	"context"
	"time"

	"go-trade-bot/app/entities"

	"gorm.io/gorm"
)

type SignalRepository struct {
	db *gorm.DB
}

func NewSignalRepository(db *gorm.DB) SignalRepository {
	return SignalRepository{
		db: db,
	}
}

func (r SignalRepository) Create(signal entities.Signal) error {
	return r.db.Create(&signal).Error
}

func (r SignalRepository) GetOpenSignals(symbol string, strategyId uint) (entities.Signal, error) {
	var signals []entities.Signal
	err := r.db.
		Preload("Orders").
		Where("symbol = ? AND status = ? AND strategy_id = ?", symbol, entities.Open, strategyId).
		Find(&signals).Error

	if len(signals) == 0 {
		return entities.Signal{}, nil
	}
	return signals[0], err
}

func (r SignalRepository) GetOpenSignalsBySide(symbol string, strategyId uint, side entities.PositionSideType) (entities.Signal, error) {
	var signals []entities.Signal
	err := r.db.
		Preload("Orders").
		Where("symbol = ? AND status = ? AND strategy_id = ? AND position_side = ?", symbol, entities.Open, strategyId, side).
		Find(&signals).Error

	if len(signals) == 0 {
		return entities.Signal{}, nil
	}
	return signals[0], err
}

func (r SignalRepository) GetAllOpenSignals() ([]entities.Signal, error) {
	var signals []entities.Signal
	err := r.db.
		Preload("Orders").
		Preload("Strategy").
		Where("status = ?", entities.Open).
		Order("id DESC").
		Find(&signals).Error

	if err != nil {
		return nil, err
	}
	return signals, nil
}

func (r SignalRepository) GetAllClosedSignals() ([]entities.Signal, error) {
	var signals []entities.Signal
	err := r.db.
		Preload("Orders").
		Preload("Strategy").
		Where("status = ?", entities.Closed).
		Order("id DESC").
		Find(&signals).Error

	if err != nil {
		return nil, err
	}
	return signals, nil
}

func (r SignalRepository) Update(signal entities.Signal) error {
	err := r.db.Save(&signal).Error

	if err != nil {
		return err
	}
	order := signal.Orders[0]
	return r.db.Save(&order).Error
}

func (r SignalRepository) GetByID(id uint) (entities.Signal, error) {
	var signal entities.Signal
	err := r.db.
		Preload("Orders").
		First(&signal, id).Error
	return signal, err
}

func (r SignalRepository) GetAll() ([]entities.Signal, error) {
	var signals []entities.Signal
	err := r.db.
		Preload("Orders").
		Preload("Strategy").
		Order("id DESC").
		Find(&signals).Error

	if err != nil {
		return nil, err
	}
	return signals, nil
}

// ListClosedSince returns strategyID's closed signals (with orders) that
// were opened at or after since, oldest first - the forward-test evidence
// source for agents-platform Phase B's propose_promotion.
func (r SignalRepository) ListClosedSince(ctx context.Context, strategyID uint, since time.Time) ([]entities.Signal, error) {
	var signals []entities.Signal
	err := r.db.WithContext(ctx).
		Preload("Orders").
		Where("strategy_id = ? AND status = ? AND created_at >= ?", strategyID, entities.Closed, since).
		Order("id ASC").
		Find(&signals).Error
	return signals, err
}

// UpdateSimStopEvaluatedAt persists the dryrun simulated-stop watermark
// (fix-01): the OpenTime of the last closed candle evaluated against the
// order's StopLossPrice. Only that one column is written.
func (r SignalRepository) UpdateSimStopEvaluatedAt(orderID uint, evaluatedAt time.Time) error {
	return r.db.Model(&entities.Order{}).
		Where("id = ?", orderID).
		Update("sim_stop_evaluated_at", evaluatedAt).Error
}

// UpdateFundingWatermark persists the futures funding watermark and updated liquidation price on the order row.
func (r SignalRepository) UpdateFundingWatermark(orderID uint, accumulatedFunding float32, liquidationPrice float32, lastFundingTime time.Time) error {
	return r.db.Model(&entities.Order{}).
		Where("id = ?", orderID).
		Updates(map[string]interface{}{
			"accumulated_funding": accumulatedFunding,
			"liquidation_price":   liquidationPrice,
			"last_funding_time":    lastFundingTime,
		}).Error
}

// ListClosedBetween returns strategyID's closed signals (with orders) whose
// close time (UpdatedAt, set when the position is closed - the same basis
// GetPerformanceInRange uses via orders.updated_at) is in [from, to), oldest
// close first. Read by cmd/agent's drawdown sweeper (agents-platform C-01
// §2.2).
func (r SignalRepository) ListClosedBetween(ctx context.Context, strategyID uint, from, to time.Time) ([]entities.Signal, error) {
	var signals []entities.Signal
	err := r.db.WithContext(ctx).
		Preload("Orders").
		Where("strategy_id = ? AND status = ? AND updated_at >= ? AND updated_at < ?", strategyID, entities.Closed, from, to).
		Order("updated_at ASC, id ASC").
		Find(&signals).Error
	return signals, err
}

// ListClosedBetweenByMode is ListClosedBetween across ALL strategies, limited
// to signals opened under the given effective mode ("live", "paper",
// "dryrun"). Backs the engine's account-wide circuit breaker.
func (r SignalRepository) ListClosedBetweenByMode(ctx context.Context, mode string, from, to time.Time) ([]entities.Signal, error) {
	var signals []entities.Signal
	err := r.db.WithContext(ctx).
		Preload("Orders").
		Where("mode = ? AND status = ? AND updated_at >= ? AND updated_at < ?", mode, entities.Closed, from, to).
		Order("updated_at ASC, id ASC").
		Find(&signals).Error
	return signals, err
}

// ListOpenByMode returns every currently open signal (with preloaded orders)
// opened under the given execution mode ("dryrun", "paper", "live"). Backs
// global concurrency, anti-duplicate symbol, and unrealized MtM circuit breakers.
func (r SignalRepository) ListOpenByMode(ctx context.Context, mode string) ([]entities.Signal, error) {
	var signals []entities.Signal
	err := r.db.WithContext(ctx).
		Preload("Orders").
		Where("mode = ? AND status = ?", mode, entities.Open).
		Order("id ASC").
		Find(&signals).Error
	return signals, err
}

// ListClosedFiltered returns closed signals (with Orders and Strategy preloaded)
// closed in [from, to), optionally filtered by mode, strategyID, and symbol.
// Oldest close first - backs cross-strategy live/dryrun institutional reports.
func (r SignalRepository) ListClosedFiltered(ctx context.Context, mode string, strategyID uint, symbol string, from, to time.Time) ([]entities.Signal, error) {
	q := r.db.WithContext(ctx).
		Preload("Orders").
		Preload("Strategy").
		Where("status = ?", entities.Closed)
	if mode != "" {
		q = q.Where("mode = ?", mode)
	}
	if strategyID > 0 {
		q = q.Where("strategy_id = ?", strategyID)
	}
	if symbol != "" {
		q = q.Where("symbol = ?", symbol)
	}
	if !from.IsZero() {
		q = q.Where("updated_at >= ?", from)
	}
	if !to.IsZero() {
		q = q.Where("updated_at < ?", to)
	}
	var signals []entities.Signal
	err := q.Order("updated_at ASC, id ASC").Find(&signals).Error
	return signals, err
}

// UpdateOrderExcursion persists running intra-trade MAE/MFE (price % and
// leveraged margin ROE %) onto an open live/dryrun order row.
func (r SignalRepository) UpdateOrderExcursion(orderID uint, maePct, mfePct, marginMAEPct, marginMFEPct float32) error {
	return r.db.Model(&entities.Order{}).
		Where("id = ?", orderID).
		Updates(map[string]interface{}{
			"mae_pct":        maePct,
			"mfe_pct":        mfePct,
			"margin_mae_pct": marginMAEPct,
			"margin_mfe_pct": marginMFEPct,
		}).Error
}

// LastOpenedAt returns when strategyID's most recent signal was opened, or
// nil if it has none (C-01 §2.2 no_signal sweeper).
func (r SignalRepository) LastOpenedAt(ctx context.Context, strategyID uint) (*time.Time, error) {
	var s entities.Signal
	res := r.db.WithContext(ctx).Where("strategy_id = ?", strategyID).Order("created_at DESC").Limit(1).Find(&s)
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, nil
	}
	t := s.CreatedAt
	return &t, nil
}
