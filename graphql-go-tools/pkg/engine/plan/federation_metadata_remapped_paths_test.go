package plan

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafeparser"
)

func TestFieldsFromOtherResponseKeysAreTheOnesThatBothConfigurationsNeed(t *testing.T) {
	remapped := FederationFieldConfiguration{TypeName: "User", SelectionSet: "profile { id }", RemappedPaths: map[string]string{"User.profile.id": "__internal_id"}}

	for _, tc := range []struct {
		name     string
		other    FederationFieldConfiguration
		expected []string
	}{
		{"the same selection set without the other response key", FederationFieldConfiguration{TypeName: "User", SelectionSet: "profile { id }"}, []string{"profile", "profile.id"}},
		{"the same selection set with the same response key", remapped, nil},
		{"another selection set with the same field", FederationFieldConfiguration{TypeName: "User", SelectionSet: "name profile { ... on Private { id } }"}, []string{"profile", "profile.id"}},
		{"a field with the same name in another object", FederationFieldConfiguration{TypeName: "User", SelectionSet: "id account { id } profile { name }"}, nil},
		{"the same field of another type", FederationFieldConfiguration{TypeName: "Admin", SelectionSet: "profile { id }"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, remapped.fieldsFromOtherResponseKeys(tc.other))
			assert.Equal(t, tc.expected, tc.other.fieldsFromOtherResponseKeys(remapped))
		})
	}
}

func TestPathOfProviderStartsAtTheObjectOfTheConsumer(t *testing.T) {
	operation := unsafeparser.ParseGraphqlDocumentString("{ user { name profile { __internal_id: id } } }")
	fields := map[string]int{}
	for ref := range operation.Fields {
		fields[operation.FieldNameString(ref)] = ref
	}
	parentField := map[int]int{
		fields["user"]:    ast.InvalidRef,
		fields["name"]:    fields["user"],
		fields["profile"]: fields["user"],
		fields["id"]:      fields["profile"],
	}

	assert.Equal(t, "profile", pathOfProvider(&operation, parentField, fields["name"], fields["profile"]))
	assert.Equal(t, "profile.id", pathOfProvider(&operation, parentField, fields["name"], fields["id"]))
}
