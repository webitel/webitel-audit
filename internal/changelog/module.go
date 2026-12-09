package changelog

import (
	"context"
	"log/slog"

	amqp "github.com/rabbitmq/amqp091-go"
	"go.uber.org/fx"

	"github.com/webitel/webitel-go-kit/infra/pubsub/rabbitmq"
	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-audit/config"
)

var Module = fx.Module("changelog", fx.Provide(provide))

type amqpPublisher struct{ rabbitmq.Publisher }

func (p amqpPublisher) Publish(ctx context.Context, exchange, routingKey string, body []byte) error {
	return p.Publisher.Publish(ctx, exchange, routingKey, body, amqp.Table(nil))
}

func provide(lc fx.Lifecycle, cfg *config.Config) (Recorder, error) {
	if cfg.Pubsub.URL == "" {
		slog.Warn("pubsub.url is not set: the change log of call ratings is off")

		return Nop{}, nil
	}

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
		return nil, errors.New("change log: publisher", errors.WithCause(err))
	}

	log, err := New(amqpPublisher{pub})
	if err != nil {
		_ = pub.Close()
		_ = conn.Close()

		return nil, err
	}

	lc.Append(fx.StopHook(func(ctx context.Context) error {
		if err := log.Wait(ctx); err != nil {
			slog.Warn("change log: stopped before every send finished", "err", err)
		}

		_ = pub.Close()

		return conn.Close()
	}))

	return log, nil
}
