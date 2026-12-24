//go:build !race

package resolve

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"
)

// The race detector deliberately discards some sync.Pool entries.
func TestEntityKeyScratchReuse(t *testing.T) {
	ctx := t.Context()
	renderer := representationRenderer(productKey(), true)
	hit := astjson.MustParse(`{"__typename":"Product","id":1}`)
	miss := astjson.MustParse(`{"__typename":"Product"}`)
	var out bytes.Buffer
	require.Zero(t, testing.AllocsPerRun(100, func() {
		out.Reset()
		if err := renderer.RenderVariable(ctx, hit, &out); err != nil {
			t.Fatal(err)
		}
		if err := renderer.RenderVariable(ctx, miss, &out); err != nil {
			t.Fatal(err)
		}
	}))
	require.Equal(t, `{"__typename":"Product","id":1}{"__typename":"Product","id":null}`, out.String())
}
