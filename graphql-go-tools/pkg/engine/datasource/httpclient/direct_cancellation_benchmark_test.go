package httpclient

import (
	"context"
	"errors"
	"testing"
)

func BenchmarkDirectCanceledAdmission(b *testing.B) {
	tr := NewDirectHTTP1Transport(nil, DirectHTTP1Config{MaxConnsPerHost: 1})
	defer tr.CloseIdleConnections()
	ctx, cancel := context.WithCancel(b.Context())
	cancel()
	target := []byte("http://host/graphql")
	request := func() {
		if data, handled, err := tr.DoDirect(ctx, nil, target, nil, nil, nil, 0); !handled || data != nil || !errors.Is(err, context.Canceled) {
			b.Fatalf("unexpected response %q, handled %t, error %v", data, handled, err)
		}
	}
	request()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		request()
	}
}
