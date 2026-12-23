# Cosmo Router

The router is the component that understands the GraphQL Federation protocol.
It is responsible for routing requests to the correct service and for aggregating the responses.
It is in connection with the control plane to register itself and to send metrics.

## Getting Started

- [Profiling](./docs/Profiling.md)
- [Configuration](./docs/Configuration.md)

### Prerequisites

- [Go 1.26](https://golang.org/doc/install)

Use the `.env.example` file to create a `.env` file with the specified environment variables.

```shell
make dev
```

## Code Generation

Code is committed to the repository, but if you want to regenerate the code,
run the command in the root of the repository:

```shell
make generate-go
```

## Develop the Engine

The Engine and its libraries are part of this repository, and the router always builds with them:

- [`graphql-go-tools`](../graphql-go-tools) parses, plans and resolves operations.
- [`astjson`](../astjson) parses, merges and prints JSON.
- [`go-arena`](../go-arena) allocates the memory of a request.

The `replace` directives in [`go.mod`](go.mod) point to these directories, so one pull request can change all of them.

## Build your own Router

See [Router Customizability](https://cosmo-docs.wundergraph.com/router/custom-modules) how to build your own router.

# Architecture

The router is an HTTP server that accepts GraphQL requests and forwards them to the correct service.
The core aka [`the Engine`](../graphql-go-tools) implements the GraphQL Federation protocol and is responsible for parsing the request, resolving the query and aggregating the responses.
We use [Connect](https://connect.build/) to communicate with the controlplane. Connect is framework build on top of [gRPC](https://grpc.io/) and simplify code-generation and reuse between `Studio` -> `Controlplane` <- `Router`.
