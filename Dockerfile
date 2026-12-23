# syntax=docker/dockerfile:1
# Multi-stage build for both provistron binaries.

FROM golang:1.22-alpine AS build
WORKDIR /src
COPY go.mod ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /out/mock-advisor ./cmd/mock-advisor && \
    CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /out/controller ./cmd/controller

FROM scratch AS mock-advisor
COPY --from=build /out/mock-advisor /mock-advisor
COPY config/scenarios /config/scenarios
ENTRYPOINT ["/mock-advisor"]

FROM scratch AS controller
COPY --from=build /out/controller /controller
ENTRYPOINT ["/controller"]
