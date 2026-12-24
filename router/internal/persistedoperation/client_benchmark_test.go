package persistedoperation

import "testing"

func BenchmarkUnusedCDNCache(b *testing.B) {
	opts := &Options{CacheSize: 100_000_000, ProviderClient: &staticStorageClient{}}
	run := func() {
		client, err := NewClient(opts)
		if err != nil {
			b.Fatal(err)
		}
		if err := client.Close(); err != nil {
			b.Fatal(err)
		}
	}

	run()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		run()
	}
}
