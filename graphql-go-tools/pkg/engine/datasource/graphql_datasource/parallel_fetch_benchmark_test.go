package graphql_datasource

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func parallelFetch(id int, source *Source, name, input string) *resolve.FetchTreeNode {
	return resolve.Single(&resolve.SingleFetch{
		FetchConfiguration: resolve.FetchConfiguration{
			DataSource:     source,
			PostProcessing: DefaultPostProcessingConfiguration,
		},
		FetchDependencies: resolve.FetchDependencies{FetchID: id},
		Info:              &resolve.FetchInfo{DataSourceID: name, DataSourceName: name, OperationType: ast.OperationTypeQuery},
		InputTemplate: resolve.InputTemplate{Segments: []resolve.TemplateSegment{
			{SegmentType: resolve.StaticSegmentType, Data: []byte(input)},
		}},
	})
}

type benchmarkLoaderHooks struct{}

func (benchmarkLoaderHooks) OnLoad(ctx context.Context, _ resolve.DataSourceInfo) context.Context {
	return ctx
}

func (benchmarkLoaderHooks) OnFinished(context.Context, resolve.DataSourceInfo, *resolve.ResponseInfo) {
}

func BenchmarkParallelFetch(b *testing.B) {
	for _, transport := range []string{"Direct", "Standard"} {
		b.Run(transport, func(b *testing.B) {
			b.Run("Default", func(b *testing.B) { benchmarkParallelFetch(b, transport, nil) })
			b.Run("Hooks", func(b *testing.B) { benchmarkParallelFetch(b, transport, benchmarkLoaderHooks{}) })
		})
	}
}

func benchmarkParallelFetch(b *testing.B, transport string, hooks resolve.LoaderHooks) {
	const width = 4
	var replies [width][]byte
	for i := range replies {
		replies[i] = []byte(fmt.Sprintf(`{"data":{"v%d":%d}}`, i, i+1))
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i, err := strconv.Atoi(r.URL.Path[1:])
		if err != nil {
			b.Error(err)
			return
		}
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			b.Error(err)
			return
		}
		if _, err := w.Write(replies[i]); err != nil {
			b.Error(err)
		}
	}))
	defer srv.Close()
	client := &http.Client{Timeout: 5 * time.Second}
	if transport == "Direct" {
		client.Transport = httpclient.NewDirectHTTP1Transport(nil, httpclient.DirectHTTP1Config{MaxIdleConnsPerHost: width})
	} else {
		client.Transport = &http.Transport{MaxIdleConnsPerHost: width}
	}
	defer client.CloseIdleConnections()

	nodes := make([]*resolve.FetchTreeNode, width)
	var keys [width]string
	for i := range nodes {
		keys[i] = fmt.Sprintf("v%d", i)
		input := fmt.Sprintf(`{"method":"POST","url":"%s/%d","body":{"query":"{%s}"}}`, srv.URL, i, keys[i])
		nodes[i] = parallelFetch(i, &Source{httpClient: client}, keys[i], input)
	}
	resp := &resolve.GraphQLResponse{
		Info:    &resolve.GraphQLResponseInfo{OperationType: ast.OperationTypeQuery},
		Fetches: resolve.Parallel(nodes...),
	}
	ctx := resolve.NewContext(b.Context())
	ctx.LoaderHooks = hooks
	a := arena.NewMonotonicArena()
	defer a.Release()
	db := new(resolve.DataBuffer)
	loader := resolve.NewLoader(resolve.ResolverOptions{}, nil, nil, resolve.NewSingleFlight(0), a, db, nil)
	run := func() {
		db.Lock()
		a.Reset()
		db.Set(astjson.ObjectValue(a))
		db.Unlock()
		if err := loader.LoadGraphQLResponseData(ctx, resp); err != nil {
			b.Fatal(err)
		}
		db.Lock()
		for i, key := range keys {
			if got := db.Get().GetInt(key); got != i+1 {
				b.Errorf("%s = %d, want %d", key, got, i+1)
			}
		}
		db.Unlock()
	}
	for range 10 {
		run()
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		run()
	}
}
