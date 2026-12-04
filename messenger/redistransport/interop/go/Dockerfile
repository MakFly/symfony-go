# Build context: the root of the repository.
FROM golang:1.27 AS build
WORKDIR /src
COPY . .
WORKDIR /src/messenger/redistransport/interop/go
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/app ./app

FROM scratch
COPY --from=build /out/app /bin/
WORKDIR /srv
ENV APP_ENV=prod APP_DEBUG=0 APP_PROJECT_DIR=/srv
ENTRYPOINT ["/bin/app"]
