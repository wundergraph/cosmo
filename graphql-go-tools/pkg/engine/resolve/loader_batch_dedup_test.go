package resolve

import (
	"context"
	"testing"

	"github.com/cespare/xxhash/v2"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"
)

// The known xxhash collision pair, see caching.TestKeyCollisionResistance.
const (
	collidingRepA = "user-ba3756407998bfc3"
	collidingRepB = "user-70ca41f165edbbb0"
)

// plainIDTemplate renders an item's id unquoted, so the rendered bytes are
// exactly the id and a colliding pair can be fed through as items.
func plainIDTemplate() InputTemplate {
	return InputTemplate{Segments: []TemplateSegment{{
		SegmentType:        VariableSegmentType,
		VariableKind:       ObjectVariableKind,
		VariableSourcePath: []string{"id"},
		Renderer:           NewPlainVariableRenderer(),
	}}}
}

func TestPrepareBatchEntityFetchDedup(t *testing.T) {
	require.Equal(t, xxhash.Sum64String(collidingRepA), xxhash.Sum64String(collidingRepB), "the pair must collide under xxhash")

	static := func(s string) InputTemplate {
		return InputTemplate{Segments: []TemplateSegment{{SegmentType: StaticSegmentType, Data: []byte(s)}}}
	}
	fetch := &BatchEntityFetch{
		Input: BatchInput{
			Header:    static("["),
			Items:     []InputTemplate{plainIDTemplate()},
			Separator: static(","),
			Footer:    static("]"),
		},
	}
	prepare := func(t *testing.T, doc string) (*result, *preparedFetch, []*astjson.Value) {
		t.Helper()
		items := astjson.MustParse(doc).GetArray()
		loader := &Loader{ctx: NewContext(context.Background())}
		res, prepared := &result{}, &preparedFetch{}
		require.NoError(t, loader.prepareBatchEntityFetch(&FetchItem{}, fetch, items, res, prepared))
		t.Cleanup(func() { batchEntityToolPool.Put(res.tools) })
		return res, prepared, items
	}

	t.Run("equal representations share one slot", func(t *testing.T) {
		res, prepared, items := prepare(t, `[{"id":"a"},{"id":"b"},{"id":"a"}]`)
		require.Equal(t, "[a,b]", string(prepared.input))
		require.Equal(t, [][]*astjson.Value{{items[0], items[2]}, {items[1]}}, res.batchStats)
	})

	t.Run("a second batch leaves the first input and interleaved targets intact", func(t *testing.T) {
		first, input, items := prepare(t, `[{"id":"a"},{"id":"b"},{"id":"b"},{"id":"c"},{"id":"a"},{"id":"b"}]`)
		second, next, other := prepare(t, `[{"id":"b"},{"id":"a"}]`)
		require.Equal(t, "[b,a]", string(next.input))
		checkBatchTargets(t, second.batchStats, other, [][]int{{0}, {1}})
		require.Equal(t, "[a,b,c]", string(input.input))
		checkBatchTargets(t, first.batchStats, items, [][]int{{0, 4}, {1, 2, 5}, {3}})
	})

	t.Run("representations colliding under the 64-bit hash keep their own slots", func(t *testing.T) {
		res, prepared, items := prepare(t, `[{"id":"`+collidingRepA+`"},{"id":"`+collidingRepB+`"},{"id":"`+collidingRepB+`"}]`)
		require.Equal(t, "["+collidingRepA+","+collidingRepB+"]", string(prepared.input))
		require.Equal(t, [][]*astjson.Value{{items[0]}, {items[1], items[2]}}, res.batchStats)
	})
}

func TestRenderEntryRepresentationsDedup(t *testing.T) {
	render := func(t *testing.T, doc string) (*result, []byte, []*astjson.Value) {
		t.Helper()
		items := astjson.MustParse(doc).GetArray()
		loader := &Loader{ctx: NewContext(context.Background())}
		tools := batchEntityToolPool.Get()
		t.Cleanup(func() { batchEntityToolPool.Put(tools) })
		entry := &MultiEntityFetchEntry{Representations: plainIDTemplate()}
		res := &result{}
		rendered, err := loader.renderEntryRepresentations(entry, res, items, arena.NewArenaBuffer(tools.a), tools, false)
		require.NoError(t, err)
		require.True(t, rendered.entryIncluded)
		return res, rendered.representationBuffer, items
	}

	t.Run("equal representations share one slot", func(t *testing.T) {
		res, reps, items := render(t, `[{"id":"a"},{"id":"b"},{"id":"a"}]`)
		require.Equal(t, "a,b", string(reps))
		require.Equal(t, [][]*astjson.Value{{items[0], items[2]}, {items[1]}}, res.batchStats)
	})

	t.Run("separate entries share the input arena but have independent groups", func(t *testing.T) {
		tools := batchEntityToolPool.Get()
		defer batchEntityToolPool.Put(tools)
		loader := &Loader{ctx: NewContext(t.Context())}
		itemBuf := arena.NewArenaBuffer(tools.a)
		entry := &MultiEntityFetchEntry{Representations: plainIDTemplate(), SkipNullItems: true}
		first := astjson.MustParse(`[{"id":null},{"id":"a"},{"id":"b"},{"id":"a"}]`).GetArray()
		second := astjson.MustParse(`[{"id":"b"},{"id":null},{"id":"a"}]`).GetArray()
		a, b := &result{}, &result{}
		one, err := loader.renderEntryRepresentations(entry, a, first, itemBuf, tools, false)
		require.NoError(t, err)
		two, err := loader.renderEntryRepresentations(entry, b, second, itemBuf, tools, false)
		require.NoError(t, err)
		require.Equal(t, "a,b", string(one.representationBuffer))
		require.Equal(t, "b,a", string(two.representationBuffer))
		checkBatchTargets(t, a.batchStats, first, [][]int{{1, 3}, {2}})
		checkBatchTargets(t, b.batchStats, second, [][]int{{0}, {2}})
	})

	t.Run("representations colliding under the 64-bit hash keep their own slots", func(t *testing.T) {
		res, reps, items := render(t, `[{"id":"`+collidingRepA+`"},{"id":"`+collidingRepB+`"},{"id":"`+collidingRepB+`"}]`)
		require.Equal(t, collidingRepA+","+collidingRepB, string(reps))
		require.Equal(t, [][]*astjson.Value{{items[0]}, {items[1], items[2]}}, res.batchStats)
	})
}

func checkBatchTargets(t *testing.T, groups [][]*astjson.Value, items []*astjson.Value, want [][]int) {
	t.Helper()
	require.Len(t, groups, len(want))
	for g, positions := range want {
		require.Len(t, groups[g], len(positions))
		require.Equal(t, len(positions), cap(groups[g]))
		for i, pos := range positions {
			require.Same(t, items[pos], groups[g][i])
		}
	}
}

func TestBatchIndex(t *testing.T) {
	items := astjson.MustParse(`[{"id":"b"},{"id":"a"},{"id":"b"}]`).GetArray()
	b := acquireBatchIndex(len(items))
	defer b.release()
	require.Empty(t, b.byHash)
	require.Empty(t, b.targets)
	require.Empty(t, b.counts)
	input := []byte("[b,a]")
	b.add(42, 1, 2, 0)
	require.False(t, b.duplicate(42, input, []byte("a"), 1))
	b.add(73, 3, 4, 1)
	require.Equal(t, map[uint64]batchItemRef{42: {0, 1, 2}, 73: {1, 3, 4}}, b.byHash)
	require.True(t, b.duplicate(42, input, []byte("b"), 2))
	require.Equal(t, []int{2, 1}, b.counts)
	require.Equal(t, []batchTarget{{0, 0}, {1, 1}, {0, 2}}, b.targets)
	tools := batchEntityToolPool.Get()
	defer batchEntityToolPool.Put(tools)
	groups := b.groupTargets(tools, items)
	require.Equal(t, []int{2, 3}, b.counts)
	b.reset()
	require.Empty(t, b.byHash)
	require.Empty(t, b.targets)
	require.Empty(t, b.counts)
	checkBatchTargets(t, groups, items, [][]int{{0, 2}, {1}})
}

func TestBatchIndexTargetStorage(t *testing.T) {
	tools := &batchEntityTools{
		a:      arena.NewMonotonicArena(),
		groups: make([][]*astjson.Value, 0, 4),
		flat:   make([]*astjson.Value, 0, 4),
	}
	arena.Allocate[byte](tools.a)
	items := astjson.MustParse(`[{"id":"a"},{"id":"b"}]`).GetArray()
	index := acquireBatchIndex(len(items))
	defer index.release()
	index.add(1, 0, 1, 0)
	index.add(2, 2, 3, 1)
	first := index.groupTargets(tools, items)
	require.Equal(t, 2, cap(first))
	firstSlot, firstGroup := &first[0][0], &first[0]
	checkBatchTargets(t, first, items, [][]int{{0}, {1}})
	require.Equal(t, 1, tools.a.Len())
	tools.reset()
	require.Zero(t, tools.a.Len())
	require.Empty(t, tools.groups)
	require.Empty(t, tools.flat)
	require.Equal(t, make([][]*astjson.Value, 2), tools.groups[:2])
	require.Equal(t, make([]*astjson.Value, 2), tools.flat[:2])

	second := index.groupTargets(tools, items)
	require.Same(t, firstSlot, &second[0][0])
	require.Same(t, firstGroup, &second[0])
	reversed := []*astjson.Value{items[1], items[0]}
	third := index.groupTargets(tools, reversed)
	checkBatchTargets(t, second, items, [][]int{{0}, {1}})
	checkBatchTargets(t, third, items, [][]int{{1}, {0}})
}
