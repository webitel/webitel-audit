package changelog

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
)

type published struct {
	exchange, key string
	body          []byte
}

type fakePublisher struct {
	got []published
	err error
}

func (f *fakePublisher) Publish(_ context.Context, exchange, key string, body []byte) error {
	f.got = append(f.got, published{exchange, key, body})

	return f.err
}

func newLogger(t *testing.T, pub *fakePublisher) *Logger {
	t.Helper()

	l, err := New(pub)
	require.NoError(t, err)

	l.sync = true

	return l
}

// The message goes to the exchange "logger" under the object "calls", keyed by the call id.
func TestRecordPublishesUnderCalls(t *testing.T) {
	pub := &fakePublisher{}
	call := uuid.New()
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-real-ip", "10.1.2.3"))

	newLogger(t, pub).Record(ctx, Event{
		DomainID: 5, UserID: 7, Action: Update, CallID: call, Record: json.RawMessage(`{"id":"9"}`),
	})

	require.Len(t, pub.got, 1)
	assert.Equal(t, "logger", pub.got[0].exchange)
	assert.Equal(t, "logger.5.calls", pub.got[0].key)

	// The wire format of the logger service (logger_client) is camelCase by its contract.
	var msg struct {
		RequiredFields struct {
			UserID int    `json:"userId"` //nolint:tagliatelle // logger wire format
			UserIP string `json:"userIp"` //nolint:tagliatelle // logger wire format
			Action string `json:"action"`
		} `json:"requiredFields"` //nolint:tagliatelle // logger wire format
		Records []struct {
			ID       string          `json:"id"`
			NewState json.RawMessage `json:"newState"` //nolint:tagliatelle // logger wire format
		} `json:"records"`
	}

	require.NoError(t, json.Unmarshal(pub.got[0].body, &msg))
	assert.Equal(t, 7, msg.RequiredFields.UserID)
	assert.Equal(t, "10.1.2.3", msg.RequiredFields.UserIP)
	assert.Equal(t, "update", msg.RequiredFields.Action)
	require.Len(t, msg.Records, 1)
	assert.Equal(t, call.String(), msg.Records[0].ID)
	assert.JSONEq(t, `{"id":"9"}`, string(msg.Records[0].NewState))
}

// Create, update and delete of a rating are all logged as an "update" of the call.
func TestRecordActionIsAlwaysUpdate(t *testing.T) {
	for _, a := range []Action{Create, Update, Delete} {
		pub := &fakePublisher{}
		newLogger(t, pub).Record(context.Background(), Event{
			DomainID: 1, UserID: 2, Action: a, CallID: uuid.New(), Record: json.RawMessage(`{}`),
		})

		require.Len(t, pub.got, 1, a)
		assert.Contains(t, string(pub.got[0].body), `"action":"update"`, a)
	}
}

// A failing broker never reaches the caller: Record has no result and does not panic.
func TestRecordSwallowsPublishError(t *testing.T) {
	pub := &fakePublisher{err: errors.New("broker down")}

	assert.NotPanics(t, func() {
		newLogger(t, pub).Record(context.Background(), Event{
			DomainID: 1, UserID: 2, Action: Delete, CallID: uuid.New(),
		})
	})
	assert.Len(t, pub.got, 1)
}

func TestClientIP(t *testing.T) {
	withMD := func(kv ...string) context.Context {
		return metadata.NewIncomingContext(context.Background(), metadata.Pairs(kv...))
	}
	peerCtx := peer.NewContext(context.Background(), &peer.Peer{Addr: &net.TCPAddr{IP: net.ParseIP("192.168.0.9"), Port: 5555}})

	assert.Equal(t, "1.1.1.1", clientIP(withMD("x-real-ip", "1.1.1.1", "x-forwarded-for", "2.2.2.2")))
	assert.Equal(t, "2.2.2.2", clientIP(withMD("x-forwarded-for", "2.2.2.2, 10.0.0.1")))
	assert.Equal(t, "192.168.0.9", clientIP(peerCtx))
	assert.Equal(t, noIP, clientIP(context.Background()))
}

type blockingPublisher struct{ release chan struct{} }

func (b blockingPublisher) Publish(ctx context.Context, _, _ string, _ []byte) error {
	select {
	case <-b.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Wait holds the stop hook until a background send ends, and gives up when its context does.
func TestWaitForBackgroundSends(t *testing.T) {
	pub := blockingPublisher{release: make(chan struct{})}
	l, err := New(pub)
	require.NoError(t, err)

	l.Record(context.Background(), Event{DomainID: 1, UserID: 1, CallID: uuid.New(), Record: json.RawMessage(`{}`)})

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	require.ErrorIs(t, l.Wait(ctx), context.DeadlineExceeded, "the send is still blocked")

	close(pub.release)
	require.NoError(t, l.Wait(context.Background()))
}
