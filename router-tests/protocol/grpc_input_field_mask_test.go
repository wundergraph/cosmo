package integration

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	projects "github.com/wundergraph/cosmo/demo/pkg/subgraphs/projects/generated"
	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router/pkg/config"
)

// The projects server uses the original generated types. It can still read the
// request and preserves the new mask as an unknown length-delimited field.
func inputFieldMaskPaths(t *testing.T, message proto.Message, fieldNumber protowire.Number) []string {
	t.Helper()
	fields := message.ProtoReflect().GetUnknown()
	number, kind, n := protowire.ConsumeTag(fields)
	require.Equal(t, fieldNumber, number)
	require.Equal(t, protowire.BytesType, kind)
	data, size := protowire.ConsumeBytes(fields[n:])
	require.Equal(t, len(fields)-n, size)
	var mask fieldmaskpb.FieldMask
	require.NoError(t, proto.Unmarshal(data, &mask))
	return mask.Paths
}

func TestGRPCInputFieldMask(t *testing.T) {
	const mask = `google.protobuf.FieldMask input_field_mask = `
	withMasks := strings.NewReplacer(
		`package service;`, `package service; import \"google/protobuf/field_mask.proto\";`,
		"message MutationAddProjectRequest {", "message MutationAddProjectRequest { "+mask+"2;",
		"message ProjectInput {", "message ProjectInput { "+mask+"6;",
		"message ResolveProjectSubProjectsArgs {", "message ResolveProjectSubProjectsArgs { "+mask+"2;",
	).Replace(testenv.ConfigWithGRPCJSONTemplate)

	for _, test := range []struct {
		name     string
		template string
		wire     bool
	}{
		{"The original schema sends no field masks", testenv.ConfigWithGRPCJSONTemplate, true},
		{"Wire encoding sends the fields supplied in each input message", withMasks, true},
		{"Protobuf reflection sends the fields supplied in each input message", withMasks, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var requests atomic.Pointer[projects.MutationAddProjectRequest]
			var resolverArgs atomic.Pointer[projects.ResolveProjectSubProjectsArgs]
			intercept := func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
				switch r := req.(type) {
				case *projects.MutationAddProjectRequest:
					requests.Store(r)
					return &projects.MutationAddProjectResponse{AddProject: &projects.Project{Name: r.Project.Name}}, nil
				case *projects.ResolveProjectSubProjectsRequest:
					resolverArgs.Store(r.FieldArgs)
				}
				return handler(ctx, req)
			}
			testenv.Run(t, &testenv.Config{
				RouterConfigJSONTemplate: test.template,
				EnableGRPC:               true,
				ModifyEngineExecutionConfiguration: func(cfg *config.EngineExecutionConfiguration) {
					cfg.EnableGRPCWireEncoding = test.wire
				},
				Subgraphs: testenv.SubgraphsConfig{Projects: testenv.SubgraphConfig{GRPCInterceptor: intercept}},
			}, func(t *testing.T, env *testenv.Environment) {
				const mutation = `mutation ($patch: ProjectInput!) { addProject(project: $patch) { name } }`
				addProject := func(query, variables string) *projects.MutationAddProjectRequest {
					t.Helper()
					response := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: query, Variables: []byte(variables)})
					require.JSONEq(t, `{"data":{"addProject":{"name":"Apollo"}}}`, response.Body)
					request := requests.Swap(nil)
					require.NotNil(t, request)
					return request
				}
				request := addProject(mutation, `{"patch":{"name":"Apollo","status":"ACTIVE","startDate":null,"description":""}}`)
				require.Nil(t, request.Project.StartDate)
				require.Nil(t, request.Project.EndDate)
				require.NotNil(t, request.Project.Description)
				require.Empty(t, *request.Project.Description)
				if test.template == testenv.ConfigWithGRPCJSONTemplate {
					require.Empty(t, request.ProtoReflect().GetUnknown())
					require.Empty(t, request.Project.ProtoReflect().GetUnknown())
					return
				}
				require.Equal(t, []string{"project"}, inputFieldMaskPaths(t, request, 2))
				require.ElementsMatch(t, []string{"name", "status", "start_date", "description"}, inputFieldMaskPaths(t, request.Project, 6))

				request = addProject(mutation, `{"patch":{"name":"Apollo","status":"ACTIVE"}}`)
				require.ElementsMatch(t, []string{"name", "status"}, inputFieldMaskPaths(t, request.Project, 6))

				const inline = `mutation ($date: String) {
					addProject(project: {name: "Apollo", status: ACTIVE, startDate: $date, endDate: null}) { name }
				}`
				request = addProject(inline, `{}`)
				require.ElementsMatch(t, []string{"name", "status", "end_date"}, inputFieldMaskPaths(t, request.Project, 6))
				request = addProject(inline, `{"date":null}`)
				require.ElementsMatch(t, []string{"name", "status", "start_date", "end_date"}, inputFieldMaskPaths(t, request.Project, 6))

				const query = `query ($flag: Boolean) { project(id: "1") { subProjects(includeArchived: $flag) { id } } }`
				for _, input := range []struct {
					name      string
					variables string
					paths     []string
				}{
					{"A null resolver variable appears in the mask", `{"flag":null}`, []string{"include_archived"}},
					{"An omitted resolver variable leaves the mask empty", `{}`, nil},
				} {
					t.Run(input.name, func(t *testing.T) {
						response := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: query, Variables: []byte(input.variables)})
						require.NotContains(t, response.Body, "errors")
						args := resolverArgs.Swap(nil)
						require.NotNil(t, args)
						require.Equal(t, input.paths, inputFieldMaskPaths(t, args, 2))
					})
				}
			})
		})
	}
}
