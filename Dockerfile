# syntax=docker/dockerfile:1
FROM golang:1.27 AS build
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.Version=${VERSION}" -o /out/localaws ./cmd/localaws

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/localaws /usr/local/bin/localaws
EXPOSE 4566
# The kind runtime's pod replaces CMD with its own serve flags.
ENTRYPOINT ["/usr/local/bin/localaws"]
CMD ["serve", "-listen", ":4566"]
