package core

import (
	"bytes"
	"math"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/cosmo/router/internal/sievecache"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
)

// The body match fixes the query and requested operation name. Each graph
// mux (schema version and feature flag) has its own prepared bodies.
// Keep the selected name separately because Parse can infer it.
type preparedOperation struct {
	name, kind, normalized string
	constants, extracted   string
	hasConstants           bool
	program                *atomic.Pointer[variableProgram] // for requests that miss this operation
	client, version, flag  string
	id, normalizationKey   uint64
	introspection          bool
	remapped               RemapVariablesCacheEntry
	variables              []preparedVariable
	inputTypes             int // How many types the checks of the variables cover.
}

type preparedVariable struct {
	name     string
	required bool
	check    func(*astjson.Value) bool
}

func (s *handlerScope) canPrepareOperation() bool {
	op := s.requestContext.operation
	return s.h.complexityLimits == nil && (s.h.accessController == nil || s.authenticationPass == authenticationPassNormal) &&
		!s.h.operationProcessor.parseKitOptions.validateInlineArguments.Enabled() &&
		!op.traceOptions.Enable && !op.executionOptions.IncludeQueryPlanInResponse && !op.executionOptions.SkipLoader &&
		!s.h.alwaysIncludeQueryPlan && !s.h.queryPlansLoggingEnabled &&
		!strings.Contains(s.r.Header.Get("Content-Type"), "multipart/form-data")
}

// A different request can be eligible for the same envelope even when
// this request's options, headers or encoded variables prevent admission.
func (s *handlerScope) canAdmitOperation() bool {
	client := s.requestContext.operation.clientInfo
	return s.canPrepareOperation() &&
		len(client.Name)+len(client.Version)+len(s.r.Header.Get(featureFlagHeader)) <= maxPreparedBodySize &&
		utf8.Valid(s.body) && !bytes.Contains(s.body, []byte(`\u`))
}

// Only admit unambiguous envelopes. Counting recognized keys also rejects
// duplicates, unrecognized spellings and extra fields accepted by encoding/json.
func (s *handlerScope) prepareOperation(o *OperationKit) *preparedOperation {
	if !s.canAdmitOperation() {
		return nil
	}
	body, err := astjson.ParseBytes(s.body)
	if err != nil {
		return nil
	}
	count := 0
	for _, key := range []string{"query", "operationName", "variables"} {
		if body.Get(key) != nil {
			count++
		}
	}
	client := s.requestContext.operation.clientInfo
	flag := s.r.Header.Get(featureFlagHeader)
	if count != body.GetObject().Len() || len(o.parsedOperation.NormalizedRepresentation) > maxPreparedBodySize {
		return nil
	}

	// A normalization hit leaves the text unparsed until a step needs the document.
	if o.ensureParsed() != nil {
		return nil
	}
	doc := o.kit.doc
	p := &preparedOperation{
		name:             o.parsedOperation.Request.OperationName,
		kind:             o.parsedOperation.Type,
		normalizationKey: o.normalizationCacheKey(nil),
		normalized:       o.parsedOperation.NormalizedRepresentation,
		client:           strings.Clone(client.Name),
		version:          strings.Clone(client.Version),
		flag:             strings.Clone(flag),
	}
	for _, arg := range doc.Arguments {
		switch arg.Value.Kind {
		case ast.ValueKindVariable:
		case ast.ValueKindObject, ast.ValueKindList:
			return nil
		default:
			p.hasConstants = true
		}
	}
	if hasScalarLiterals(doc) {
		p.program = new(atomic.Pointer[variableProgram])
	}
	compiler := inputCompiler{schema: o.operationProcessor.executor.ClientSchema, objects: make(map[int]inputCheck)}
	for _, ref := range doc.OperationDefinitions[o.operationDefinitionRef].VariableDefinitions.Refs {
		t := doc.VariableDefinitions[ref].Type
		if doc.VariableDefinitionHasDefaultValue(ref) {
			// Only the omitted case is eligible. An override, including
			// null, will be an extra key when checkFields checks the input.
			p.hasConstants = true
			continue
		}
		check := compiler.compile(doc, t)
		if check == nil {
			return nil
		}
		p.variables = append(p.variables, preparedVariable{
			name:     string(doc.VariableDefinitionNameBytes(ref)),
			required: doc.TypeIsNonNull(t),
			check:    check,
		})
	}
	p.inputTypes = compiler.types
	return p
}

// These checks only prove success. Let the normal validator handle all
// failures, including compatibility options that accept additional values.
func scalarCheck(name string) func(*astjson.Value) bool {
	switch name {
	case "String":
		return func(v *astjson.Value) bool { return v.Type() == astjson.TypeString }
	case "Boolean":
		return func(v *astjson.Value) bool { return v.Type() == astjson.TypeTrue || v.Type() == astjson.TypeFalse }
	case "ID":
		return func(v *astjson.Value) bool { return v.Type() == astjson.TypeString || v.Type() == astjson.TypeNumber }
	case "Float":
		return func(v *astjson.Value) bool { return v.Type() == astjson.TypeNumber }
	case "Int":
		return func(v *astjson.Value) bool {
			n, err := v.Float64()
			return err == nil && math.Trunc(n) == n && n >= math.MinInt32 && n <= math.MaxInt32
		}
	}
	return nil
}

func (p *preparedOperation) matches(s *handlerScope) bool {
	op := s.requestContext.operation
	if p == nil || !s.canPrepareOperation() || op.clientInfo.Name != p.client ||
		op.clientInfo.Version != p.version || s.r.Header.Get(featureFlagHeader) != p.flag {
		return false
	}
	return checkFields(p.variables, op.variables) && !bytes.Contains(s.body, []byte(`\u`)) && utf8.Valid(s.body)
}

// A formatter can edit string bytes after matches checked the inputs.
// Recheck the JSON only on edits, since an enum may no longer be valid.
func (b *preparedBody) acceptsFormatterEdits(original, current []byte) bool {
	if (original == nil && b.variables == string(current)) || bytes.Equal(original, current) {
		return true
	}
	value, err := astjson.ParseBytes(current)
	return err == nil && utf8.Valid(current) && !bytes.Contains(current, []byte(`\u`)) && checkFields(b.operation.variables, value)
}

func checkFields(fields []preparedVariable, object *astjson.Value) bool {
	// Counting matches rejects both duplicates and undeclared keys.
	matched := 0
	for _, field := range fields {
		value := object.Get(field.name)
		if value != nil {
			matched++
		}
		if value == nil || value.Type() == astjson.TypeNull {
			if field.required {
				return false
			}
		} else if !field.check(value) {
			return false
		}
	}
	return matched == object.GetObject().Len()
}

// Each underlying cache can evict independently. Keep the same reads,
// admission and hit counters, repopulating misses from the validated result.
func reuseEntry[V any](cache *sievecache.Cache[V], key uint64, entry V) bool {
	_, hit := cache.Get(key)
	if !hit {
		cache.Set(key, entry, 1)
	}
	return hit
}

func (o *OperationKit) restoreNormalization() bool {
	p := o.prepared
	// Read the same request bytes as ordinary normalization, including
	// in-place string edits made by the span formatter.
	o.kit.doc.Input.Variables = o.parsedOperation.Request.Variables
	o.parsedOperation.NormalizedRepresentation = p.normalized
	o.parsedOperation.NormalizationCacheHit = reuseEntry(o.cache.normalizationCache, p.normalizationKey,
		NormalizationCacheEntry{normalizedRepresentation: p.normalized, operationType: p.kind, variableProgram: p.program})
	return o.parsedOperation.NormalizationCacheHit
}
