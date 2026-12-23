package escape

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTemplateDelimiters(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty", in: "", want: ""},
		{name: "nothing to escape", in: `query($a: Int!){a(b: $a){c {d}}}`, want: `query($a: Int!){a(b: $a){c {d}}}`},
		{name: "template", in: `{{ name }}`, want: `{\u007b name }}`},
		{name: "variable placeholder", in: `$$0$$`, want: `$\u00240$\u0024`},
		{name: "runs of delimiters", in: `{{{ $$$ {{{{`, want: `{\u007b{ $\u0024$ {\u007b{\u007b`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			input := []byte(tt.in)
			got := TemplateDelimiters(input)
			assert.Equal(t, tt.want, string(got))
			assert.Equal(t, tt.in, string(input))
			if len(input) > 0 && tt.in == tt.want {
				assert.Same(t, &input[0], &got[0])
			}
			assert.NotContains(t, string(got), "{{")
			assert.NotContains(t, string(got), "$$")

			var decoded string
			assert.NoError(t, json.Unmarshal([]byte(`"`+string(got)+`"`), &decoded))
			assert.Equal(t, tt.in, decoded)
		})
	}
}

func TestTemplateDelimitersPreservesJSONEscapes(t *testing.T) {
	t.Parallel()

	const original = `"\{{ name }}" costs $$5, literal \u007b and \u0024`
	encoded, err := json.Marshal(original)
	require.NoError(t, err)
	escaped := TemplateDelimiters(encoded)
	assert.Equal(t, escaped, TemplateDelimiters(escaped))
	var decoded string
	require.NoError(t, json.Unmarshal(escaped, &decoded))
	assert.Equal(t, original, decoded)
}

func FuzzTemplateDelimiters(f *testing.F) {
	// Put mixed pairs, runs and near matches at every offset in a word.
	for i := range 8 {
		f.Add(strings.Repeat("x", i) + "{z$%{$$ {{{{$$$$" + strings.Repeat("x", 8))
	}
	replacer := strings.NewReplacer("{{", `{\u007b`, "$$", `$\u0024`)
	f.Fuzz(func(t *testing.T, s string) {
		got := TemplateDelimiters([]byte(s))
		if want := replacer.Replace(s); string(got) != want {
			t.Errorf("TemplateDelimiters(%q) = %q, want %q", s, got, want)
		}
	})
}

func BenchmarkTemplateDelimitersWithoutMatches(b *testing.B) {
	for _, tc := range []struct{ name, query string }{
		{"shorthand", `{product {__typename id}}`},
		{"nested", `{order {shippingInfo {details {trackingNumber carrier estimatedDelivery}}}}`},
		{"entity", `query($representations: [_Any!]!){_entities(representations: $representations){... on Product {__typename price}}}`},
	} {
		b.Run(tc.name, func(b *testing.B) {
			// The fetch builder passes the JSON-quoted query to TemplateDelimiters.
			input, err := json.Marshal(tc.query)
			require.NoError(b, err)
			b.ReportAllocs()
			for b.Loop() {
				TemplateDelimiters(input)
			}
		})
	}
}
