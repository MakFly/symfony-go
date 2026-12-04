# Build context: the root of the repository.
FROM golang:1.27 AS build
WORKDIR /src
COPY . .
WORKDIR /src/examples/symfony-interop/go
RUN go mod tidy \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/app ./app \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/provider ./provider

FROM scratch
COPY --from=build /out/app /out/provider /bin/
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
WORKDIR /srv
ENV APP_ENV=prod APP_DEBUG=0 APP_PROJECT_DIR=/srv
ENTRYPOINT ["/bin/app"]
