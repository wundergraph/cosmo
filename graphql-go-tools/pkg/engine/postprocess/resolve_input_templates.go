package postprocess

import (
	"hash/maphash"
	"strconv"
	"strings"
	"sync"
	"weak"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

// resolveInputTemplates is a postprocessor that resolves input template
type resolveInputTemplates struct {
	static  *staticTemplates
	disable bool
}

func (r *resolveInputTemplates) ProcessFetchTree(root *resolve.FetchTreeNode) {
	if r.disable {
		return
	}
	r.traverseNode(root)
}

func (r *resolveInputTemplates) ProcessTrigger(trigger *resolve.GraphQLSubscriptionTrigger) {
	if r.disable {
		return
	}
	r.resolveInputTemplate(trigger.Variables, string(trigger.Input), &trigger.InputTemplate)
	trigger.Input = nil
	trigger.Variables = nil
}

func (r *resolveInputTemplates) traverseNode(node *resolve.FetchTreeNode) {
	if node == nil {
		return
	}
	switch node.Kind {
	case resolve.FetchTreeNodeKindSingle:
		if fetch, ok := node.Item.Fetch.(*resolve.SingleFetch); ok {
			r.traverseSingleFetch(fetch)
		}
	case resolve.FetchTreeNodeKindParallel:
		for i := range node.ChildNodes {
			r.traverseNode(node.ChildNodes[i])
		}
	case resolve.FetchTreeNodeKindSequence:
		for i := range node.ChildNodes {
			r.traverseNode(node.ChildNodes[i])
		}
	}
}

func (r *resolveInputTemplates) traverseSingleFetch(fetch *resolve.SingleFetch) {
	r.resolveInputTemplate(fetch.Variables, fetch.Input, &fetch.InputTemplate)
	fetch.Input = ""
	fetch.Variables = nil
	fetch.InputTemplate.SetTemplateOutputToNullOnVariableNull = fetch.SetTemplateOutputToNullOnVariableNull
	fetch.SetTemplateOutputToNullOnVariableNull = false
}

func resolveInputTemplate(variables resolve.Variables, input string, template *resolve.InputTemplate) {
	var r resolveInputTemplates
	r.resolveInputTemplate(variables, input, template)
}

func (r *resolveInputTemplates) resolveInputTemplate(variables resolve.Variables, input string, template *resolve.InputTemplate) {
	if input == "" {
		return
	}

	if !strings.Contains(input, "$$") {
		if r.static != nil && template.Segments == nil {
			template.ShareSegments(r.static.intern(input))
			return
		}
		template.Segments = append(template.Segments, resolve.TemplateSegment{
			SegmentType: resolve.StaticSegmentType,
			Data:        []byte(input),
		})
		return
	}

	count, staticBytes := inputTemplateSize(input)
	if count > cap(template.Segments)-len(template.Segments) {
		segments := make([]resolve.TemplateSegment, len(template.Segments), len(template.Segments)+count)
		copy(segments, template.Segments)
		template.Segments = segments
	}

	// Pack the literals together, limiting each slice so an append cannot
	// overwrite the next literal.
	data := make([]byte, staticBytes)
	isVariable := false
	for seg := range strings.SplitSeq(input, "$$") {
		switch {
		case isVariable:
			i, _ := strconv.Atoi(seg)
			variableTemplateSegment := (variables)[i].TemplateSegment()
			template.Segments = append(template.Segments, variableTemplateSegment)
			isVariable = false
		default:
			n := len(seg)
			copy(data, seg)
			template.Segments = append(template.Segments, resolve.TemplateSegment{
				SegmentType: resolve.StaticSegmentType,
				Data:        data[:n:n],
			})
			data = data[n:]
			isVariable = true
		}
	}
}

func inputTemplateSize(input string) (segments, staticBytes int) {
	for seg := range strings.SplitSeq(input, "$$") {
		if segments%2 == 0 {
			staticBytes += len(seg)
		}
		segments++
	}
	return segments, staticBytes
}

// InternStaticTemplates shares identical, literal-only fetch and trigger inputs.
// Reuse the option across processors to share one table. Treat the resulting
// template segments and their data as read-only after Process.
func InternStaticTemplates() ProcessorOption {
	templates := &staticTemplates{seed: maphash.MakeSeed()}
	return func(o *processorOptions) {
		o.staticTemplates = templates
	}
}

type staticTemplates struct {
	seed    maphash.Seed
	mu      sync.Mutex
	entries map[uint64]weak.Pointer[[1]resolve.TemplateSegment]
}

func (s *staticTemplates) intern(input string) []resolve.TemplateSegment {
	// Bound the table without keeping the input string alive as a map key.
	const slots = 1 << 14
	slot := maphash.String(s.seed, input) % slots
	s.mu.Lock()
	defer s.mu.Unlock()
	if prev := s.entries[slot].Value(); prev != nil && string(prev[0].Data) == input {
		return prev[:]
	}
	// Point directly at the backing array so any live plan keeps the entry alive.
	segments := &[1]resolve.TemplateSegment{{SegmentType: resolve.StaticSegmentType, Data: []byte(input)}}
	if s.entries == nil {
		s.entries = make(map[uint64]weak.Pointer[[1]resolve.TemplateSegment], 256)
	}
	s.entries[slot] = weak.Make(segments)
	return segments[:]
}
