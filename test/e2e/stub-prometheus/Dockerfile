FROM golang:1.22-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY main.go ./
RUN CGO_ENABLED=0 go build -trimpath -o /stub

FROM alpine:3.20
EXPOSE 9090
COPY --from=build /stub /stub
ENTRYPOINT ["/stub"]