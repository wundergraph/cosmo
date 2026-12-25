package resolve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
)

func TestSingleFlightParallelFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		leader, follower := parallelLoader(t.Context()), parallelLoader(t.Context())
		follower.singleFlight = leader.singleFlight
		fail := make(chan struct{})
		leader.ctx.RateLimitOptions.Enable = true
		leader.ctx.rateLimiter = &testRateLimiter{allowFn: func(_ *Context, info *FetchInfo, _ json.RawMessage) (*RateLimitDeny, error) {
			if info.DataSourceName == "source2" {
				<-fail
				return nil, io.ErrUnexpectedEOF
			}
			return nil, nil
		}}
		var calls atomic.Int32
		load := parallelLoad(func(ctx context.Context, _ http.Header, input []byte) ([]byte, error) {
			assert.Equal(t, "shared", string(input))
			if calls.Add(1) == 1 {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			assert.NoError(t, ctx.Err())
			return []byte(`{"data":{"ok":true}}`), nil
		})
		first, second := make(chan error, 1), make(chan error, 1)
		go func() {
			first <- leader.ResolveFetchNode(Parallel(parallelNode(1, load, "shared"), parallelNode(2, nil, "fail")))
		}()
		synctest.Wait()
		require.Equal(t, int32(1), calls.Load())
		go func() { second <- follower.ResolveFetchNode(parallelNode(1, load, "shared")) }()
		synctest.Wait()
		require.Empty(t, second)
		require.Equal(t, int32(1), calls.Load())

		close(fail)
		require.ErrorIs(t, <-first, io.ErrUnexpectedEOF)
		require.Equal(t, map[int]struct{}{1: {}}, leader.erroredFetchIDs)
		require.Empty(t, leader.subgraphErrors)
		require.NoError(t, leader.ctx.Context().Err())
		require.NoError(t, <-second)
		require.Empty(t, follower.subgraphErrors)
		require.Empty(t, follower.erroredFetchIDs)
		require.Equal(t, `{"ok":true}`, string(follower.dataBuffer.Get().MarshalTo(nil)))
		require.Equal(t, int32(2), calls.Load())
	})
}

func TestSingleFlightRetry(t *testing.T) {
	for _, name := range []string{"shared retry", "another retry after two cancellations"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				sf := NewSingleFlight(1)
				item := newFetchItem(&FetchInfo{OperationType: ast.OperationTypeQuery, DataSourceID: "staff"})
				input := []byte(`{"body":{"query":"{staff}"},"__trace__":true}`)
				sent := sentHeaders{"X-Tenant": {"east"}}
				attempts := make(chan int, 3)
				release := make(chan struct{})
				var results [3]result
				var traces [3]DataSourceLoadTrace
				var cancel [3]context.CancelFunc
				for i := range results {
					ctx, stop := context.WithCancel(t.Context())
					defer stop()
					cancel[i] = stop
					l := parallelLoader(ctx)
					l.singleFlight = sf
					l.ctx.SubgraphHeadersBuilder = sent
					l.ctx.TracingOptions = TraceOptions{Enable: true, ExcludeLoadStats: true}
					load := parallelLoad(func(ctx context.Context, headers http.Header, data []byte) ([]byte, error) {
						assert.Equal(t, input, data)
						assert.Equal(t, http.Header(sent), headers)
						attempts <- i
						select {
						case <-ctx.Done():
							// A canceled transport can report an I/O error instead of ctx.Err().
							return nil, io.ErrClosedPipe
						case <-release:
							req := &http.Request{Header: http.Header{"X-Wire": {"retry"}}}
							httpclient.SetResponseStatus(ctx, req, &http.Response{
								Request: req, StatusCode: http.StatusAccepted, Header: http.Header{"X-Source": {"retry"}},
							})
							return []byte(`{"data":{"name":"Ada"}}`), nil
						}
					})
					go l.executeSourceLoad(ctx, item, load, input, &results[i], &traces[i])
					synctest.Wait()
				}
				require.Len(t, attempts, 1)
				require.Equal(t, 0, <-attempts)
				cancel[0]()
				synctest.Wait()
				require.ErrorIs(t, results[0].err, io.ErrClosedPipe)
				require.Len(t, attempts, 1)
				retry := <-attempts
				other := 3 - retry // Either follower (1 or 2) can lead the retry.
				// The retry must use the original header hash.
				probe, shared := sf.GetOrCreateItem(item, input, sent.HashAll())
				require.True(t, shared)
				_, fetchKey := sf.computeKeys(item, input, sent.HashAll())
				require.Equal(t, fetchKey, probe.FetchKey)

				again := name == "another retry after two cancellations"
				if again {
					cancel[retry]()
					synctest.Wait()
					require.ErrorIs(t, results[retry].err, io.ErrClosedPipe)
					require.Len(t, attempts, 1)
					require.Equal(t, other, <-attempts)
					_, shared := sf.GetOrCreateItem(item, input, sent.HashAll())
					require.True(t, shared, "the last follower leads the next attempt")
				}
				close(release)
				synctest.Wait()
				require.Empty(t, attempts)
				require.True(t, traces[retry].SingleFlightUsed)
				require.False(t, traces[retry].SingleFlightSharedResponse)
				require.True(t, traces[other].SingleFlightUsed)
				require.Equal(t, !again, traces[other].SingleFlightSharedResponse)
				if !again {
					require.NoError(t, results[retry].err)
					require.Equal(t, `{"data":{"name":"Ada"}}`, string(results[retry].out))
					require.Equal(t, http.Header{"X-Wire": {"retry"}}, results[other].sharedWireHeaders)
					require.Equal(t, results[retry].out, probe.response)
					results[retry].httpResponseContext.Response.Header.Set("X-Source", "changed")
				}
				require.NoError(t, results[other].err)
				require.Equal(t, `{"data":{"name":"Ada"}}`, string(results[other].out))
				require.Equal(t, http.StatusAccepted, results[other].statusCode)
				require.Equal(t, http.Header{"X-Source": {"retry"}}, results[other].httpResponseContext.Response.Header)
			})
		})
	}
}

func TestSingleFlightLeaderExit(t *testing.T) {
	for _, tc := range []struct {
		name      string
		exit      func()
		wantPanic any
	}{
		{"panic", func() { panic(io.ErrUnexpectedEOF) }, io.ErrUnexpectedEOF},
		{"Goexit", runtime.Goexit, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				leader, follower := parallelLoader(t.Context()), parallelLoader(t.Context())
				follower.singleFlight = leader.singleFlight
				release := make(chan struct{})
				source := parallelLoad(func(context.Context, http.Header, []byte) ([]byte, error) {
					<-release
					tc.exit()
					return nil, io.ErrClosedPipe
				})
				unwound := make(chan any, 1)
				go func() {
					defer func() { unwound <- recover() }()
					err := leader.ResolveFetchNode(parallelNode(1, source, "same"))
					t.Errorf("unexpected leader return: %v", err)
				}()
				synctest.Wait()
				done := make(chan error, 1)
				go func() {
					done <- follower.ResolveFetchNode(parallelNode(1, FakeDataSource(`{"data":{"ok":true}}`), "same"))
				}()
				synctest.Wait()
				require.Empty(t, done)
				close(release)
				require.Equal(t, tc.wantPanic, <-unwound)
				require.NoError(t, <-done)
				require.Empty(t, follower.subgraphErrors)
				require.Equal(t, `{"ok":true}`, string(follower.dataBuffer.Get().MarshalTo(nil)))
			})
		})
	}
}

func TestSingleFlightFollowerDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		leader, follower := parallelLoader(t.Context()), parallelLoader(t.Context())
		follower.singleFlight = leader.singleFlight
		item := newFetchItem(&FetchInfo{OperationType: ast.OperationTypeQuery})
		release := make(chan struct{})
		source := parallelLoad(func(context.Context, http.Header, []byte) ([]byte, error) {
			<-release
			return nil, context.Canceled
		})
		done := make(chan error, 1)
		go func() { done <- leader.loadByContext(t.Context(), source, item, nil, &result{}) }()
		synctest.Wait()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		unexpected := FakeDataSource("unexpected retry")
		require.ErrorIs(t, follower.loadByContext(ctx, unexpected, item, nil, &result{}), context.DeadlineExceeded)
		require.Empty(t, done)

		// A source can return context.Canceled even when the leader is healthy.
		waiting := make(chan error, 1)
		go func() { waiting <- follower.loadByContext(t.Context(), unexpected, item, nil, &result{}) }()
		synctest.Wait()
		close(release)
		err := <-done
		require.ErrorIs(t, err, context.Canceled)
		require.Same(t, err, <-waiting)
	})
}

func TestSingleFlightCompletedResponse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		leader, follower := parallelLoader(ctx), parallelLoader(t.Context())
		follower.singleFlight = leader.singleFlight
		item := newFetchItem(&FetchInfo{OperationType: ast.OperationTypeQuery})
		const body = `{"data":{"ok":true}}`
		require.NoError(t, leader.loadByContext(ctx, FakeDataSource(body), item, nil, &result{}))

		// The leader has already received a full response when its caller disconnects.
		// The loader can't know that it is full, because gRPC reports a cancel in the body and without an error.
		load := parallelLoad(func(ctx context.Context, _ http.Header, _ []byte) ([]byte, error) {
			data, err := httpclient.ReadResponseBody(ctx, &http.Response{Body: io.NopCloser(strings.NewReader(body))})
			assert.Equal(t, len(body), cap(data), "use the size hint from the previous load")
			<-ctx.Done()
			return data, err
		})
		first, second := make(chan error, 1), make(chan error, 1)
		go func() { first <- leader.loadByContext(ctx, load, item, nil, &result{}) }()
		synctest.Wait()
		var res result
		go func() {
			second <- follower.loadByContext(t.Context(), FakeDataSource("retry"), item, nil, &res)
		}()
		synctest.Wait()
		cancel()
		require.NoError(t, <-first)
		require.NoError(t, <-second)
		require.Equal(t, "retry", string(res.out))
	})
}

func TestSingleFlightRetryEligibility(t *testing.T) {
	for _, name := range []string{"disabled", "mutation"} {
		t.Run(name, func(t *testing.T) {
			l := parallelLoader(t.Context())
			l.ctx.ExecutionOptions.DisableSubgraphRequestDeduplication = name == "disabled"
			info := &FetchInfo{OperationType: ast.OperationTypeQuery}
			if name == "mutation" {
				info.OperationType = ast.OperationTypeMutation
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			load := parallelLoad(func(ctx context.Context, _ http.Header, _ []byte) ([]byte, error) {
				calls++
				cancel()
				return nil, ctx.Err()
			})
			res := &result{singleFlightStats: &singleFlightStats{}}
			require.ErrorIs(t, l.loadByContext(ctx, load, newFetchItem(info), nil, res), context.Canceled)
			require.Equal(t, 1, calls)
			require.Equal(t, &singleFlightStats{}, res.singleFlightStats)
		})
	}
}

func TestSingleFlightConcurrentFollowers(t *testing.T) {
	sf := NewSingleFlight(1)
	for i := range sf.shards[0].buckets {
		require.Nil(t, sf.shards[0].buckets[i].items)
	}
	input := []byte("staff")
	leader, shared := sf.GetOrCreateItem(nil, input, 1)
	require.False(t, shared)
	require.Nil(t, leader.loaded)
	other, shared := sf.GetOrCreateItem(nil, input, 2)
	require.False(t, shared)

	// All followers must wait on the same channel even when they join concurrently.
	var wg sync.WaitGroup
	var signals [16]chan struct{}
	for i := range signals {
		wg.Go(func() {
			follower, shared := sf.GetOrCreateItem(nil, input, 1)
			assert.True(t, shared)
			assert.Same(t, leader, follower)
			signals[i] = follower.loaded
		})
	}
	wg.Wait()
	require.NotNil(t, leader.loaded)
	for _, ch := range signals {
		require.Equal(t, leader.loaded, ch)
	}
	select {
	case <-leader.loaded:
		t.Fatal("followers released before the leader finished")
	default:
	}
	sf.Finish(leader)
	select {
	case <-leader.loaded:
	default:
		t.Fatal("followers still waiting after the leader finished")
	}
	next, shared := sf.GetOrCreateItem(nil, input, 1)
	require.False(t, shared)
	require.NotSame(t, leader, next)
	require.Nil(t, next.loaded)
	require.Nil(t, other.loaded)
	joined, shared := sf.GetOrCreateItem(nil, input, 2)
	require.True(t, shared)
	require.Same(t, other, joined)
	sf.Finish(other)
	sf.Finish(next)
	for i := range sf.shards[0].buckets {
		require.Empty(t, sf.shards[0].buckets[i].items)
	}
}

func TestSingleFlightBucketsShareSizeHint(t *testing.T) {
	sf := NewSingleFlight(1)
	first, _ := sf.getOrCreateItemByKey(0, 42)
	last, _ := sf.getOrCreateItemByKey(^uint64(0), 42)
	buckets := sf.shards[0].buckets[:]
	require.Same(t, first, buckets[0].items[first.SFKey])
	require.Same(t, last, buckets[len(buckets)-1].items[last.SFKey])
	first.response = []byte("hello")
	last.response = []byte("bye")
	sf.Finish(first)
	sf.Finish(last)

	next, shared := sf.getOrCreateItemByKey(0, 42)
	require.False(t, shared)
	require.Equal(t, 4, next.sizeHint)
	sf.Finish(next)
}

func TestSingleFlightSizeHintAfterFailure(t *testing.T) {
	for _, aborted := range []bool{false, true} {
		t.Run(fmt.Sprintf("aborted %t", aborted), func(t *testing.T) {
			err := io.ErrUnexpectedEOF
			sf := NewSingleFlight(1)
			warm, _ := sf.GetOrCreateItem(nil, nil, 0)
			warm.response = []byte(`{"data":{"ok":true}}`)
			sf.Finish(warm)

			failed, _ := sf.GetOrCreateItem(nil, nil, 0)
			follower, shared := sf.GetOrCreateItem(nil, nil, 0)
			require.True(t, shared)
			failed.err, failed.leaderAborted = err, aborted
			sf.Finish(failed)
			select {
			case <-follower.loaded:
				require.ErrorIs(t, follower.err, err)
				require.Equal(t, aborted, follower.leaderAborted)
			default:
				t.Fatal("failed leader did not wake its follower")
			}

			retry, shared := sf.GetOrCreateItem(nil, nil, 0)
			require.False(t, shared)
			require.Equal(t, len(warm.response), retry.sizeHint)
			// A successful empty response still counts as a sample.
			sf.Finish(retry)
			next, _ := sf.GetOrCreateItem(nil, nil, 0)
			require.Equal(t, len(warm.response)/2, next.sizeHint)
			sf.Finish(next)
		})
	}
}

func TestSingleFlightJoinDuringFinish(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// A late join must never create a wait channel after the leader has checked it.
		ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
		defer stop()
		sf := NewSingleFlight(1)
		item := newFetchItem(&FetchInfo{OperationType: ast.OperationTypeQuery})
		const body = `{"data":{"ok":true}}`
		var wg sync.WaitGroup
		for worker := range 32 {
			wg.Go(func() {
				l := parallelLoader(ctx)
				l.singleFlight = sf
				source := parallelLoad(func(ctx context.Context, _ http.Header, _ []byte) ([]byte, error) {
					switch rand.IntN(40) {
					case 0:
						return nil, io.ErrUnexpectedEOF
					case 1:
						panic(worker)
					}
					select {
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-time.After(rand.N(300 * time.Microsecond)):
						return []byte(body), nil
					}
				})
				load := func(ctx context.Context) {
					defer func() {
						if p := recover(); p != nil {
							assert.Equal(t, worker, p)
						}
					}()
					if rand.IntN(4) == 0 {
						var cancel context.CancelFunc
						ctx, cancel = context.WithCancel(ctx)
						defer cancel()
						defer time.AfterFunc(rand.N(300*time.Microsecond), cancel).Stop()
					}
					var res result
					err := l.loadByContext(ctx, source, item, nil, &res)
					switch {
					case err == nil:
						assert.Equal(t, body, string(res.out))
					case errors.Is(err, context.Canceled):
						assert.ErrorIs(t, ctx.Err(), context.Canceled)
					default:
						assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
					}
				}
				for range 400 {
					if ctx.Err() != nil {
						return
					}
					load(ctx)
				}
			})
		}
		wg.Wait()
		require.NoError(t, ctx.Err(), "a follower waited until the deadline")
	})
}

func TestSingleFlightItemIsReusedOnlyWithoutFollowers(t *testing.T) {
	type outcome struct {
		body string
		err  error
	}
	for name, exit := range map[string]func(cancel func()){
		"canceled": func(cancel func()) { cancel() },
		"panic":    func(func()) { panic(io.ErrUnexpectedEOF) },
		"Goexit":   func(func()) { runtime.Goexit() },
	} {
		for _, followers := range []int{0, 2} {
			t.Run(fmt.Sprintf("%s with %d followers", name, followers), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					sf := NewSingleFlight(1)
					item := newFetchItem(&FetchInfo{OperationType: ast.OperationTypeQuery})
					load := func(ctx context.Context, input string, source parallelLoad) chan outcome {
						done := make(chan outcome, 1)
						go func() {
							var res result
							var err error
							defer func() {
								_ = recover()
								done <- outcome{string(res.out), err}
							}()
							l := parallelLoader(ctx)
							l.singleFlight = sf
							err = l.loadByContext(ctx, source, item, []byte(input), &res)
						}()
						synctest.Wait()
						return done
					}
					release := make(chan struct{})
					answer := func(ctx context.Context, _ http.Header, input []byte) ([]byte, error) {
						<-release
						return append([]byte("answer to "), input...), nil
					}
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					leave := make(chan struct{})
					leader := load(ctx, "first", func(ctx context.Context, _ http.Header, _ []byte) ([]byte, error) {
						<-leave
						exit(cancel)
						return nil, ctx.Err()
					})
					sfKey, fetchKey := sf.computeKeys(item, []byte("first"), 0)
					abandoned := sf.shardFor(sfKey).bucketFor(sfKey).items[sfKey]
					require.NotNil(t, abandoned)
					var waiting []chan outcome
					for range followers {
						waiting = append(waiting, load(t.Context(), "first", answer))
					}
					close(leave)
					<-leader
					synctest.Wait()
					if followers == 0 {
						require.Equal(t, SingleFlightItem{}, *abandoned)
					} else {
						// The followers can still read it.
						require.True(t, abandoned.leaderAborted)
						require.Equal(t, []uint64{sfKey, fetchKey}, []uint64{abandoned.SFKey, abandoned.FetchKey})
					}
					// The next request can get the same item.
					other, otherFollower := load(t.Context(), "second", answer), load(t.Context(), "second", answer)
					close(release)
					require.Equal(t, outcome{body: "answer to second"}, <-other)
					require.Equal(t, outcome{body: "answer to second"}, <-otherFollower)
					for _, follower := range waiting {
						require.Equal(t, outcome{body: "answer to first"}, <-follower)
					}
				})
			})
		}
	}
}
