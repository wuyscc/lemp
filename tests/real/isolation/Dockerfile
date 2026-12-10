# The isolation check's host: nginx.org's nginx (the image's package and
# layout) plus Debian's PHP-FPM, and a systemctl stand-in (see systemctl).
ARG NGINX_IMAGE=nginx:stable
FROM ${NGINX_IMAGE}
RUN apt-get update \
 && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends php-fpm php-cli curl procps cron at sqlite3 \
 && v=$(php -r 'echo PHP_MAJOR_VERSION.".".PHP_MINOR_VERSION;') \
 && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends "php$v-opcache" \
 && rm -rf /var/lib/apt/lists/*
COPY systemctl /usr/local/sbin/systemctl
CMD ["sleep", "infinity"]
