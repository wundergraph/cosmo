package customscalars

import (
	"errors"
	"regexp"

	"google.golang.org/genproto/googleapis/type/decimal"
	protoref "google.golang.org/protobuf/reflect/protoreflect"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"
	grpcdatasource "github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/grpc_datasource"
)

func init() {
	grpcdatasource.RegisterScalar((&decimal.Decimal{}).ProtoReflect().Descriptor(), grpcdatasource.ScalarCodec{
		FromJSON: decimalFromJSON,
		ToJSON:   decimalToJSON,
	})
}

// Validate the google.type.Decimal grammar without converting through float64.
// https://github.com/googleapis/googleapis/blob/master/google/type/decimal.proto
var decimalPattern = regexp.MustCompile(`^[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)

func decimalString(value string) (string, error) {
	// Google defines an empty Decimal.value as zero.
	if value == "" {
		return "0", nil
	}
	if !decimalPattern.MatchString(value) {
		return "", errors.New("invalid decimal string")
	}
	return value, nil
}

func decimalFromJSON(data *astjson.Value, msg protoref.Message) error {
	if data.Type() != astjson.TypeString {
		return errors.New("expected a decimal string")
	}
	value, err := decimalString(string(data.GetStringBytes()))
	if err != nil {
		return err
	}
	msg.Set(msg.Descriptor().Fields().ByName("value"), protoref.ValueOfString(value))
	return nil
}

func decimalToJSON(a arena.Arena, msg protoref.Message) (*astjson.Value, error) {
	value, err := decimalString(msg.Get(msg.Descriptor().Fields().ByName("value")).String())
	if err != nil {
		return nil, err
	}
	return astjson.StringValue(a, value), nil
}
