FROM golang:1.26 as builder

ARG TARGETOS
ARG TARGETARCH
ARG COMMIT
ARG DATE

ARG VERSION=dev
ENV VERSION=$VERSION

ENV COMMIT=$COMMIT

ENV DATE=$DATE

WORKDIR /app/router

# Copy only the files required for go mod download
COPY router/go.* ./
COPY graphql-go-tools/go.* ../graphql-go-tools/
COPY astjson/go.* ../astjson/
COPY go-arena/go.* ../go-arena/

# Download dependencies
RUN go mod download

# Copy the rest of the files
COPY graphql-go-tools ../graphql-go-tools
COPY astjson ../astjson
COPY go-arena ../go-arena
COPY router .

# Run tests
RUN go test -v ./...

# Build router
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags "-extldflags=-static \
    -X 'github.com/wundergraph/cosmo/router/core.Version=${VERSION}' \
    -X 'github.com/wundergraph/cosmo/router/core.Commit=${COMMIT}' \
    -X 'github.com/wundergraph/cosmo/router/core.Date=${DATE}'" \
    -a -o router cmd/custom/main.go

FROM gcr.io/distroless/static:latest

COPY --from=builder /app/router/router /router

ENTRYPOINT ["/router"]

EXPOSE 3002
