package resolve

import (
	"slices"

	"github.com/wundergraph/astjson"
)

// A parallel group is prepared in plan order. Only an earlier sibling
// can be a producer, so a consumer never waits on itself or a cycle.
type parallelEntityProducers map[entityFieldKey][]*entityDependency

type entityFieldKey struct {
	entityKey

	selection, variables string
}

func (res *result) parallelKey(miss entityMiss, field EntityField) entityFieldKey {
	return entityFieldKey{res.entityKey(miss), field.Selection, res.reuse.variables[field.Selection]}
}

type entityDependency struct {
	producer bool
	shared   bool
	done     chan struct{}
	keys     []entityFieldKey
}

func (p *preparedFetch) produces(typeName, selection string) bool {
	for res := range p.entityResults {
		if res.reuse == nil {
			continue
		}
		for _, branch := range res.reuse.plan.Selections {
			if branch.TypeName == typeName && slices.ContainsFunc(branch.Produces, func(output EntityField) bool {
				return output.Selection == selection
			}) {
				return true
			}
		}
	}
	return false
}

// A producer may be useful to the next wave but have no consumers here.
// Check the remaining sibling plans before allocating any tracking state.
func (p *preparedFetch) hasParallelConsumer(later []*FetchTreeNode) bool {
	matches := func(info *FetchInfo) bool {
		if info == nil || info.EntityReuse == nil || info.DataSourceID != p.res.ds.ID || info.DataSourceName != p.res.ds.Name {
			return false
		}
		for _, need := range info.EntityReuse.Selections {
			if !slices.ContainsFunc(need.Fields, func(field EntityField) bool {
				return !p.produces(need.TypeName, field.Selection)
			}) {
				return true
			}
		}
		return false
	}
	for _, node := range later {
		if node == nil || node.Kind != FetchTreeNodeKindSingle || node.Item == nil {
			continue
		}
		switch f := node.Item.Fetch.(type) {
		case *EntityFetch, *BatchEntityFetch:
			if matches(f.FetchInfo()) {
				return true
			}
		case *MultiEntityFetch:
			for i := range f.Input.Entries {
				if matches(f.Input.Entries[i].Info) {
					return true
				}
			}
		}
	}
	return false
}

// Only wait for a single request that can satisfy every outstanding key.
// A partial overlap must not serialize two loads or hide an earlier producer.
func (producers parallelEntityProducers) match(p *preparedFetch, index *entityIndex) *entityDependency {
	var keys []entityFieldKey
	for res := range p.entityResults {
		if res.reuse == nil || len(res.reuse.misses) == 0 {
			return nil
		}
		for _, miss := range res.reuse.misses {
			if miss.branch == nil {
				return nil
			}
			for _, field := range miss.branch.Fields {
				key := res.parallelKey(miss, field)
				if len(producers[key]) == 0 {
					return nil
				}
				keys = append(keys, key)
			}
		}
	}
	if len(keys) == 0 {
		return nil
	}
	for _, candidate := range producers[keys[0]] {
		if !slices.ContainsFunc(keys[1:], func(key entityFieldKey) bool {
			return !slices.Contains(producers[key], candidate)
		}) {
			// Allocate only after matching the actual representations.
			if candidate.done != nil {
				candidate.shared = true
			} else if index.signal != nil {
				candidate.done, index.signal = index.signal, nil
			} else {
				candidate.done = make(chan struct{}, 1)
			}
			return &entityDependency{done: candidate.done, keys: keys}
		}
	}
	return nil
}

func (producers *parallelEntityProducers) connect(p *preparedFetch, later []*FetchTreeNode, index *entityIndex) {
	if p.skipLoad {
		return
	}
	if *producers != nil {
		if link := producers.match(p, index); link != nil {
			p.res.reuse.dependency = link
			return
		}
	}
	if !p.hasParallelConsumer(later) {
		return
	}
	for res := range p.entityResults {
		if res.reuse == nil {
			continue
		}
		for _, miss := range res.reuse.misses {
			if miss.branch == nil {
				continue
			}
			for _, field := range miss.branch.Produces {
				producers.add(p.res.reuse, res.parallelKey(miss, field))
			}
		}
	}
}

func (producers *parallelEntityProducers) add(state *entityFetchState, key entityFieldKey) {
	if *producers == nil {
		*producers = make(parallelEntityProducers)
	}
	if state.dependency == nil {
		state.dependency = &entityDependency{producer: true}
	}
	(*producers)[key] = append((*producers)[key], state.dependency)
}

// entityResults yields the entries that would go out on the wire, together
// with their original merge targets. Batch targets are grouped in batchStats.
func (p *preparedFetch) entityResults(yield func(*result, []*astjson.Value) bool) {
	if p.multiEntries == nil {
		yield(p.res, p.items)
		return
	}
	for i := range p.multiEntries {
		entry := &p.multiEntries[i]
		if !entry.res.fetchSkipped && !yield(entry.res, entry.items) {
			return
		}
	}
}

// Even a producer exiting before merge must wait for sibling registration
// under the data lock. A buffered send cannot block on a cancelled consumer.
func (l *Loader) finishEntityProducer(link *entityDependency) {
	l.dataBuffer.Lock()
	defer l.dataBuffer.Unlock()
	if link.shared {
		close(link.done)
	} else if link.done != nil {
		link.done <- struct{}{}
	}
}

// A completed producer may have failed or omitted a field. In that case
// send the original, already prepared input, with its original target order.
func (l *Loader) retryEntityReuse(p *preparedFetch, received bool) {
	l.dataBuffer.Lock()
	defer l.dataBuffer.Unlock()
	link := p.res.reuse.dependency
	// Closed broadcasts and outstanding sends after cancellation are never reused.
	if received {
		l.entities.signal = link.done
	}
	for _, key := range link.keys {
		if l.entities.lookup(key.entityKey).find(key.selection, key.variables) == nil {
			return
		}
	}
	for res, items := range p.entityResults {
		for i, miss := range res.reuse.misses {
			targets := items
			if res.batchStats != nil {
				targets = res.batchStats[i]
			}
			for _, target := range targets {
				l.matchEntity(res, miss, target)
			}
		}
	}
	p.res.fetchSkipped = true
	p.skipLoad = true
}
