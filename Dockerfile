FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /protovibe ./cmd/protovibe

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /protovibe /protovibe
EXPOSE 8080
ENTRYPOINT ["/protovibe"]
