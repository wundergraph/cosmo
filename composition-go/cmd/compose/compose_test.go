package main

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"testing"

	"github.com/wundergraph/cosmo/composition-go/interchange"
)

// Composes the first call of the file that COMPOSE_CALLS names, once per iteration, for profiling.
func BenchmarkComposeTheCallInComposeCalls(b *testing.B) {
	path := os.Getenv("COMPOSE_CALLS")
	if path == "" {
		b.Skip("COMPOSE_CALLS names no file of calls")
	}
	calls, err := os.ReadFile(path)
	if err != nil {
		b.Fatal(err)
	}
	line, _, _ := bytes.Cut(calls, []byte{'\n'})
	writer := interchange.NewWriter(bufio.NewWriter(io.Discard))
	b.ReportAllocs()
	for b.Loop() {
		run(bytes.Clone(line), writer)
		writer.Flush()
	}
}
