package grpcconnector

import (
	"testing"

	"github.com/stretchr/testify/require"

	grpcdatasource "github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/grpc_datasource"
)

func TestConnectorRegistersDecimalBeforeSchemaCompilation(t *testing.T) {
	_, err := grpcdatasource.NewProtoCompiler(`
 syntax = "proto3";
 package test;
 import "google/type/decimal.proto";
 message Price { google.type.Decimal amount = 1; }
 `, &grpcdatasource.GRPCMapping{})
	require.NoError(t, err)
}
