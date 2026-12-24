package resolve

import (
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"
)

func TestFetchInfoEstimateIncludesEntityReuse(t *testing.T) {
	plan := &EntityReusePlan{Selections: []EntitySelection{{
		TypeName: "User",
		Key:      []EntityKeyField{{Name: "org", Children: []EntityKeyField{{Name: "id"}}}},
		Fields:   []EntityField{{ResponseKey: "label", Selection: "name(a:$a)", Variables: []string{"a"}}},
		Produces: []EntityField{{ResponseKey: "name", Selection: "name"}},
	}}}
	want := unsafe.Sizeof(EntityReusePlan{}) + unsafe.Sizeof(EntitySelection{}) + 2*unsafe.Sizeof(EntityKeyField{}) +
		2*unsafe.Sizeof(EntityField{}) + unsafe.Sizeof("") +
		uintptr(len("User")+len("org")+len("id")+len("label")+len("name(a:$a)")+len("name")+len("name"))
	require.Equal(t, int64(want), estimateFetchInfoBytes(&FetchInfo{EntityReuse: plan})-estimateFetchInfoBytes(&FetchInfo{}))
}
