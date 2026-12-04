# Build context: the root of the repository (the application uses the
# framework from the checkout).
FROM alpine:3 AS seed
RUN apk add --no-cache sqlite
COPY benchmarks/seed.sql /seed.sql
RUN mkdir /data && sqlite3 /data/bench.db < /seed.sql

FROM golang:1.27 AS build
WORKDIR /src
COPY . .
RUN cd benchmarks/goapp && go mod tidy && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/benchapp .

FROM scratch
COPY --from=build /out/benchapp /app/benchapp
COPY --from=seed /data /data
# A placeholder secret: this container only ever serves a local benchmark.
ENV APP_ENV=prod \
    APP_DEBUG=0 \
    APP_SECRET=benchmark-only-0123456789abcdef \
    APP_PROJECT_DIR=/app \
    DATABASE_URL=sqlite:////data/bench.db
EXPOSE 80
ENTRYPOINT ["/app/benchapp", "server:start", "--host=0.0.0.0", "--port=80"]
