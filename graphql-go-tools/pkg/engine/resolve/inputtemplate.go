package resolve

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/escape"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/lexer/literal"
)

type SegmentType int

const (
	StaticSegmentType SegmentType = iota + 1
	VariableSegmentType
)

type TemplateSegment struct {
	SegmentType        SegmentType
	Data               []byte
	VariableKind       VariableKind
	VariableSourcePath []string
	Renderer           VariableRenderer
	Segments           []TemplateSegment
}

type InputTemplate struct {
	Segments []TemplateSegment
	// SetTemplateOutputToNullOnVariableNull will safely return "null" if one of the template variables renders to null
	// This is the case, e.g. when using batching and one sibling is null, resulting in a null value for one batch item
	// Returning null in this case tells the batch implementation to skip this item
	SetTemplateOutputToNullOnVariableNull bool

	sharedSegments bool
}

// ShareSegments sets segments that other plans use too, so that compacting this plan leaves them alone.
func (i *InputTemplate) ShareSegments(segments []TemplateSegment) {
	i.Segments = segments
	i.sharedSegments = true
}

func SetInputUndefinedVariables(preparedInput InputTemplateWriter, undefinedVariables []string) error {
	if len(undefinedVariables) > 0 {
		output, err := httpclient.SetUndefinedVariables(preparedInput.Bytes(), undefinedVariables)
		if err != nil {
			return err
		}

		preparedInput.Reset()
		_, _ = preparedInput.Write(output)
	}

	return nil
}

// errSetTemplateOutputNull is a private sentinel used for control flow to signal
// that the template output should be set to JSON null. It must not be surfaced
// to callers; renderSegments intercepts it and writes literal.NULL instead.
var errSetTemplateOutputNull = errors.New("set to null")

// InputTemplateWriter is used to decouple Buffer implementations from InputTemplate
// This way, the implementation can easily be swapped, e.g. between bytes.Buffer and similar implementations
type InputTemplateWriter interface {
	io.Writer
	io.StringWriter
	Reset()
	Bytes() []byte
}

func (i *InputTemplate) Render(ctx *Context, data *astjson.Value, preparedInput InputTemplateWriter) error {
	return i.RenderWithArena(ctx, nil, data, preparedInput)
}

// RenderWithArena may mutate data during null propagation. dataArena must be
// the arena that owns data, or nil for heap-backed data.
func (i *InputTemplate) RenderWithArena(ctx *Context, dataArena arena.Arena, data *astjson.Value, preparedInput InputTemplateWriter) error {
	var undefinedVariables []string

	if err := i.renderSegments(ctx, dataArena, data, i.Segments, preparedInput, &undefinedVariables); err != nil {
		return err
	}

	return SetInputUndefinedVariables(preparedInput, undefinedVariables)
}

func (i *InputTemplate) RenderAndCollectUndefinedVariables(ctx *Context, data *astjson.Value, preparedInput InputTemplateWriter, undefinedVariables *[]string) (err error) {
	err = i.renderSegments(ctx, nil, data, i.Segments, preparedInput, undefinedVariables)
	return
}

func (i *InputTemplate) renderSegments(ctx *Context, dataArena arena.Arena, data *astjson.Value, segments []TemplateSegment, preparedInput InputTemplateWriter, undefinedVariables *[]string) (err error) {
	for _, segment := range segments {
		switch segment.SegmentType {
		case StaticSegmentType:
			_, _ = preparedInput.Write(segment.Data)
		case VariableSegmentType:
			switch segment.VariableKind {
			case ObjectVariableKind:
				err = i.renderObjectVariable(ctx.Context(), dataArena, data, segment, preparedInput)
			case ContextVariableKind:
				var undefined bool
				undefined, err = i.renderContextVariable(ctx, segment, preparedInput)
				if undefined {
					*undefinedVariables = append(*undefinedVariables, segment.VariableSourcePath[0])
				}
			case ResolvableObjectVariableKind:
				reqCtx := ctx.Context()
				// A key plan has no field that reads the conditions of the operation, so it needs no context for them.
				renderer, ok := segment.Renderer.(*GraphQLVariableResolveRenderer)
				if ctx.ConditionsEvaluated && (!ok || len(renderer.key.fields) == 0) {
					reqCtx = WithConditionsContext(reqCtx, ctx.Conditions)
				}
				err = renderResponseVariable(reqCtx, dataArena, data, segment.Renderer, preparedInput)
			case HeaderVariableKind:
				err = i.renderHeaderVariable(ctx, segment.VariableSourcePath, preparedInput)
			default:
				err = fmt.Errorf("InputTemplate.Render: cannot resolve variable of kind: %d", segment.VariableKind)
			}

			if err != nil {
				if errors.Is(err, errSetTemplateOutputNull) {
					preparedInput.Reset()
					_, _ = preparedInput.Write(literal.NULL)
					return nil
				}
				return err
			}
		}
	}

	return err
}

func (i *InputTemplate) renderObjectVariable(ctx context.Context, dataArena arena.Arena, variables *astjson.Value, segment TemplateSegment, preparedInput InputTemplateWriter) error {
	value := variables.Get(segment.VariableSourcePath...)
	if value == nil || value.Type() == astjson.TypeNull {
		if i.SetTemplateOutputToNullOnVariableNull {
			return errSetTemplateOutputNull
		}
		_, _ = preparedInput.Write(literal.NULL)
		return nil
	}
	return renderResponseVariable(ctx, dataArena, value, segment.Renderer, preparedInput)
}

func renderResponseVariable(ctx context.Context, dataArena arena.Arena, data *astjson.Value, renderer VariableRenderer, out InputTemplateWriter) error {
	if arenaRenderer, ok := renderer.(interface {
		RenderVariableWithArena(context.Context, arena.Arena, *astjson.Value, io.Writer) error
	}); ok {
		return arenaRenderer.RenderVariableWithArena(ctx, dataArena, data, out)
	}
	return renderer.RenderVariable(ctx, data, out)
}

func (i *InputTemplate) renderContextVariable(ctx *Context, segment TemplateSegment, preparedInput InputTemplateWriter) (variableWasUndefined bool, err error) {
	value := ctx.VariablesView().Get(segment.VariableSourcePath...)
	if value == nil {
		_, _ = preparedInput.Write(literal.NULL)
		return true, nil
	}
	return false, segment.Renderer.RenderVariable(ctx.Context(), value, preparedInput)
}

// renderHeaderVariable writes the values of a request header, joined with
// commas. The input is JSON, so the values are written as the content of a JSON
// string: the input stays valid, and the data source receives the same value,
// whatever characters the header holds.
func (i *InputTemplate) renderHeaderVariable(ctx *Context, path []string, preparedInput InputTemplateWriter) error {
	if len(path) != 1 {
		return errHeaderPathInvalid
	}
	value := ctx.Request.Header.Values(path[0])
	for j := range value {
		if j != 0 {
			if _, err := preparedInput.Write(literal.COMMA); err != nil {
				return err
			}
		}
		if err := escape.WriteJSONString(preparedInput, value[j]); err != nil {
			return err
		}
	}
	return nil
}

// staticSize is the size of the rendered template without its variables.
func (i *InputTemplate) staticSize() (size int) {
	for j := range i.Segments {
		size += len(i.Segments[j].Data)
	}
	return size
}
