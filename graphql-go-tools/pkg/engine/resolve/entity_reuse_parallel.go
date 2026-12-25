package resolve

import (
	"slices"

	"github.com/wundergraph/astjson"
)

// maxSpareKeys keeps a pooled loader from holding the map of a large load.
const maxSpareKeys = 64

// entityProducer is a running load that others can wait for. Only a load that waits for
// nothing is registered, so a consumer never waits on itself or a cycle.
type entityProducer struct {
	link  *entityDependency
	fetch *preparedFetch
	keys  map[entityFieldKey]struct{} // Collected for the first consumer.
}

func (p *entityProducer) produces(l *Loader, key entityFieldKey) bool {
	if p.keys == nil {
		if p.keys = l.spareKeys; p.keys == nil {
			p.keys = make(map[entityFieldKey]struct{})
		}
		l.spareKeys = nil
		for res := range p.fetch.entityResults {
			if res.reuse == nil {
				continue
			}
			for _, miss := range res.reuse.misses {
				if miss.branch == nil || !miss.branch.Concurrent {
					continue
				}
				for _, field := range miss.branch.Produces {
					p.keys[res.parallelKey(miss, field)] = struct{}{}
				}
			}
		}
	}
	_, ok := p.keys[key]
	return ok
}

// mayProduce rules out loads without an entity of the scope and selection. It is cheaper than
// produces, because it does not need the representations.
func (p *entityProducer) mayProduce(scope entityScope, selection string) bool {
	if p.keys != nil {
		return true // The lookup costs less.
	}
	for res := range p.fetch.entityResults {
		if res.reuse == nil {
			continue
		}
		var seen *EntitySelection
		for _, miss := range res.reuse.misses {
			if miss.branch == seen || miss.branch == nil || !miss.branch.Concurrent {
				continue
			}
			seen = miss.branch
			if res.entityKey(miss).entityScope == scope &&
				slices.ContainsFunc(seen.Produces, func(field EntityField) bool { return field.Selection == selection }) {
				return true
			}
		}
	}
	return false
}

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

// Only wait for a single request that can satisfy every outstanding key.
// A partial overlap must not serialize two loads or hide an earlier producer.
func (l *Loader) matchEntityProducer(p *preparedFetch) *entityDependency {
	if len(l.producers) == 0 {
		return nil
	}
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
				// A producer needs every key, so the first one rules out most loads of other subgraphs.
				if keys == nil && !slices.ContainsFunc(l.producers, func(candidate entityProducer) bool {
					return candidate.mayProduce(res.entityKey(miss).entityScope, field.Selection)
				}) {
					return nil
				}
				keys = append(keys, res.parallelKey(miss, field))
			}
		}
	}
	if len(keys) == 0 {
		return nil
	}
	for i := range l.producers {
		candidate := &l.producers[i]
		if slices.ContainsFunc(keys, func(key entityFieldKey) bool { return !candidate.produces(l, key) }) {
			continue
		}
		// Allocate only after matching the actual representations.
		if link := candidate.link; link.done != nil {
			link.shared = true
		} else if l.entities.signal != nil {
			link.done, l.entities.signal = l.entities.signal, nil
		} else {
			link.done = make(chan struct{}, 1)
		}
		return &entityDependency{done: candidate.link.done, keys: keys}
	}
	return nil
}

func (l *Loader) connectEntityProducers(p *preparedFetch) {
	if p.skipLoad {
		return
	}
	if link := l.matchEntityProducer(p); link != nil {
		p.res.reuse.dependency = link
		return
	}
	for res := range p.entityResults {
		if res.reuse != nil && slices.ContainsFunc(res.reuse.misses, func(miss entityMiss) bool { return miss.branch != nil && miss.branch.Concurrent }) {
			p.res.reuse.dependency = &entityDependency{producer: true}
			l.producers = append(l.producers, entityProducer{link: p.res.reuse.dependency, fetch: p})
			return
		}
	}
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
	l.producers = slices.DeleteFunc(l.producers, func(p entityProducer) bool {
		if p.link == link && len(p.keys) <= maxSpareKeys {
			clear(p.keys)
			l.spareKeys = p.keys
		}
		return p.link == link
	})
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
