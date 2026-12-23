package customscalars

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/type/decimal"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/wundergraph/astjson"
)

func TestGRPCDecimal(t *testing.T) {
	t.Run("Decimal strings preserve precision, trailing zeros and exponents", func(t *testing.T) {
		for _, value := range []string{"12345678901234567890.012345678900", "-0.0100", "1.23E+45", ".5"} {
			msg := dynamicpb.NewMessage((&decimal.Decimal{}).ProtoReflect().Descriptor())
			require.NoError(t, decimalFromJSON(astjson.StringValue(nil, value), msg))
			require.Equal(t, value, msg.Get(msg.Descriptor().Fields().ByName("value")).String())
			result, err := decimalToJSON(nil, msg)
			require.NoError(t, err)
			require.Equal(t, value, string(result.GetStringBytes()))
		}
	})
	t.Run("An empty decimal string represents zero in both directions", func(t *testing.T) {
		msg := &decimal.Decimal{}
		result, err := decimalToJSON(nil, msg.ProtoReflect())
		require.NoError(t, err)
		require.Equal(t, "0", string(result.GetStringBytes()))
		require.NoError(t, decimalFromJSON(astjson.StringValue(nil, ""), msg.ProtoReflect()))
		require.Equal(t, "0", msg.Value)
	})
	t.Run("Numbers, objects and malformed decimal strings are rejected", func(t *testing.T) {
		for _, input := range []string{`1.5`, `"."`, `"NaN"`, `"1e"`, `"1,000"`, `{"value":"1.0"}`} {
			require.Error(t, decimalFromJSON(astjson.MustParse(input), (&decimal.Decimal{}).ProtoReflect()), input)
		}
	})
	t.Run("Malformed decimal strings from the service fail response conversion", func(t *testing.T) {
		_, err := decimalToJSON(nil, (&decimal.Decimal{Value: "invalid"}).ProtoReflect())
		require.ErrorContains(t, err, "invalid decimal string")
	})
}
