package postprocess

import (
	"strconv"
	"strings"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

// resolveInputTemplates is a postprocessor that resolves input template
type resolveInputTemplates struct {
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

func (r *resolveInputTemplates) resolveInputTemplate(variables resolve.Variables, input string, template *resolve.InputTemplate) {
	resolveInputTemplate(variables, input, template)
}

func resolveInputTemplate(variables resolve.Variables, input string, template *resolve.InputTemplate) {
	if input == "" {
		return
	}

	if !strings.Contains(input, "$$") {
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
