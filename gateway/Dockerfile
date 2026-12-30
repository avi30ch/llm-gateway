FROM golang:1.22-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/gateway ./cmd/gateway
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/mock-providers ./cmd/mock-providers

FROM alpine:3.20
RUN apk add --no-cache ca-certificates wget
WORKDIR /app
COPY --from=build /out/gateway /usr/local/bin/gateway
COPY --from=build /out/mock-providers /usr/local/bin/mock-providers
EXPOSE 8080 8081
USER nobody
ENTRYPOINT ["/usr/local/bin/gateway"]
