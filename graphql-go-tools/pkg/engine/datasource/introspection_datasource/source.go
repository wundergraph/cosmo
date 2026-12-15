package introspection_datasource

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/introspection"
)

var (
	null = []byte("null")
)

type Source struct {
	introspectionData *introspection.Data
}

// CanBorrowFetchInput applies only to the unwrapped source. Load decodes
// the request synchronously and marshals each response into a new slice.
func (s *Source) CanBorrowFetchInput(source resolve.DataSource) bool {
	return source == s
}

func (s *Source) Load(ctx context.Context, headers http.Header, input []byte) (data []byte, err error) {
	var req introspectionInput
	if err := json.Unmarshal(input, &req); err != nil {
		return nil, err
	}

	if req.RequestType == TypeRequestType {
		return json.Marshal(s.typeInfo(req.TypeName))
	}

	return json.Marshal(s.introspectionData.Schema)
}

func (s *Source) LoadWithFiles(ctx context.Context, headers http.Header, input []byte, files []*httpclient.FileUpload) (data []byte, err error) {
	return nil, errors.New("introspection data source does not support file uploads")
}

func (s *Source) typeInfo(typeName *string) *introspection.FullType {
	if typeName == nil {
		return nil
	}

	return s.introspectionData.Schema.TypeByName(*typeName)
}

func (s *Source) writeNull(w io.Writer) error {
	_, err := w.Write(null)
	return err
}

func (s *Source) singleType(w io.Writer, typeName *string) error {
	typeInfo := s.typeInfo(typeName)
	if typeInfo == nil {
		return s.writeNull(w)
	}

	return json.NewEncoder(w).Encode(typeInfo)
}
