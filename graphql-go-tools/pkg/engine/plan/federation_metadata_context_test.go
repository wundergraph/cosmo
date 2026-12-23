package plan

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFederationMetaData_ContextLookups(t *testing.T) {
	t.Parallel()

	t.Run("context arguments are found by type and field", func(t *testing.T) {
		t.Parallel()

		locale := ContextArgument{ContextName: "account", TypeName: "Wallet", FieldName: "quote", ArgumentName: "locale", ContextSelection: "{ locale }"}
		currency := ContextArgument{ContextName: "account", TypeName: "Wallet", FieldName: "quote", ArgumentName: "currency", ContextSelection: "{\n  currency\n}"}
		metadata := &DataSourceMetadata{
			FederationMetaData: FederationMetaData{
				ContextProviders: []ContextProvider{{ContextName: "account", Provider: ConcreteContextProvider{TypeName: "Member"}}},
				ContextArguments: []ContextArgument{locale, currency},
			},
		}
		require.NoError(t, metadata.Init())

		assert.Equal(t, []ContextArgument{locale, currency}, metadata.ContextArgumentsForField("Wallet", "quote"))
		assert.Nil(t, metadata.ContextArgumentsForField("Wallet", "balance"))
		assert.Nil(t, metadata.ContextArgumentsForField("Member", "quote"))
	})

	t.Run("context providers are found by type and context name", func(t *testing.T) {
		t.Parallel()

		provider := ContextProvider{ContextName: "member", Provider: ConcreteContextProvider{TypeName: "Member"}}
		metadata := &DataSourceMetadata{
			FederationMetaData: FederationMetaData{
				ContextProviders: []ContextProvider{provider},
			},
		}
		require.NoError(t, metadata.Init())

		got, ok := metadata.ContextProviderForType("Member", "member")
		require.True(t, ok)
		assert.Equal(t, provider, got)

		_, ok = metadata.ContextProviderForType("Member", "account")
		assert.False(t, ok)
		_, ok = metadata.ContextProviderForType("Team", "member")
		assert.False(t, ok)
	})

	t.Run("an abstract provider is found by its own type and its concrete types", func(t *testing.T) {
		t.Parallel()

		abstract := ContextProvider{ContextName: "account", Provider: AbstractContextProvider{TypeName: "Account", ConcreteTypeNames: []string{"Member", "Team"}}}
		metadata := &DataSourceMetadata{
			FederationMetaData: FederationMetaData{
				ContextProviders: []ContextProvider{abstract},
			},
		}
		require.NoError(t, metadata.Init())

		for _, typeName := range []string{"Account", "Member", "Team"} {
			got, ok := metadata.ContextProviderForType(typeName, "account")
			require.True(t, ok, typeName)
			assert.Equal(t, abstract, got, typeName)
		}
	})

	t.Run("a concrete provider wins over an abstract one in either order", func(t *testing.T) {
		t.Parallel()

		abstract := ContextProvider{ContextName: "account", Provider: AbstractContextProvider{TypeName: "Account", ConcreteTypeNames: []string{"Member", "Team"}}}
		concrete := ContextProvider{ContextName: "account", Provider: ConcreteContextProvider{TypeName: "Member"}}

		for _, providers := range [][]ContextProvider{{abstract, concrete}, {concrete, abstract}} {
			metadata := &DataSourceMetadata{
				FederationMetaData: FederationMetaData{ContextProviders: providers},
			}
			require.NoError(t, metadata.Init())

			got, ok := metadata.ContextProviderForType("Member", "account")
			require.True(t, ok)
			assert.Equal(t, concrete, got)

			got, ok = metadata.ContextProviderForType("Team", "account")
			require.True(t, ok)
			assert.Equal(t, abstract, got)
		}
	})

	t.Run("a type can set several contexts through different providers", func(t *testing.T) {
		t.Parallel()

		concrete := ContextProvider{ContextName: "member", Provider: ConcreteContextProvider{TypeName: "Member"}}
		abstract := ContextProvider{ContextName: "account", Provider: AbstractContextProvider{TypeName: "Account", ConcreteTypeNames: []string{"Member", "Team"}}}
		metadata := &DataSourceMetadata{
			FederationMetaData: FederationMetaData{ContextProviders: []ContextProvider{concrete, abstract}},
		}
		require.NoError(t, metadata.Init())

		got, ok := metadata.ContextProviderForType("Member", "member")
		require.True(t, ok)
		assert.Equal(t, concrete, got)

		got, ok = metadata.ContextProviderForType("Member", "account")
		require.True(t, ok)
		assert.Equal(t, abstract, got)
	})

	t.Run("an unsupported provider type is rejected", func(t *testing.T) {
		t.Parallel()

		for _, provider := range []ContextProviderType{
			&ConcreteContextProvider{TypeName: "Member"},
			&AbstractContextProvider{TypeName: "Account", ConcreteTypeNames: []string{"Member"}},
			nil,
		} {
			metadata := &DataSourceMetadata{
				FederationMetaData: FederationMetaData{
					ContextProviders: []ContextProvider{{ContextName: "account", Provider: provider}},
				},
			}
			require.ErrorContains(t, metadata.Init(), `context provider "account": unsupported provider type`)
		}
	})

	t.Run("a data source without context configuration has no context lookups", func(t *testing.T) {
		t.Parallel()

		metadata := &DataSourceMetadata{
			RootNodes: []TypeField{{TypeName: "Query", FieldNames: []string{"wallet"}}},
		}
		require.NoError(t, metadata.Init())

		assert.Nil(t, metadata.contextArgumentsIndex)
		assert.Nil(t, metadata.contextProvidersIndex)
		assert.Nil(t, metadata.ContextArgumentsForField("Query", "wallet"))
		_, ok := metadata.ContextProviderForType("Query", "account")
		assert.False(t, ok)
	})
}
