package changelog

import (
	"context"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"

	wlogger "github.com/webitel/webitel-go-kit/infra/logger_client"
)

type Action string

const (
	Create Action = "create"
	Update Action = "update"
	Delete Action = "delete"
)

type Event struct {
	DomainID int64
	UserID   int64
	Action   Action
	CallID   uuid.UUID
	Record   any
}

type Recorder interface {
	Record(ctx context.Context, e Event)
}

type Nop struct{}

func (Nop) Record(context.Context, Event) {}

// objectCalls is the logger object of the change log: the rating changes of a call are kept in the history of the call.
const objectCalls = "calls"

// sendTimeout bounds one send; it runs outside the request, so a slow broker never delays a response.
const sendTimeout = 10 * time.Second

// noIP stands in when the request carries no address: the logger refuses a message without one.
const noIP = "0.0.0.0"

type Logger struct {
	log *wlogger.ObjectedLogger
	// sync makes Record wait for the send; tests only.
	sync bool
	// sends counts the background sends, so the stop hook can wait for them.
	sends sync.WaitGroup
}

var _ Recorder = (*Logger)(nil)

func New(pub wlogger.Publisher) (*Logger, error) {
	client, err := wlogger.New(pub)
	if err != nil {
		return nil, err
	}

	obj, err := client.GetObjectedLogger(objectCalls)
	if err != nil {
		return nil, err
	}

	return &Logger{log: obj}, nil
}

// Record sends the event in the background and only logs a failure.
func (l *Logger) Record(ctx context.Context, e Event) {
	ip := clientIP(ctx)
	ctx = context.WithoutCancel(ctx)

	send := func() {
		ctx, cancel := context.WithTimeout(ctx, sendTimeout)
		defer cancel()

		if err := l.send(ctx, e, ip); err != nil {
			slog.Error("send the change log of a rating", "action", e.Action, "call_id", e.CallID, "err", err)
		}
	}

	if l.sync {
		send()

		return
	}

	l.sends.Add(1)

	go func() {
		defer l.sends.Done()

		send()
	}()
}

func (l *Logger) Wait(ctx context.Context) error {
	done := make(chan struct{})

	go func() {
		l.sends.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *Logger) send(ctx context.Context, e Event, ip string) error {
	// Create, update and delete of a rating are all an "update" of the call, with the rating as the new state.
	msg, err := wlogger.NewMessage(e.UserID, ip, wlogger.UpdateAction, e.CallID.String(), e.Record)
	if err != nil {
		return err
	}

	_, err = l.log.SendContext(ctx, e.DomainID, msg)

	return err
}

// clientIP is the caller's address as the gateway passes it (x-real-ip, x-forwarded-for), else the peer's.
func clientIP(ctx context.Context) string {
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		for _, key := range []string{"x-real-ip", "x-forwarded-for"} {
			v := md.Get(key)
			if len(v) == 0 {
				continue
			}

			// x-forwarded-for is "client, proxy, ..."; the first one is the client.
			if ip, _, _ := strings.Cut(v[0], ","); strings.TrimSpace(ip) != "" {
				return strings.TrimSpace(ip)
			}
		}
	}

	if p, ok := peer.FromContext(ctx); ok && p.Addr != nil {
		if host, _, err := net.SplitHostPort(p.Addr.String()); err == nil && host != "" {
			return host
		}
	}

	return noIP
}
