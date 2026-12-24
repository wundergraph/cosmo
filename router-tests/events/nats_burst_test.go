package events_test

import (
	"context"
	"sync"
	"testing"
	"time"

	natssrv "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router/pkg/metric"
	"github.com/wundergraph/cosmo/router/pkg/pubsub/datasource"
	natsprovider "github.com/wundergraph/cosmo/router/pkg/pubsub/nats"
	"go.uber.org/goleak"
)

type burstUpdater struct {
	datasource.SubscriptionEventUpdater
	received chan byte
	resume   chan struct{}
	release  func()
}

func (u *burstUpdater) Update(events []datasource.StreamEvent) {
	for _, event := range events {
		u.received <- event.GetData()[0]
		<-u.resume
	}
}

func (u *burstUpdater) expect(t *testing.T, want byte) {
	t.Helper()
	testenv.AwaitChannelWithT(t, 5*time.Second, u.received, func(t *testing.T, got byte) {
		require.Equal(t, want, got)
	})
}

func newBurstAdapter(t testing.TB, opts datasource.ProviderOpts) (natsprovider.Adapter, *nats.Conn, <-chan *nats.Subscription, func() error) {
	t.Helper()
	server := startNATSServer(t, &natssrv.Options{Host: "127.0.0.1", Port: -1})
	connected := make(chan *nats.Conn, 1)
	slow := make(chan *nats.Subscription, 1)
	clientOpts := []nats.Option{
		nats.InProcessServer(server),
		nats.ConnectHandler(func(c *nats.Conn) { connected <- c }),
		nats.ErrorHandler(func(_ *nats.Conn, sub *nats.Subscription, err error) {
			if err != nats.ErrSlowConsumer {
				t.Errorf("unexpected NATS error: %v", err)
				return
			}
			select {
			case slow <- sub:
			default:
			}
		}),
	}
	adapter, err := natsprovider.NewAdapter(t.Context(), nil, server.ClientURL(), clientOpts, "", "", false, opts)
	require.NoError(t, err)
	require.NoError(t, adapter.Startup(t.Context()))
	shutdown := sync.OnceValue(func() error { return adapter.Shutdown(context.Background()) })
	t.Cleanup(func() { require.NoError(t, shutdown()) })
	return adapter, <-connected, slow, shutdown
}

func subscribeToBurst(t testing.TB, ctx context.Context, adapter natsprovider.Adapter, subjects ...string) *burstUpdater {
	t.Helper()
	updater := &burstUpdater{received: make(chan byte, 66), resume: make(chan struct{})}
	updater.release = sync.OnceFunc(func() { close(updater.resume) })
	t.Cleanup(updater.release)
	cfg := &natsprovider.SubscriptionEventConfiguration{Subjects: subjects}
	require.NoError(t, adapter.Subscribe(ctx, cfg, datasource.DeliveryGuaranteeAtMostOnce, updater))
	return updater
}

// Flush on the subscribing connection so NATS has attempted every delivery
// before the handler resumes.
func publishBurst(t testing.TB, conn *nats.Conn, n int) {
	for i := range n {
		if err := conn.Publish("updates", []byte{byte(i)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
}

// Capture the adapter's lifetime to synchronize with Shutdown while Update is blocked.
type burstMetrics struct {
	metric.NoopStreamMetricStore
	started chan context.Context
}

func (m *burstMetrics) Consume(ctx context.Context, _ metric.StreamsEvent) {
	select {
	case m.started <- ctx:
	default:
	}
}

func fillBurstQueue(t *testing.T, conn *nats.Conn, updater *burstUpdater, subjects []string) {
	t.Helper()
	require.Equal(t, len(subjects), conn.NumSubscriptions())
	require.NoError(t, conn.Publish(subjects[0], []byte{255}))
	updater.expect(t, 255)

	for i := range 64 {
		require.NoError(t, conn.Publish(subjects[i%len(subjects)], []byte{byte(i)}))
	}
	require.NoError(t, conn.Flush())
	require.NoError(t, conn.LastError())
}

func TestNatsSubscriptionBurst(t *testing.T) {
	before := goleak.IgnoreCurrent()

	checkOverflow := func(t *testing.T, subjects []string, overflow string) {
		t.Helper()
		adapter, conn, slow, _ := newBurstAdapter(t, datasource.ProviderOpts{})
		updater := subscribeToBurst(t, t.Context(), adapter, subjects...)
		fillBurstQueue(t, conn, updater, subjects)

		require.NoError(t, conn.Publish(overflow, []byte{64}))
		require.NoError(t, conn.Flush())
		require.ErrorIs(t, conn.LastError(), nats.ErrSlowConsumer)
		testenv.AwaitChannelWithT(t, 5*time.Second, slow, func(t *testing.T, sub *nats.Subscription) {
			require.Equal(t, overflow, sub.Subject)
			dropped, err := sub.Dropped()
			require.NoError(t, err)
			require.Equal(t, 1, dropped)
		})

		updater.release()
		for i := range 64 {
			updater.expect(t, byte(i))
		}
		require.NoError(t, conn.Publish(overflow, []byte{65}))
		updater.expect(t, 65)
	}

	t.Run("a busy handler receives the first 64 pending messages in order and drops the next one", func(t *testing.T) {
		checkOverflow(t, []string{"updates"}, "updates")
	})

	t.Run("two subjects share one subscription queue", func(t *testing.T) {
		subjects := []string{"updates.a", "updates.b"}
		for _, subject := range subjects {
			t.Run("the 65th pending message is dropped on "+subject, func(t *testing.T) {
				checkOverflow(t, subjects, subject)
			})
		}

		t.Run("cancellation unsubscribes both subjects and discards all pending messages", func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			adapter, conn, _, _ := newBurstAdapter(t, datasource.ProviderOpts{})
			updater := subscribeToBurst(t, ctx, adapter, subjects...)
			fillBurstQueue(t, conn, updater, subjects)

			cancel()
			updater.release()
			require.Eventually(t, func() bool { return conn.NumSubscriptions() == 0 }, 5*time.Second, time.Millisecond)
			require.Empty(t, updater.received)
		})
	})

	t.Run("a rejected subject unsubscribes the subjects before it", func(t *testing.T) {
		adapter, conn, _, _ := newBurstAdapter(t, datasource.ProviderOpts{})
		cfg := &natsprovider.SubscriptionEventConfiguration{Subjects: []string{"updates", "bad subject"}}
		err := adapter.Subscribe(t.Context(), cfg, datasource.DeliveryGuaranteeAtMostOnce, &burstUpdater{})
		require.ErrorIs(t, err, nats.ErrBadSubject)
		require.Equal(t, 0, conn.NumSubscriptions())
	})

	for _, stop := range []string{"subscription cancellation", "adapter shutdown"} {
		t.Run(stop+" discards pending messages", func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			store := &burstMetrics{started: make(chan context.Context, 1)}
			adapter, conn, _, shutdown := newBurstAdapter(t, datasource.ProviderOpts{StreamMetricStore: store})

			// Give each subscription a ready message and a ready cancellation.
			// Without cancellation priority a select can choose either one.
			var handlers [32]*burstUpdater
			for i := range handlers {
				handlers[i] = subscribeToBurst(t, ctx, adapter, "updates")
			}
			publishBurst(t, conn, 1)
			for _, handler := range handlers {
				handler.expect(t, 0)
			}
			publishBurst(t, conn, 8)
			require.NoError(t, conn.LastError())

			var done <-chan error
			if stop == "subscription cancellation" {
				cancel()
			} else {
				lifetime := <-store.started
				done = testenv.Go(shutdown)
				testenv.AwaitChannelWithT(t, 5*time.Second, lifetime.Done(), func(*testing.T, struct{}) {})
			}
			for _, handler := range handlers {
				handler.release()
			}
			if done != nil {
				testenv.AwaitChannelWithT(t, 5*time.Second, done, func(t *testing.T, err error) { require.NoError(t, err) })
			} else {
				require.Eventually(t, func() bool { return conn.NumSubscriptions() == 0 }, 5*time.Second, time.Millisecond)
			}
			for _, handler := range handlers {
				require.Empty(t, handler.received)
			}
		})
	}

	// NATS drains asynchronously and can wait up to five seconds for its final flush.
	require.EventuallyWithT(t, func(t *assert.CollectT) {
		assert.NoError(t, goleak.Find(before))
	}, 10*time.Second, 100*time.Millisecond)
}

// BenchmarkNatsSubscriptionBurst measures deliveries and cost per eight-message
// burst. The handler stays busy until the client has processed the entire burst.
func BenchmarkNatsSubscriptionBurst(b *testing.B) {
	adapter, conn, slow, _ := newBurstAdapter(b, datasource.ProviderOpts{})
	updater := subscribeToBurst(b, b.Context(), adapter, "updates")
	// Overflow once to get the subscription's delivery counter. Drain the
	// warm-up deliveries before timing the smaller bursts.
	publishBurst(b, conn, 66)
	var sub *nats.Subscription
	select {
	case sub = <-slow:
	case <-time.After(5 * time.Second):
		b.Fatal("expected a slow consumer notification")
	}
	delivered, err := sub.Delivered()
	require.NoError(b, err)
	for range delivered {
		<-updater.received
		updater.resume <- struct{}{}
	}

	var totalDelivered int64
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		publishBurst(b, conn, 8)
		total, err := sub.Delivered()
		if err != nil {
			b.Fatal(err)
		}
		burstDelivered := total - delivered
		delivered = total
		for range burstDelivered {
			<-updater.received
			updater.resume <- struct{}{}
		}
		totalDelivered += burstDelivered
	}
	b.ReportMetric(float64(totalDelivered)/float64(b.N), "delivered/burst")
}
