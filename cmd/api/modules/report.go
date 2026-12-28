package modules

import (
	reporthandler "go-trade-bot/app/handler/web/report"
	"go-trade-bot/app/repository/agentplatform"
	signalrepo "go-trade-bot/app/repository/signal"
	reportuc "go-trade-bot/app/usecase/report"

	"go.uber.org/fx"
	"gorm.io/gorm"
)

// ReportModule wires the cross-strategy institutional live/dryrun report
// endpoints (/api/reports/*).
var ReportModule = fx.Module("report",
	fx.Provide(
		func(db *gorm.DB) *reportuc.UseCase {
			return reportuc.NewUseCase(
				signalrepo.NewSignalRepository(db),
				agentplatform.NewGormRepository(db),
			)
		},
		func(u *reportuc.UseCase) reporthandler.UseCase { return u },
	),
)
