FROM golang:1.22-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/mock-llm .

FROM alpine:3.20
RUN apk add --no-cache ca-certificates wget
COPY --from=build /out/mock-llm /usr/local/bin/mock-llm
EXPOSE 8081
USER nobody
ENTRYPOINT ["/usr/local/bin/mock-llm"]
