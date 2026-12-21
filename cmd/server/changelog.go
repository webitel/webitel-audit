package server

import (
	"log/slog"

	"go.uber.org/fx"

	"github.com/webitel/webitel-go-kit/infra/pubsub/rabbitmq"
	"github.com/webitel/webitel-go-kit/infra/webitel/logger"
	loggerfx "github.com/webitel/webitel-go-kit/infra/webitel/logger/fx"
	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-audit/config"
)

// changeLog provides the logger client of the rating change log; without pubsub.url it provides none and logging is off.
func changeLog(cfg *config.Config) fx.Option {
	if cfg.Pubsub.URL == "" {
		return fx.Invoke(func(l *slog.Logger) { l.Warn("pubsub.url is not set: the change log of ratings is off") })
	}

	return fx.Module("changelog",
		fx.Provide(fx.Annotate(newPublisher, fx.As(new(logger.Publisher)))),
		loggerfx.Module(),
		// Built before the gRPC server, so the publisher closes after it and the last changes are still sent.
		fx.Invoke(func(*logger.Client) {}),
	)
}

func newPublisher(lc fx.Lifecycle, cfg *config.Config) (*rabbitmq.MessagePublisher, error) {
	rc, err := rabbitmq.NewConfig(cfg.Pubsub.URL, rabbitmq.WithLazyConnect(true))
	if err != nil {
		return nil, errors.New("change log: invalid pubsub config", errors.WithCause(err))
	}

	conn, err := rabbitmq.NewConnection(rc, nil)
	if err != nil {
		return nil, errors.New("change log: connect to the broker", errors.WithCause(err))
	}

	pc, err := rabbitmq.NewPublisherConfig()
	if err != nil {
		return nil, errors.New("change log: publisher config", errors.WithCause(err))
	}

	pub, err := rabbitmq.NewPublisher(conn, pc, nil)
	if err != nil {
		_ = conn.Close()

		return nil, errors.New("change log: publisher", errors.WithCause(err))
	}

	lc.Append(fx.StopHook(func() error {
		_ = pub.Close()

		return conn.Close()
	}))

	return pub, nil
}
