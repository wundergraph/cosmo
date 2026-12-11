package execution_config

import (
	"bytes"
	"fmt"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	nodev1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/node/v1"
)

func TestExecutionConfiguration(t *testing.T) {
	t.Run("no compatibility version is supported", func(t *testing.T) {
		observed, logs := observer.New(zapcore.DebugLevel)
		logger := newLogger(observed)
		assert.True(t, IsRouterCompatibleWithExecutionConfig(logger, ""))
		assert.Equal(t, 0, len(logs.All()))
	})

	t.Run("same compatibility version is supported", func(t *testing.T) {
		observed, logs := observer.New(zapcore.DebugLevel)
		logger := newLogger(observed)
		assert.True(t, IsRouterCompatibleWithExecutionConfig(logger, fmt.Sprintf("%d:0.1.0", RouterCompatibilityVersionThreshold)))
		assert.Equal(t, 0, len(logs.All()))
	})

	t.Run("return an error if compatibility version is unparsable #1", func(t *testing.T) {
		observed, logs := observer.New(zapcore.DebugLevel)
		logger := newLogger(observed)
		compatibilityVersion := "nonsense"
		assert.False(t, IsRouterCompatibleWithExecutionConfig(logger, compatibilityVersion))
		logsSlice := logs.All()
		assert.Equal(t, 1, len(logsSlice))
		assert.Equal(t, compatibilityVersionParseErrorMessage, logsSlice[0].Message)
		assert.Equal(t, zapcore.ErrorLevel, logsSlice[0].Level)
		assert.Equal(t, 1, len(logsSlice[0].Context))
		assert.Equal(t, zap.String("compatibility_version", compatibilityVersion), logsSlice[0].Context[0])
	})

	t.Run("return an error if compatibility version is unparsable #2", func(t *testing.T) {
		observed, logs := observer.New(zapcore.DebugLevel)
		logger := newLogger(observed)
		compatibilityVersion := "1:2:3"
		assert.False(t, IsRouterCompatibleWithExecutionConfig(logger, compatibilityVersion))
		logsSlice := logs.All()
		assert.Equal(t, 1, len(logsSlice))
		assert.Equal(t, compatibilityVersionParseErrorMessage, logsSlice[0].Message)
		assert.Equal(t, zapcore.ErrorLevel, logsSlice[0].Level)
		assert.Equal(t, 1, len(logsSlice[0].Context))
		assert.Equal(t, zap.String("compatibility_version", compatibilityVersion), logsSlice[0].Context[0])
	})

	t.Run("return an error if the router compatibility version is unparsable", func(t *testing.T) {
		observed, logs := observer.New(zapcore.DebugLevel)
		logger := newLogger(observed)
		compatibilityVersion := "a:0.1.0"
		assert.False(t, IsRouterCompatibleWithExecutionConfig(logger, compatibilityVersion))
		logsSlice := logs.All()
		assert.Equal(t, 1, len(logsSlice))
		assert.Equal(t, routerCompatibilityVersionParseErrorMessage, logsSlice[0].Message)
		assert.Equal(t, zapcore.ErrorLevel, logsSlice[0].Level)
		assert.Equal(t, 1, len(logsSlice[0].Context))
		assert.Equal(t, zap.String("compatibility_version", compatibilityVersion), logsSlice[0].Context[0])
	})

	t.Run("return an error if the maximum router compatibility version threshold of the router is exceeded", func(t *testing.T) {
		observed, logs := observer.New(zapcore.DebugLevel)
		logger := newLogger(observed)
		nextVersion := int64(RouterCompatibilityVersionThreshold + 1)
		compVersion := "0.1.0"
		compatibilityVersion := fmt.Sprintf("%d:%s", nextVersion, compVersion)
		assert.False(t, IsRouterCompatibleWithExecutionConfig(logger, compatibilityVersion))
		logsSlice := logs.All()
		assert.Equal(t, 1, len(logsSlice))
		assert.Equal(t, executionConfigVersionThresholdExceededError(nextVersion), logsSlice[0].Message)
		assert.Equal(t, zapcore.ErrorLevel, logsSlice[0].Level)
		assert.Equal(t, 2, len(logsSlice[0].Context))
		assert.Equal(t, zap.Int64("router_compatibility_version", nextVersion), logsSlice[0].Context[0])
		assert.Equal(t, zap.String("composition_package_version", compVersion), logsSlice[0].Context[1])
	})

	t.Run("return a warning if the router compatibility version is insufficient", func(t *testing.T) {
		observed, logs := observer.New(zapcore.DebugLevel)
		logger := newLogger(observed)
		previousVersion := int64(RouterCompatibilityVersionThreshold - 1)
		compVersion := "0.1.0"
		compatibilityVersion := fmt.Sprintf("%d:%s", previousVersion, compVersion)
		assert.True(t, IsRouterCompatibleWithExecutionConfig(logger, compatibilityVersion))
		logsSlice := logs.All()
		assert.Equal(t, 1, len(logsSlice))
		assert.Equal(t, executionConfigVersionInsufficientWarning(previousVersion), logsSlice[0].Message)
		assert.Equal(t, zapcore.WarnLevel, logsSlice[0].Level)
		assert.Equal(t, 2, len(logsSlice[0].Context))
		assert.Equal(t, zap.Int64("router_compatibility_version", previousVersion), logsSlice[0].Context[0])
		assert.Equal(t, zap.String("composition_package_version", compVersion), logsSlice[0].Context[1])
	})
}

func newLogger(observed zapcore.Core) *zap.Logger {
	var buffer bytes.Buffer
	return zap.New(
		zapcore.NewTee(
			zapcore.NewCore(zapcore.NewJSONEncoder(zapcore.EncoderConfig{}), zapcore.AddSync(&buffer), zapcore.DebugLevel),
			observed,
		),
	)
}

func TestContextExecutionVersion(t *testing.T) {
	t.Parallel()

	// Version 2 adds basic scalar context bindings, version 3 the Apollo-compatible context capabilities,
	// and version 4 the projections into input objects.
	for _, version := range []string{"2:0.1.0", "3:0.1.0", "4:0.1.0"} {
		observed, logs := observer.New(zapcore.DebugLevel)
		assert.True(t, IsRouterCompatibleWithExecutionConfig(newLogger(observed), version), version)
		for _, entry := range logs.All() {
			assert.NotEqual(t, zapcore.ErrorLevel, entry.Level, entry.Message)
		}
	}
}

func TestContextWireContract(t *testing.T) {
	t.Parallel()

	t.Run("data source allocates fresh fields for context providers and arguments", func(t *testing.T) {
		t.Parallel()
		descriptor := (&nodev1.DataSourceConfiguration{}).ProtoReflect().Descriptor()

		providers := descriptor.Fields().ByName("context_providers")
		require.NotNil(t, providers)
		assert.Equal(t, protoreflect.FieldNumber(20), providers.Number())
		assert.Equal(t, protoreflect.Repeated, providers.Cardinality())
		assert.Equal(t, protoreflect.FullName("wg.cosmo.node.v1.ContextProvider"), providers.Message().FullName())

		arguments := descriptor.Fields().ByName("context_arguments")
		require.NotNil(t, arguments)
		assert.Equal(t, protoreflect.FieldNumber(21), arguments.Number())
		assert.Equal(t, protoreflect.Repeated, arguments.Cardinality())
		assert.Equal(t, protoreflect.FullName("wg.cosmo.node.v1.ContextArgument"), arguments.Message().FullName())

		for _, number := range []protoreflect.FieldNumber{18, 19} {
			assert.True(t, descriptor.ReservedRanges().Has(number), "field %d must stay reserved", number)
			assert.Nil(t, descriptor.Fields().ByNumber(number))
		}
	})

	t.Run("context argument keeps the selection at field 6 and reserves field 5", func(t *testing.T) {
		t.Parallel()
		descriptor := (&nodev1.ContextArgument{}).ProtoReflect().Descriptor()

		expected := map[protoreflect.Name]protoreflect.FieldNumber{
			"context_name":      1,
			"type_name":         2,
			"field_name":        3,
			"argument_name":     4,
			"context_selection": 6,
		}
		assert.Equal(t, len(expected), descriptor.Fields().Len())
		for name, number := range expected {
			field := descriptor.Fields().ByName(name)
			require.NotNil(t, field, name)
			assert.Equal(t, number, field.Number(), name)
			assert.Equal(t, protoreflect.StringKind, field.Kind(), name)
		}
		assert.True(t, descriptor.ReservedRanges().Has(5))
		assert.Nil(t, descriptor.Fields().ByNumber(5))
	})

	t.Run("context provider holds a concrete or an abstract provider in one oneof", func(t *testing.T) {
		t.Parallel()
		descriptor := (&nodev1.ContextProvider{}).ProtoReflect().Descriptor()

		assert.Equal(t, protoreflect.FieldNumber(1), descriptor.Fields().ByName("context_name").Number())
		oneof := descriptor.Oneofs().ByName("provider")
		require.NotNil(t, oneof)
		require.Equal(t, 2, oneof.Fields().Len())
		assert.Equal(t, protoreflect.FieldNumber(2), oneof.Fields().ByName("concrete").Number())
		assert.Equal(t, protoreflect.FieldNumber(3), oneof.Fields().ByName("abstract").Number())

		abstract := (&nodev1.AbstractContextProvider{}).ProtoReflect().Descriptor()
		assert.Equal(t, protoreflect.FieldNumber(1), abstract.Fields().ByName("type_name").Number())
		assert.Equal(t, protoreflect.FieldNumber(2), abstract.Fields().ByName("concrete_type_names").Number())
		assert.Equal(t, protoreflect.Repeated, abstract.Fields().ByName("concrete_type_names").Cardinality())
		concrete := (&nodev1.ConcreteContextProvider{}).ProtoReflect().Descriptor()
		assert.Equal(t, protoreflect.FieldNumber(1), concrete.Fields().ByName("type_name").Number())
	})

	t.Run("the reader decodes the data source that the TypeScript builder wrote", func(t *testing.T) {
		t.Parallel()
		binary, err := os.ReadFile("testdata/context-datasource.binpb")
		require.NoError(t, err)
		jsonData, err := os.ReadFile("testdata/context-datasource.json")
		require.NoError(t, err)

		var fromBinary nodev1.DataSourceConfiguration
		require.NoError(t, proto.Unmarshal(binary, &fromBinary))
		var fromJSON nodev1.DataSourceConfiguration
		require.NoError(t, protojson.Unmarshal(jsonData, &fromJSON))
		require.True(t, proto.Equal(&fromBinary, &fromJSON))
		assert.Empty(t, fromBinary.ProtoReflect().GetUnknown())

		providers := fromBinary.GetContextProviders()
		require.Len(t, providers, 2)
		assert.Equal(t, "employee", providers[0].GetContextName())
		assert.Equal(t, "Employee", providers[0].GetConcrete().GetTypeName())
		assert.Nil(t, providers[0].GetAbstract())
		assert.Equal(t, "account", providers[1].GetContextName())
		assert.Equal(t, "Account", providers[1].GetAbstract().GetTypeName())
		assert.Equal(t, []string{"Employee"}, providers[1].GetAbstract().GetConcreteTypeNames())

		arguments := fromBinary.GetContextArguments()
		require.Len(t, arguments, 1)
		assert.Equal(t, "employee", arguments[0].GetContextName())
		assert.Equal(t, "Wallet", arguments[0].GetTypeName())
		assert.Equal(t, "quote", arguments[0].GetFieldName())
		assert.Equal(t, "tier", arguments[0].GetArgumentName())
		assert.Equal(t, "{ tier }", arguments[0].GetContextSelection())
		assert.Equal(t, []string{"tier"}, selectedFieldNames(t, arguments[0].GetContextSelection()))

		reencoded, err := proto.MarshalOptions{Deterministic: true}.Marshal(&fromBinary)
		require.NoError(t, err)
		assert.Equal(t, binary, reencoded)
		reencodedJSON, err := protojson.Marshal(&fromBinary)
		require.NoError(t, err)
		assert.JSONEq(t, string(jsonData), string(reencodedJSON))
	})

	t.Run("the router configuration reader keeps context metadata on its data source", func(t *testing.T) {
		t.Parallel()
		dataSource, err := os.ReadFile("testdata/context-datasource.json")
		require.NoError(t, err)

		cfg, err := UnmarshalConfig([]byte(`{"engineConfig":{"datasourceConfigurations":[` + string(dataSource) + `]}}`))
		require.NoError(t, err)
		dataSources := cfg.GetEngineConfig().GetDatasourceConfigurations()
		require.Len(t, dataSources, 1)
		assert.Len(t, dataSources[0].GetContextProviders(), 2)
		assert.Len(t, dataSources[0].GetContextArguments(), 1)
	})

	// The two payloads reproduce the outer field 18 and 19 shapes of the earlier drafts.
	// The verbose draft wrote arguments at field 18, the paired draft wrote providers at 18 and arguments at 19.
	legacyPayloads := map[string][]byte{
		"verbose draft arguments at field 18": appendMessageField(nil, 18,
			appendStringFields(nil, "Wallet", "quote", "v", "String", "c", "{ locale }"),
		),
		"paired draft providers at field 18 and arguments at field 19": appendMessageField(
			appendMessageField(nil, 18, appendMessageField(appendStringFields(nil, "c"), 2, appendStringFields(nil, "Account"))),
			19, appendContextArgument(nil, map[protowire.Number]string{1: "c", 2: "Wallet", 3: "quote", 4: "v", 6: "{ locale }"}),
		),
	}
	for name, payload := range legacyPayloads {
		t.Run("the "+name+" populates no context list", func(t *testing.T) {
			t.Parallel()
			var dataSource nodev1.DataSourceConfiguration
			require.NoError(t, proto.Unmarshal(payload, &dataSource))

			assert.Empty(t, dataSource.GetContextProviders())
			assert.Empty(t, dataSource.GetContextArguments())
			assert.Equal(t, payload, []byte(dataSource.ProtoReflect().GetUnknown()))
		})
	}

	t.Run("a former argument type string at field 5 does not populate the selection", func(t *testing.T) {
		t.Parallel()
		var onlyFieldFive nodev1.ContextArgument
		require.NoError(t, proto.Unmarshal(appendContextArgument(nil, map[protowire.Number]string{
			1: "employee", 2: "Wallet", 3: "quote", 4: "tier", 5: "String",
		}), &onlyFieldFive))
		assert.Equal(t, "", onlyFieldFive.GetContextSelection())
		assert.Equal(t, "tier", onlyFieldFive.GetArgumentName())
		assert.NotEmpty(t, onlyFieldFive.ProtoReflect().GetUnknown())

		var bothFields nodev1.ContextArgument
		require.NoError(t, proto.Unmarshal(appendContextArgument(nil, map[protowire.Number]string{
			1: "employee", 2: "Wallet", 3: "quote", 4: "tier", 5: "String", 6: "{ tier }",
		}), &bothFields))
		assert.Equal(t, "{ tier }", bothFields.GetContextSelection())
	})
}

// appendStringFields appends the values as string fields numbered from 1.
func appendStringFields(b []byte, values ...string) []byte {
	for i, value := range values {
		b = protowire.AppendTag(b, protowire.Number(i+1), protowire.BytesType)
		b = protowire.AppendString(b, value)
	}
	return b
}

// appendContextArgument appends string fields in ascending field order.
func appendContextArgument(b []byte, fields map[protowire.Number]string) []byte {
	for number := protowire.Number(1); number <= 6; number++ {
		if value, ok := fields[number]; ok {
			b = protowire.AppendTag(b, number, protowire.BytesType)
			b = protowire.AppendString(b, value)
		}
	}
	return b
}

func appendMessageField(b []byte, number protowire.Number, message []byte) []byte {
	b = protowire.AppendTag(b, number, protowire.BytesType)
	return protowire.AppendBytes(b, message)
}

// selectedFieldNames parses a context selection and returns the names of its top-level fields.
func selectedFieldNames(t *testing.T, selection string) []string {
	t.Helper()
	document, report := astparser.ParseGraphqlDocumentString(selection)
	require.False(t, report.HasErrors(), report.Error())
	require.Len(t, document.OperationDefinitions, 1)
	var names []string
	for _, ref := range document.SelectionSetFieldSelections(document.OperationDefinitions[0].SelectionSet) {
		names = append(names, document.FieldNameString(document.Selections[ref].Ref))
	}
	return names
}
