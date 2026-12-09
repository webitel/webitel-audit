package changelog

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/fx/fxtest"

	"github.com/webitel/webitel-audit/config"
)

// A broker that is down at start does not stop the service: the connection is retried in the background.
func TestProvideBrokerDown(t *testing.T) {
	cfg := &config.Config{}
	cfg.Pubsub.URL = "amqp://guest:guest@127.0.0.1:1/"

	lc := fxtest.NewLifecycle(t)
	log, err := provide(lc, cfg)
	require.NoError(t, err)
	require.NotNil(t, log)

	lc.RequireStart().RequireStop()
}
