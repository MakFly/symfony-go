# Build context: the benchmarks directory.
FROM alpine:3 AS seed
RUN apk add --no-cache sqlite
COPY seed.sql /seed.sql
RUN mkdir /data && sqlite3 /data/bench.db < /seed.sql

FROM dunglas/frankenphp:1-php8.5-trixie
RUN install-php-extensions opcache intl zip
COPY --from=composer:2 /usr/bin/composer /usr/bin/composer
ENV COMPOSER_ALLOW_SUPERUSER=1
WORKDIR /app

# A stock Symfony application: the official skeleton plus the packages the
# benchmark routes need, each configured by its Flex recipe.
# (The image ships a placeholder in /app: start from an empty directory.)
RUN find /app -mindepth 1 -delete \
 && composer create-project symfony/skeleton . --no-interaction --no-progress \
 && composer require --no-interaction --no-progress \
      symfony/twig-bundle symfony/orm-pack symfony/validator symfony/serializer-pack

COPY symfony/overlay/ /app/
COPY --from=seed /data /data

ENV APP_ENV=prod \
    APP_DEBUG=0 \
    DATABASE_URL=sqlite:////data/bench.db \
    SERVER_NAME=:80

# The production build of the Symfony documentation: no dev packages,
# authoritative class map, compiled .env, warmed-up cache.
RUN composer install --no-dev --no-interaction --no-progress --classmap-authoritative \
 && composer dump-env prod \
 && php bin/console cache:clear --no-warmup \
 && php bin/console cache:warmup \
 && mv "$PHP_INI_DIR/php.ini-production" "$PHP_INI_DIR/php.ini"
COPY symfony/bench.ini /usr/local/etc/php/conf.d/zz-bench.ini

# Classic mode by default. Worker mode: -e FRANKENPHP_CONFIG="worker ./public/index.php"
EXPOSE 80
