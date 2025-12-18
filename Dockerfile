# Build step
FROM golang:1.24-alpine AS build

WORKDIR /build

COPY go.mod go.mod
COPY main.go main.go

RUN go build .
RUN ls -lah /build

# Run step
FROM alpine:3.23

COPY --from=build /build/openai-proxy ./openai-proxy

CMD [ "./openai-proxy" ]
