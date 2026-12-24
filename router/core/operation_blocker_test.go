package core

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOnlyEnabledBlockingRulesRequireAnOperationCheck(t *testing.T) {
	for _, tc := range []struct {
		name    string
		opts    OperationBlockerOptions
		enabled bool
	}{
		{"no rules", OperationBlockerOptions{}, false},
		{"safelisting and logging only", OperationBlockerOptions{SafelistEnabled: true, LogUnknownOperationsEnabled: true}, false},
		{"disabled conditions", OperationBlockerOptions{
			BlockMutations:     BlockMutationOptions{Condition: "true"},
			BlockSubscriptions: BlockSubscriptionOptions{Condition: "true"},
			BlockNonPersisted:  BlockNonPersistedOptions{Condition: "true"},
			BlockPersisted:     BlockPersistedOptions{Condition: "true"},
		}, false},
		{"mutations", OperationBlockerOptions{BlockMutations: BlockMutationOptions{Enabled: true}}, true},
		{"subscriptions", OperationBlockerOptions{BlockSubscriptions: BlockSubscriptionOptions{Enabled: true}}, true},
		{"non-persisted operations", OperationBlockerOptions{BlockNonPersisted: BlockNonPersistedOptions{Enabled: true}}, true},
		{"persisted operations", OperationBlockerOptions{BlockPersisted: BlockPersistedOptions{Enabled: true}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			blocker, err := NewOperationBlocker(&tc.opts)
			require.NoError(t, err)
			require.Equal(t, tc.enabled, blocker.hasBlockingRules)
			if !tc.enabled {
				// A disabled blocker must return without inspecting the operation.
				require.NoError(t, blocker.OperationIsBlocked(nil, nil, nil))
			}
		})
	}
}
