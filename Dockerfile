FROM golang:1.22-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
RUN CGO_ENABLED=0 go build -trimpath -o /kube-viktor ./cmd/kube-viktor

FROM alpine:3.20
RUN apk add --no-cache ca-certificates
COPY --from=build /kube-viktor /usr/local/bin/kube-viktor
ENTRYPOINT ["/usr/local/bin/kube-viktor"]
