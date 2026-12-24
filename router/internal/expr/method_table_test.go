package expr

import (
	"errors"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/conf"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMethodTableListsAllMethodsThatExpressionsCanReach(t *testing.T) {
	t.Parallel()

	config := conf.CreateNew()
	methodTable(config)

	seen := map[reflect.Type]bool{}
	var visit func(reflect.Type)
	visit = func(typ reflect.Type) {
		if seen[typ] {
			return
		}
		seen[typ] = true

		var want, got []string
		for i := range typ.NumMethod() {
			m := typ.Method(i)
			want = append(want, m.Name)
			for j := range m.Type.NumOut() {
				visit(m.Type.Out(j))
			}
		}
		for _, m := range config.NtCache.Resolver.Methods(typ) {
			got = append(got, m.Name)
		}
		assert.Equal(t, want, got, typ.String())

		switch typ.Kind() {
		case reflect.Struct:
			for i := range typ.NumField() {
				if f := typ.Field(i); f.IsExported() && f.Tag.Get("expr") != "-" {
					visit(f.Type)
				}
			}
		case reflect.Pointer, reflect.Slice, reflect.Map:
			visit(typ.Elem())
		}
	}
	visit(reflect.TypeFor[Context]())
	visit(reflect.TypeFor[AccessLogContext]())
	// The builtins date, now, duration and timezone return these.
	visit(reflect.TypeFor[time.Time]())
	visit(reflect.TypeFor[time.Duration]())
	visit(reflect.TypeFor[*time.Location]())
}

func TestMethodTableGivesTheSameResultsAsReflection(t *testing.T) {
	t.Parallel()

	ctx := Context{}
	ctx.Request.Header.Header = http.Header{"X-Start": {"2026-01-02T03:04:05Z"}}
	ctx.Request.Error = errors.New("failed")
	ctx.Subgraph.Request.ClientTrace.FetchDuration = 1500 * time.Millisecond

	for source, want := range map[string]any{
		`request.header.Get('x-start')`:                                               "2026-01-02T03:04:05Z",
		`request.header.Get('X-Missing')`:                                             "",
		`get(request.header, 'Get')('X-Start')`:                                       "2026-01-02T03:04:05Z",
		`request.error.Error()`:                                                       "failed",
		`subgraph.request.clientTrace.fetchDuration.Seconds()`:                        1.5,
		`date(request.header.Get('X-Start')).UnixMilli()`:                             int64(1767323045000),
		`date(request.header.Get('X-Start')).Month().String()`:                        "January",
		`date(request.header.Get('X-Start')).Weekday().String()`:                      "Friday",
		`date(request.header.Get('X-Start')).In(timezone('UTC')).Location().String()`: "UTC",
		`duration('1h').Minutes()`:                                                    60.0,
		`Clone().request.header.Get("X-Start")`:                                       "2026-01-02T03:04:05Z",
	} {
		t.Run(source, func(t *testing.T) {
			reflected, reflectedErr := expr.Compile(source, expr.Env(Context{}), expr.AsAny())
			table, err := CreateNewExprManager().CompileAnyExpression(source)
			if reflectedErr != nil {
				require.EqualError(t, err, handleExpressionError(reflectedErr).Error())
				return
			}
			require.NoError(t, err)

			got, err := expr.Run(reflected, ctx)
			require.NoError(t, err)
			require.Equal(t, want, got)
			got, err = ResolveAnyExpression(table, ctx)
			require.NoError(t, err)
			require.Equal(t, want, got)
		})
	}
}

func BenchmarkHeaderExpression(b *testing.B) {
	program, err := CreateNewExprManager().CompileAnyExpression(`request.header.Get('X-Tenant')`)
	require.NoError(b, err)
	ctx := Context{Request: Request{Header: Headers{Header: http.Header{"X-Tenant": {"acme"}}}}}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := ResolveAnyExpression(program, ctx); err != nil {
			b.Fatal(err)
		}
	}
}
