# Cosmo Connect preview: nullability, input field masks and custom scalars

This guide shows how to use a preview build of `wgc` and the Cosmo Router with a gRPC subgraph. The preview covers three things:

| Capability | What it gives you |
| --- | --- |
| **Nullable scalars** | A nullable GraphQL scalar becomes a proto3 `optional` field, so your service can tell `null` from `0` or `""`. |
| **Input field masks** | The router lists the input fields the client supplied, so your service can tell "leave unchanged" (omitted) from "clear" (explicit `null`). |
| **Custom scalar mappings** | You choose the Protobuf type for each GraphQL custom scalar, such as `DateTime` to `google.protobuf.Timestamp` or `Decimal` to `google.type.Decimal`. |

Sections 1 to 5 build a small working example. [Section 6](#6-apply-it-to-your-own-service) covers what to check when you apply it to your own service.

> **This is a preview.** Use it for evaluation, not production.

## Before you start

You need Docker, `protoc`, Go 1.26 or later, `curl` and a GitHub account. The example service is written in Go, but any language with gRPC support works.

## 1. Get the preview builds

### wgc

1. Sign in to GitHub and open the [preview build](https://github.com/wundergraph/cosmo/actions/runs/51086596198).
2. Under **Artifacts**, download the file for your platform: `wgc-darwin-arm64`, `wgc-darwin-x64`, `wgc-linux-x64`, `wgc-linux-arm64` or `wgc-windows-x64.exe`. The artifacts are available until 22 March 2027.
3. Unzip it and make it executable. For example, on a Mac with Apple silicon:

```bash
unzip wgc-darwin-arm64.zip
chmod +x wgc-darwin-arm64
```

macOS blocks the binary when it was downloaded with a browser, because the preview is not notarized. Remove the quarantine flag from this one file:

```bash
xattr -d com.apple.quarantine wgc-darwin-arm64
```

Create a working directory and put the binary in it under the name `wgc-preview`. This keeps it apart from any `wgc` you already have, which matters because the preview reports the same version number as a regular release.

```bash
mkdir cosmo-preview
mv wgc-darwin-arm64 cosmo-preview/wgc-preview
cd cosmo-preview
```

Run all the remaining commands from `cosmo-preview`. To confirm that you have the right build, check that this prints the `--input-field-mask` option:

```bash
./wgc-preview grpc-service generate --help | grep input-field-mask
```

### Router

```bash
docker pull ghcr.io/wundergraph/cosmo/router:sha-ab702f0a089f17b23f3ff0acae8322a0121c65ed
```

The image is available for `linux/amd64` and `linux/arm64`.

## 2. Generate the Protobuf definition

Save this as `schema.graphql`:

```graphql
scalar DateTime
scalar Decimal

type Product {
  id: ID!
  name: String!
  description: String
  stock: Int
  price: Decimal
  availableFrom: DateTime
}

input UpdateProductInput {
  name: String
  description: String
  stock: Int
  price: Decimal
  availableFrom: DateTime
}

type Query {
  product(id: ID!): Product
}

type Mutation {
  updateProduct(id: ID!, input: UpdateProductInput!): Product!
}
```

Save this as `scalars.json`. Each key is a scalar name exactly as it appears in your schema, and each value is a Protobuf type:

```json
{
  "DateTime": "google.protobuf.Timestamp",
  "Decimal": "google.type.Decimal"
}
```

Generate the service definition:

```bash
./wgc-preview grpc-service generate ProductService \
  --input schema.graphql \
  --output generated \
  --go-package "example.com/products/gen;productv1" \
  --custom-scalar-mapping-file scalars.json \
  --input-field-mask
```

This writes `service.proto`, `mapping.json` and `service.proto.lock.json` to `generated`. In `service.proto`, the input now looks like this:

```protobuf
message UpdateProductInput {
  optional string name = 1;
  optional string description = 2;
  optional int32 stock = 3;
  google.type.Decimal price = 4;
  google.protobuf.Timestamp available_from = 5;
  google.protobuf.FieldMask input_field_mask = 6;
}
```

Nullable `String` and `Int` fields are `optional`. The mapped scalars are Protobuf messages, which can already be unset, so they need no `optional`.

`--input-field-mask` adds the `input_field_mask` field. `optional` alone cannot tell an omitted input field from an explicit `null`, because both arrive unset. The mask lists the fields the client supplied, including those set to `null`. The router fills it in automatically. You don't need to change the GraphQL schema or the router configuration.

Keep `service.proto.lock.json` in version control. `wgc` uses it to keep field numbers stable when you change the schema and generate again.

## 3. Implement the service

`google/type/decimal.proto` does not ship with `protoc`, so download it. Then install the Go plugins into a local directory and generate the code:

```bash
mkdir -p third_party/google/type gen bin
curl -sSfL -o third_party/google/type/decimal.proto \
  https://raw.githubusercontent.com/googleapis/googleapis/master/google/type/decimal.proto

GOBIN="$PWD/bin" go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12
GOBIN="$PWD/bin" go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.2

PATH="$PWD/bin:$PATH" protoc -I generated -I third_party \
  --go_out=gen --go_opt=paths=source_relative \
  --go-grpc_out=gen --go-grpc_opt=paths=source_relative \
  generated/service.proto
```

Save this as `main.go`:

```go
package main

import (
	"context"
	"log"
	"net"
	"slices"
	"sync"
	"time"

	"google.golang.org/genproto/googleapis/type/decimal"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	productv1 "example.com/products/gen"
)

type server struct {
	productv1.UnimplementedProductServiceServer
	mu      sync.Mutex
	product *productv1.Product
}

func (s *server) QueryProduct(_ context.Context, req *productv1.QueryProductRequest) (*productv1.QueryProductResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if req.GetId() != s.product.GetId() {
		return &productv1.QueryProductResponse{}, nil // unset message: GraphQL null
	}
	return &productv1.QueryProductResponse{Product: proto.CloneOf(s.product)}, nil
}

func (s *server) MutationUpdateProduct(_ context.Context, req *productv1.MutationUpdateProductRequest) (*productv1.MutationUpdateProductResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if req.GetId() != s.product.GetId() {
		return nil, status.Error(codes.NotFound, "product not found")
	}

	in := req.GetInput()
	mask := in.GetInputFieldMask()
	log.Printf("supplied fields: %v", mask.GetPaths())

	// supplied reports whether the client sent the field, including as null.
	// Without a mask, only a field that has a value counts as supplied.
	supplied := func(path string, hasValue bool) bool {
		if mask == nil {
			return hasValue
		}
		return slices.Contains(mask.GetPaths(), path)
	}

	if supplied("name", in.Name != nil) {
		if in.Name == nil {
			return nil, status.Error(codes.InvalidArgument, "name cannot be null")
		}
		s.product.Name = in.GetName()
	}
	// For the nullable fields, assigning nil clears the stored value.
	if supplied("description", in.Description != nil) {
		s.product.Description = in.Description
	}
	if supplied("stock", in.Stock != nil) {
		s.product.Stock = in.Stock
	}
	if supplied("price", in.Price != nil) {
		s.product.Price = in.Price
	}
	if supplied("available_from", in.AvailableFrom != nil) {
		s.product.AvailableFrom = in.AvailableFrom
	}
	return &productv1.MutationUpdateProductResponse{UpdateProduct: proto.CloneOf(s.product)}, nil
}

func main() {
	listener, err := net.Listen("tcp", ":4011")
	if err != nil {
		log.Fatal(err)
	}
	s := grpc.NewServer()
	productv1.RegisterProductServiceServer(s, &server{product: &productv1.Product{
		Id:            "1",
		Name:          "Desk lamp",
		Description:   proto.String("Warm light"),
		Stock:         proto.Int32(5),
		Price:         &decimal.Decimal{Value: "19.9900"},
		AvailableFrom: timestamppb.New(time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)),
	}})
	log.Println("listening on :4011")
	log.Fatal(s.Serve(listener))
}
```

Field masks use Protobuf names, so the path is `available_from`, not `availableFrom`. The paths come in no particular order.

Build the service:

```bash
go mod init example.com/products
go mod tidy
go build -o bin/products .
```

Start it and leave it running:

```bash
./bin/products
```

## 4. Compose and run the router

Save this as `graph.yaml`:

```yaml
version: 1
subgraphs:
  - name: products
    routing_url: dns:///host.docker.internal:4011
    grpc:
      schema_file: schema.graphql
      proto_file: generated/service.proto
      mapping_file: generated/mapping.json
```

In a second terminal, in the same directory, compose the router configuration:

```bash
./wgc-preview router compose --input graph.yaml --out config.json
```

Start the router:

```bash
docker run --rm --name cosmo-router-preview \
  --add-host=host.docker.internal:host-gateway \
  -p 3002:3002 \
  -v "$PWD/config.json:/config.json:ro" \
  -e EXECUTION_CONFIG_FILE_PATH=/config.json \
  -e LISTEN_ADDR=0.0.0.0:3002 \
  -e DEV_MODE=true \
  ghcr.io/wundergraph/cosmo/router:sha-ab702f0a089f17b23f3ff0acae8322a0121c65ed
```

`DEV_MODE` is for local testing only. You can also explore the API in the playground at <http://localhost:3002>.

## 5. Try it

Run these in a third terminal, in order. Each one changes the stored product.

### Read the product

The service returns a `Timestamp` and a `Decimal`. GraphQL clients see strings, and the trailing zeros in the price are kept.

```bash
curl -s http://localhost:3002/graphql -H 'Content-Type: application/json' -d '{
  "query": "{ product(id: \"1\") { name description stock price availableFrom } }"
}'
```

```json
{"data":{"product":{"name":"Desk lamp","description":"Warm light","stock":5,"price":"19.9900","availableFrom":"2026-01-02T09:00:00Z"}}}
```

### Omit fields: they stay unchanged

Only `price` and `availableFrom` are sent. The service logs `supplied fields: [available_from price]`. The date is sent with an offset and comes back in UTC.

```bash
curl -s http://localhost:3002/graphql -H 'Content-Type: application/json' -d '{
  "query": "mutation ($input: UpdateProductInput!) { updateProduct(id: \"1\", input: $input) { name description stock price availableFrom } }",
  "variables": { "input": { "price": "12345678901234567890.0100", "availableFrom": "2026-03-01T10:00:00+01:00" } }
}'
```

```json
{"data":{"updateProduct":{"name":"Desk lamp","description":"Warm light","stock":5,"price":"12345678901234567890.0100","availableFrom":"2026-03-01T09:00:00Z"}}}
```

### Send null: the fields are cleared

The service logs `supplied fields: [description price]`. The other fields keep their values.

```bash
curl -s http://localhost:3002/graphql -H 'Content-Type: application/json' -d '{
  "query": "mutation ($input: UpdateProductInput!) { updateProduct(id: \"1\", input: $input) { name description stock price availableFrom } }",
  "variables": { "input": { "description": null, "price": null } }
}'
```

```json
{"data":{"updateProduct":{"name":"Desk lamp","description":null,"stock":5,"price":null,"availableFrom":"2026-03-01T09:00:00Z"}}}
```

### Send zero values: they are not null

```bash
curl -s http://localhost:3002/graphql -H 'Content-Type: application/json' -d '{
  "query": "mutation ($input: UpdateProductInput!) { updateProduct(id: \"1\", input: $input) { name description stock price availableFrom } }",
  "variables": { "input": { "description": "", "stock": 0 } }
}'
```

```json
{"data":{"updateProduct":{"name":"Desk lamp","description":"","stock":0,"price":null,"availableFrom":"2026-03-01T09:00:00Z"}}}
```

When you are done, press `Ctrl+C` in the router and service terminals.

## 6. Apply it to your own service

### Nullability and masks

With `--input-field-mask`, your service can tell these cases apart:

| Client sends | In the mask? | Go value of `Description` | Usual meaning |
| --- | --- | --- | --- |
| `{}` | No | `nil` | Leave unchanged |
| `{ "description": null }` | Yes | `nil` | Clear |
| `{ "description": "" }` | Yes | Pointer to `""` | Set to an empty string |

- **Omitted variables count as omitted.** For `input: { description: $d }`, the mask leaves out `description` when the client does not send `$d`. If `$d` has a default value in the operation, the mask includes it.
- **Each message has its own mask.** `wgc` adds one to every input object and to every query or mutation request that has arguments. A mask lists only the direct fields of its message. Nested input objects and each item in a list carry their own.
- **Field resolver arguments have no mask.** This includes the arguments of `@requires` fields.
- **Handle a missing mask.** A mask that is present but empty means that no fields were supplied. No mask at all means that the caller does not send one. The `supplied` function in the example handles both.
- **Pass the flag every time you generate.** If you generate once without it, the mask is removed and its field number is reserved. The next run with the flag gives the mask a new number, so you must regenerate the service code and deploy it again.
- **`--with-operations` is not supported.** Masks need generation from the GraphQL schema, as in this guide.
- **The name is reserved.** Generation fails if an argument or input field in your schema is already called `inputFieldMask`.

### Custom scalar types

| Protobuf type | GraphQL value |
| --- | --- |
| `string` | String. This is the default for scalars you don't map. |
| `bytes` | String, passed as its UTF-8 bytes. It is not decoded from base64. |
| `bool` | Boolean |
| `int32`, `int64`, `uint32`, `uint64` | Integer, sent as a number and not as a string |
| `float`, `double` | Number |
| `google.type.Decimal` | Decimal string, such as `"19.9900"` |
| `google.protobuf.Timestamp` | RFC 3339 string with a time and an offset, such as `"2026-01-02T09:00:00Z"` |
| `google.protobuf.Duration` | Seconds as a string, such as `"1.500s"` |
| `google.protobuf.Struct` | JSON object |
| `google.protobuf.ListValue` | JSON array |
| `google.protobuf.Value` | Any JSON value |

Your own Protobuf messages are not supported as targets, and generation fails if you use one.

> **Send integers as numbers.** If a scalar is mapped to an integer type and the client sends a string such as `"123"`, or a negative number for an unsigned type, your service receives `0` and the client gets no error. If your clients send large integers as strings, leave that scalar mapped to `string`.

- **Check the spelling of scalar names.** `wgc` does not warn about a name that is not in your schema. That scalar falls back to `string`.
- **Invalid decimals and timestamps are rejected.** The router returns a GraphQL error and does not call your service. Examples are the unquoted number `19.99`, `"1,000.00"` and the date `"2026-01-02"`.
- **An empty decimal string means zero.** Send `null` to clear a value.
- **Mappings are given at generation time only.** The router reads the types from the composed `service.proto`, so there is nothing to configure there.

### If you already run a gRPC subgraph

Changing the Protobuf type of an existing field changes the wire format. Regenerate the service code and deploy the service together with the new router configuration when you:

- map a scalar that was a `string` before.
- move from a `wgc` version that generated wrapper types such as `google.protobuf.StringValue` for nullable scalars. To keep the wrapper types, add `--legacy-wrapper-types` to the `generate` command. Masks and scalar mappings work with either form.

Adding masks on its own is safe. Existing fields keep their numbers as long as you keep the lock file, and Protobuf services ignore fields they don't know.

This guide composes the configuration locally. Please talk to us before you publish a subgraph generated with the preview to a graph that serves real traffic.

## Troubleshooting

| Problem | Fix |
| --- | --- |
| `unknown option '--input-field-mask'` | You are running a different `wgc`. Use `./wgc-preview` from [step 1](#1-get-the-preview-builds). |
| The service receives no mask, or `null` no longer clears a field | Generate again with `--input-field-mask`, then run `protoc` and `wgc-preview router compose`, and restart both the service and the router. |
| `google/type/decimal.proto: File not found` | Pass the directory that contains `google/type/decimal.proto` to `protoc` with `-I`. |
| `Failed to fetch from Subgraph` with a connection error | Check that the service is running on port 4011 and that the router can reach `host.docker.internal`. |
