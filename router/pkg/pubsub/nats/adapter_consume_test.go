package nats

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/pkg/metric"
	"github.com/wundergraph/cosmo/router/pkg/pubsub/datasource"
	"go.uber.org/zap"
)

// The durable consumer is shared across subscriptions to the same subjects, so
// a cancelled subscription must Nak a message it has already fetched, leaving it
// pending for the next subscriber, rather than Ack it.
func TestProviderAdapterStreamSubscribe(t *testing.T) {
	t.Parallel()

	subConf := &SubscriptionEventConfiguration{
		Provider:            "default",
		Subjects:            []string{"employeeUpdated.12"},
		StreamConfiguration: &StreamConfiguration{Consumer: "consumer", StreamName: "stream"},
	}

	t.Run("delivers and acks a message while the subscription is active", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(context.Background())

		msg := NewMockMsg(t)
		msg.EXPECT().Subject().Return("employeeUpdated.12")
		msg.EXPECT().Data().Return([]byte(`{"id":13}`))
		msg.EXPECT().Headers().Return(nil)
		msg.EXPECT().Ack().RunAndReturn(func() error { cancel(); return nil }).Once()

		batch := NewMockMessageBatch(t)
		batch.EXPECT().Messages().Return(msgChan(msg))

		consumer := NewMockConsumer(t)
		consumer.EXPECT().FetchNoWait(mock.Anything).Return(batch, nil).Once()

		var delivered [][]byte
		updater := datasource.NewMockSubscriptionEventUpdater(t)
		updater.EXPECT().Update(mock.Anything).Run(func(events []datasource.StreamEvent) {
			for _, e := range events {
				delivered = append(delivered, e.GetData())
			}
		}).Once()

		p := newTestAdapter(t, consumer)
		require.NoError(t, p.Subscribe(ctx, subConf, datasource.DeliveryGuaranteeAtMostOnce, updater))
		waitForGoroutine(t, &p.closeWg)

		require.Equal(t, [][]byte{[]byte(`{"id":13}`)}, delivered)
	})

	t.Run("naks without acking when the subscription is cancelled mid-batch", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(context.Background())

		msg := NewMockMsg(t)
		msg.EXPECT().Nak().Return(nil).Once()

		batch := NewMockMessageBatch(t)
		batch.EXPECT().Messages().Return(msgChan(msg))

		consumer := NewMockConsumer(t)
		// Cancel while the message is in the fetched batch, before it is processed.
		consumer.EXPECT().FetchNoWait(mock.Anything).RunAndReturn(func(int) (jetstream.MessageBatch, error) {
			cancel()
			return batch, nil
		}).Once()

		updater := datasource.NewMockSubscriptionEventUpdater(t)

		p := newTestAdapter(t, consumer)
		require.NoError(t, p.Subscribe(ctx, subConf, datasource.DeliveryGuaranteeAtMostOnce, updater))
		waitForGoroutine(t, &p.closeWg)
	})
}

func newTestAdapter(t *testing.T, consumer jetstream.Consumer) *ProviderAdapter {
	t.Helper()
	js := NewMockJetStream(t)
	js.EXPECT().CreateOrUpdateConsumer(mock.Anything, mock.Anything, mock.Anything).Return(consumer, nil).Once()
	return &ProviderAdapter{
		ctx:               context.Background(),
		client:            &nats.Conn{}, // only nil-checked; never dereferenced on the stream path
		js:                js,
		logger:            zap.NewNop(),
		streamMetricStore: metric.NewNoopStreamMetricStore(),
	}
}

func msgChan(msgs ...jetstream.Msg) <-chan jetstream.Msg {
	ch := make(chan jetstream.Msg, len(msgs))
	for _, m := range msgs {
		ch <- m
	}
	close(ch)
	return ch
}

func waitForGoroutine(t *testing.T, wg *sync.WaitGroup) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the subscribe goroutine to exit")
	}
}

// Verify that Core NATS subscriptions handle bursts without dropping messages
// while the subscription event updater is processing messages.
func TestProviderAdapterCoreSubscribeBurst(t *testing.T) {
	t.Parallel()

	const (
		totalMessages = 35
		testTimeout   = 5 * time.Second
	)

	subjects := []string{
		"employeeUpdated.1",
		"employeeUpdated.2",
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	t.Cleanup(func() {
		_ = ln.Close()
	})

	var (
		subMu              sync.Mutex
		subs               = make(map[string]string, len(subjects))
		subscriptionsReady = make(chan struct{})
		subsOnce           sync.Once
		connCh             = make(chan net.Conn, 1)
		pongCh             = make(chan struct{}, 1)
	)

	// Use a minimal NATS protocol server to exercise the Core NATS adapter
	// without introducing an external nats-server dependency.
	go func() {
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			return
		}

		connCh <- conn

		_, _ = conn.Write([]byte(
			`INFO {"server_id":"test","version":"2.10.0","max_payload":1048576}` + "\r\n",
		))

		scanner := bufio.NewScanner(conn)

		for scanner.Scan() {
			line := scanner.Text()

			switch {
			case strings.HasPrefix(line, "PING"):
				_, _ = conn.Write([]byte("PONG\r\n"))

			case strings.HasPrefix(line, "PONG"):
				select {
				case pongCh <- struct{}{}:
				default:
				}

			case strings.HasPrefix(line, "SUB "):
				parts := strings.Fields(line)
				if len(parts) != 3 {
					continue
				}

				subMu.Lock()
				subs[parts[1]] = parts[2]

				if len(subs) == len(subjects) {
					subsOnce.Do(func() {
						close(subscriptionsReady)
					})
				}

				subMu.Unlock()
			}
		}
	}()

	adapterCtx, adapterCancel := context.WithCancel(context.Background())
	defer adapterCancel()

	adapter, err := NewAdapter(
		adapterCtx,
		zap.NewNop(),
		"nats://"+ln.Addr().String(),
		nil,
		"test-host",
		"127.0.0.1:0",
		false,
		datasource.ProviderOpts{},
	)
	require.NoError(t, err)

	require.NoError(t, adapter.Startup(adapterCtx))

	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()

		_ = adapter.Shutdown(shutdownCtx)
	})

	var (
		mu                  sync.Mutex
		receivedIDs         = make(map[int]int, totalMessages)
		allMessagesReceived = make(chan struct{})
		doneOnce            sync.Once

		updaterStarted     = make(chan struct{})
		releaseUpdater     = make(chan struct{})
		updaterStartedOnce sync.Once
		releaseUpdaterOnce sync.Once

		updateErrors = make(chan error, totalMessages)
	)

	// Always release the updater, including when an assertion fails.
	defer releaseUpdaterOnce.Do(func() {
		close(releaseUpdater)
	})

	updater := datasource.NewMockSubscriptionEventUpdater(t)
	updater.EXPECT().Update(mock.Anything).Run(func(events []datasource.StreamEvent) {
		// Block the first update so the NATS client receives the remaining
		// messages while the adapter's consumer is busy processing this one.
		updaterStartedOnce.Do(func() {
			close(updaterStarted)
			<-releaseUpdater
		})

		for _, event := range events {
			var payload struct {
				ID int `json:"id"`
			}

			if unmarshalErr := json.Unmarshal(event.GetData(), &payload); unmarshalErr != nil {
				updateErrors <- unmarshalErr
				continue
			}

			mu.Lock()

			receivedIDs[payload.ID]++

			if len(receivedIDs) == totalMessages {
				doneOnce.Do(func() {
					close(allMessagesReceived)
				})
			}

			mu.Unlock()
		}
	}).Maybe()

	subConf := &SubscriptionEventConfiguration{
		Provider: "default",
		Subjects: subjects,
	}

	subCtx, subCancel := context.WithCancel(adapterCtx)
	defer subCancel()

	require.NoError(t, adapter.Subscribe(
		subCtx,
		subConf,
		datasource.DeliveryGuaranteeAtMostOnce,
		updater,
	))

	// Wait until both subject subscriptions have been registered.
	select {
	case <-subscriptionsReady:
	case <-time.After(testTimeout):
		t.Fatal("timed out waiting for SUB commands")
	}

	var serverConn net.Conn

	select {
	case serverConn = <-connCh:
		t.Cleanup(func() {
			_ = serverConn.Close()
		})
	case <-time.After(testTimeout):
		t.Fatal("timed out waiting for server connection")
	}

	// Copy subscription IDs while holding the mutex.
	subMu.Lock()

	subIDs := make(map[string]string, len(subs))
	for subject, sid := range subs {
		subIDs[subject] = sid
	}

	subMu.Unlock()

	// Build a NATS protocol MSG frame for the given message ID.
	messageFrame := func(id int) string {
		subject := subjects[id%len(subjects)]
		payload := fmt.Sprintf(`{"id":%d}`, id)

		return fmt.Sprintf(
			"MSG %s %s %d\r\n%s\r\n",
			subject,
			subIDs[subject],
			len(payload),
			payload,
		)
	}

	// Send the first message and wait until the updater starts processing it.
	_, err = io.Copy(serverConn, strings.NewReader(messageFrame(0)))
	require.NoError(t, err)

	select {
	case <-updaterStarted:
	case <-time.After(testTimeout):
		t.Fatal("timed out waiting for the updater to start processing the first message")
	}

	// Send the remaining messages while the updater is blocked.
	var burst strings.Builder

	for i := 1; i < totalMessages; i++ {
		burst.WriteString(messageFrame(i))
	}

	_, err = io.Copy(serverConn, strings.NewReader(burst.String()))
	require.NoError(t, err)

	// A PING/PONG round trip ensures the NATS client has processed all
	// preceding MSG frames before the updater is allowed to continue.
	_, err = io.Copy(serverConn, strings.NewReader("PING\r\n"))
	require.NoError(t, err)

	select {
	case <-pongCh:
	case <-time.After(testTimeout):
		t.Fatal("timed out waiting for PONG after sending the message burst")
	}

	// Allow the adapter's consumer to process the queued messages.
	releaseUpdaterOnce.Do(func() {
		close(releaseUpdater)
	})

	select {
	case <-allMessagesReceived:
	case updateErr := <-updateErrors:
		t.Fatalf("failed to decode received message: %v", updateErr)
	case <-time.After(testTimeout):
		mu.Lock()
		receivedCount := len(receivedIDs)
		mu.Unlock()

		t.Fatalf(
			"timed out waiting for burst delivery: received %d/%d unique messages",
			receivedCount,
			totalMessages,
		)
	}

	// Verify that every expected message was received exactly once.
	mu.Lock()

	actualReceivedIDs := make(map[int]int, len(receivedIDs))
	for id, count := range receivedIDs {
		actualReceivedIDs[id] = count
	}

	mu.Unlock()

	require.Len(t, actualReceivedIDs, totalMessages)

	for i := range totalMessages {
		require.Equal(
			t,
			1,
			actualReceivedIDs[i],
			"message ID %d should be received exactly once",
			i,
		)
	}

	// Ensure the subscription goroutine exits cleanly.
	subCancel()

	p := adapter.(*ProviderAdapter)
	waitForGoroutine(t, &p.closeWg)
}
