# Cosmo Connect preview: nullability, input field masks and custom scalars

This guide shows how to use a preview build of `wgc` and the Cosmo Router with a gRPC subgraph. The preview covers three things:

| Capability | What it gives you |
| --- | --- |
| **Nullable scalars** | A nullable GraphQL scalar becomes a proto3 `optional` field, so your service can tell `null` from `0` or `""`. |
| **Input field masks** | The router lists the input fields the client supplied, so your service can tell "leave unchanged" (omitted) from "clear" (explicit `null`). |
| **Custom scalar mappings** | You choose the Protobuf type for each GraphQL custom scalar, such as `DateTime` to `google.protobuf.Timestamp` or `Decimal` to `google.type.Decimal`. |

Sections 1 to 6 build a small working example. [Section 7](#7-apply-it-to-your-own-service) covers what to check when you apply it to your own service.

> **This is a preview.** Use it for evaluation, not production. In this build `wgc` does not generate input field masks yet, so [step 3](#3-add-the-input-field-masks) adds them with a short script. The router already supports them.

## Before you start

You need Docker, `protoc`, Go 1.26 or later, `curl` and a GitHub account. The example service is written in Go, but any language with gRPC support works.

## 1. Get the preview builds

### wgc

1. Sign in to GitHub and open the [preview build](https://github.com/wundergraph/cosmo/actions/runs/50870739179).
2. Under **Artifacts**, download the file for your platform: `wgc-darwin-arm64`, `wgc-darwin-x64`, `wgc-linux-x64`, `wgc-linux-arm64` or `wgc-windows-x64.exe`. The artifacts are available until 21 March 2027.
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

Run all the remaining commands from `cosmo-preview`. To confirm that you have the right build, check that this prints the two `--custom-scalar-mapping` options:

```bash
./wgc-preview grpc-service generate --help | grep custom-scalar-mapping
```

### Router

```bash
docker pull --platform linux/amd64 ghcr.io/wundergraph/cosmo/router-qp:sha-b4241c7d83b001b0759118e0f3a9201011848166
```

The image is built for `linux/amd64` only. On an ARM machine, such as a Mac with Apple silicon, Docker runs it under emulation. Keep the `--platform` flag there.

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
  --custom-scalar-mapping-file scalars.json
```

This writes `service.proto`, `mapping.json` and `service.proto.lock.json` to `generated`. In `service.proto`, the input now looks like this:

```protobuf
message UpdateProductInput {
  optional string name = 1;
  optional string description = 2;
  optional int32 stock = 3;
  google.type.Decimal price = 4;
  google.protobuf.Timestamp available_from = 5;
}
```

Nullable `String` and `Int` fields are `optional`. The mapped scalars are Protobuf messages, which can already be unset, so they need no `optional`.

## 3. Add the input field masks

`optional` alone cannot tell an omitted input field from an explicit `null`: both arrive unset. To tell them apart, add this field to the input message:

```protobuf
google.protobuf.FieldMask input_field_mask = 1000;
```

The router recognizes the field by its exact name and type and fills it in. You don't need to change `mapping.json`, the GraphQL schema or the router configuration.

`wgc` rewrites `service.proto` every time it generates, so script this step. Save this as `add-input-field-masks.sh`:

```sh
#!/bin/sh
# Usage: add-input-field-masks.sh <service.proto> <InputMessage>...
set -eu
proto=$1
shift

if grep -q 'input_field_mask' "$proto"; then
  echo "$proto already contains input_field_mask. Run wgc generate first." >&2
  exit 1
fi

for message in "$@"; do
  if ! grep -q "^message $message {" "$proto"; then
    echo "message $message not found in $proto" >&2
    exit 1
  fi
done

awk -v messages="$*" '
  BEGIN { n = split(messages, list, " "); for (i = 1; i <= n; i++) wanted[list[i]] = 1 }
  { print }
  /^package / { print ""; print "import \"google/protobuf/field_mask.proto\";" }
  /^message / && ($2 in wanted) { print "  google.protobuf.FieldMask input_field_mask = 1000;" }
' "$proto" > "$proto.tmp"
mv "$proto.tmp" "$proto"
```

Run it with the name of every input message that needs a mask:

```bash
sh add-input-field-masks.sh generated/service.proto UpdateProductInput
```

The field number 1000 is a deliberate choice. `wgc` assigns low numbers in sequence, so a high number stays free when you add fields to your schema later.

## 4. Implement the service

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

## 5. Compose and run the router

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
docker run --rm --name cosmo-router-preview --platform linux/amd64 \
  --add-host=host.docker.internal:host-gateway \
  -p 3002:3002 \
  -v "$PWD/config.json:/config.json:ro" \
  -e EXECUTION_CONFIG_FILE_PATH=/config.json \
  -e LISTEN_ADDR=0.0.0.0:3002 \
  -e DEV_MODE=true \
  ghcr.io/wundergraph/cosmo/router-qp:sha-b4241c7d83b001b0759118e0f3a9201011848166
```

`DEV_MODE` is for local testing only. You can also explore the API in the playground at <http://localhost:3002>.

## 6. Try it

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

## 7. Apply it to your own service

### Nullability and masks

With a mask on the input message, your service can tell these cases apart:

| Client sends | In the mask? | Go value of `Description` | Usual meaning |
| --- | --- | --- | --- |
| `{}` | No | `nil` | Leave unchanged |
| `{ "description": null }` | Yes | `nil` | Clear |
| `{ "description": "" }` | Yes | Pointer to `""` | Set to an empty string |

- **Omitted variables count as omitted.** For `input: { description: $d }`, the mask leaves out `description` when the client does not send `$d`. If `$d` has a default value in the operation, the mask includes it.
- **Each message has its own mask.** A mask lists only the direct fields of its message. For nested input objects and lists of input objects, pass every input type to the script, such as `UpdateProductInput PriceInput`. Each list item then carries its own mask.
- **Top-level arguments work too.** To see which arguments were supplied, pass the request message, such as `MutationUpdateProductRequest`.
- **Handle a missing mask.** A mask that is present but empty means that no fields were supplied. No mask at all means that the caller does not send one. The `supplied` function in the example handles both.
- **Run the script after every `generate`.** Without it, the mask disappears from `service.proto` and the router stops sending it. Keep `service.proto.lock.json` in version control so that the other field numbers stay stable.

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

Adding a mask field on its own is safe, because Protobuf services ignore fields they don't know.

This guide composes the configuration locally. Please talk to us before you publish a subgraph generated with the preview to a graph that serves real traffic.

## Troubleshooting

| Problem | Fix |
| --- | --- |
| `unknown option '--input-field-mask'` | This build has no such option. Use the script in [step 3](#3-add-the-input-field-masks). |
| The service receives no mask, or `null` no longer clears a field | Run the script again, then `protoc`, then `wgc-preview router compose`, and restart both the service and the router. |
| `google/type/decimal.proto: File not found` | Pass the directory that contains `google/type/decimal.proto` to `protoc` with `-I`. |
| `Failed to fetch from Subgraph` with a connection error | Check that the service is running on port 4011 and that the router can reach `host.docker.internal`. |
