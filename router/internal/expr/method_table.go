package expr

import (
	"reflect"
	"time"

	"github.com/expr-lang/expr"
)

// methodTable lists the methods an expression can call, so that a call of Headers.Get doesn't need reflection.
// An expression can't call a method that is missing here:
// add each type with methods that a field of Context or AccessLogContext, or the result of a method or a builtin, can have.
var methodTable = expr.WithMethodTable(expr.MethodTable{
	reflect.TypeFor[Context]():          methodsOf[Context](nil),
	reflect.TypeFor[*Context]():         methodsOf[*Context](nil),
	reflect.TypeFor[AccessLogContext](): methodsOf[AccessLogContext](nil),
	reflect.TypeFor[Headers]():          methodsOf[Headers](map[string]func(any) any{"Get": func(v any) any { return v.(Headers).Get }}),
	reflect.TypeFor[error]():            methodsOf[error](nil),
	reflect.TypeFor[time.Time]():        methodsOf[time.Time](map[string]func(any) any{"UnixMilli": func(v any) any { return v.(time.Time).UnixMilli }}),
	reflect.TypeFor[time.Duration]():    methodsOf[time.Duration](nil),
	reflect.TypeFor[time.Month]():       methodsOf[time.Month](nil),
	reflect.TypeFor[time.Weekday]():     methodsOf[time.Weekday](nil),
	reflect.TypeFor[*time.Location]():   methodsOf[*time.Location](nil),
})

// methodsOf describes all methods of T. Those without an entry in direct are bound with reflection.
func methodsOf[T any](direct map[string]func(any) any) []expr.MethodDesc {
	t := reflect.TypeFor[T]()
	methods := make([]expr.MethodDesc, t.NumMethod())
	for i := range methods {
		m := t.Method(i)
		bind := direct[m.Name]
		if bind == nil {
			bind = func(v any) any { return reflect.ValueOf(v).MethodByName(m.Name).Interface() }
		}
		methods[i] = expr.MethodDesc{Name: m.Name, FuncType: m.Type, Bind: bind}
	}
	return methods
}
