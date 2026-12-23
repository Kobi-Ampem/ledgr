# Build a static binary, then copy it into an image with nothing else in it.
FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ledgr ./cmd/ledgr

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/ledgr /ledgr
EXPOSE 8080
ENTRYPOINT ["/ledgr"]
CMD ["serve", "-addr", "0.0.0.0:8080"]
