# Build context: this directory.
FROM dunglas/frankenphp:1-php8.5-trixie
RUN install-php-extensions redis intl zip opcache
COPY --from=composer:2 /usr/bin/composer /usr/bin/composer
ENV COMPOSER_ALLOW_SUPERUSER=1
WORKDIR /app

# The Symfony version to install, as a Composer constraint ("7.4.*"). Empty:
# the latest stable one. The skeleton of a version pins every symfony/*
# package to it.
ARG SYMFONY_VERSION=""

# A stock Symfony application: the official skeleton, Messenger with its
# Redis transport, and the Serializer.
RUN find /app -mindepth 1 -delete \
 && composer create-project "symfony/skeleton${SYMFONY_VERSION:+:$SYMFONY_VERSION}" . --no-interaction --no-progress \
 && composer require --no-interaction --no-progress \
      symfony/messenger symfony/redis-messenger symfony/serializer-pack

COPY overlay/ /app/
ENV APP_ENV=prod APP_DEBUG=0
RUN composer dump-autoload --classmap-authoritative --no-dev \
 && REDIS_DSN=redis://redis:6379 CONSUMER=build php bin/console cache:clear
ENTRYPOINT ["php", "bin/console"]
