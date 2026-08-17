FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -buildvcs=false -o /out/chat-service ./cmd/server

FROM alpine:3.20
RUN apk add --no-cache ca-certificates
WORKDIR /app
COPY --from=build /out/chat-service /usr/local/bin/chat-service
COPY docs.html openapi.yaml ./
EXPOSE 8090
ENTRYPOINT ["/usr/local/bin/chat-service"]
