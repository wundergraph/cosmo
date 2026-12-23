package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestConfigValidationReturnsMalformedYAML(t *testing.T) {
	require.EqualError(t, ValidateConfig([]byte("version: ["), []byte(`{"type":"object"}`)), "[1:10] sequence end token ']' not found\n>  1 | version: [\n                ^\n")
}

func TestConfigSchemaLifetime(t *testing.T) {
	schema := []byte(`{"type":"object"}`)
	validate := configValidator(schema)
	require.NoError(t, validate([]byte("version: 1")))
	copy(schema, `{"type":"string"}`)
	require.NoError(t, configValidator(schema)([]byte("hello")))
	require.NoError(t, validate([]byte("version: 2")))
	require.EqualError(t, validate([]byte("false")), "jsonschema validation failed with 'https://raw.githubusercontent.com/wundergraph/cosmo/main/router/pkg/config/config.schema.json#'\n- at '': got boolean, want object")
	require.EqualError(t, ValidateConfig(nil, []byte("{")), "unexpected end of JSON input")
	_, err := compileConfigSchema("https://json-schema.org/draft/2020-12/schema", []byte("true"))
	require.EqualError(t, err, `resource for "https://json-schema.org/draft/2020-12/schema" already exists`)
}

func BenchmarkLoadConfig(b *testing.B) {
	dir := b.TempDir()
	base, override := filepath.Join(dir, "base.yaml"), filepath.Join(dir, "override.yaml")
	require.NoError(b, os.WriteFile(base, []byte("version: \"1\"\nrouter_config_path: config.json\n"), 0600))
	require.NoError(b, os.WriteFile(override, []byte("version: \"1\"\nlog_level: info\n"), 0600))
	for _, tc := range []struct {
		name  string
		paths []string
	}{
		{"Single", []string{base}},
		{"Merged", []string{base, override}},
	} {
		for _, mode := range []string{"Serial", "Parallel"} {
			b.Run(tc.name+"/"+mode, func(b *testing.B) {
				_, err := LoadConfig(tc.paths)
				require.NoError(b, err)
				b.ReportAllocs()
				b.ResetTimer()
				if mode == "Parallel" {
					b.RunParallel(func(pb *testing.PB) {
						for pb.Next() {
							if _, err := LoadConfig(tc.paths); err != nil {
								b.Error(err)
								return
							}
						}
					})
					return
				}
				for b.Loop() {
					if _, err := LoadConfig(tc.paths); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
