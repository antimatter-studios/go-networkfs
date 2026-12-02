# The seven small servers in one image, each started with its own entrypoint by
# scripts/servers.sh. Why each server is here: its README.md beside its files.
#
# ONE IMAGE, FEW STEPS. podman forces the disk to save about 30 times for every build
# step, whatever its size (193 times for a six-step build, 77 for the same in one
# layer). Nine images in 81 steps took the whole job on a busy disk: run 46946592343
# spent 101 s on this 4 MB base alone, and was cut off before a test.
FROM alpine:3.20.10
COPY .github/docker /servers
RUN apk add --no-cache samba-server samba-common-tools openssh-server openssh-sftp-server \
        lighttpd=1.4.85-r0 lighttpd-mod_auth=1.4.85-r0 lighttpd-mod_webdav=1.4.85-r0 squid=6.9-r0 \
        php83=8.3.36-r0 php83-ctype=8.3.36-r0 php83-dom=8.3.36-r0 php83-iconv=8.3.36-r0 \
        php83-mbstring=8.3.36-r0 php83-simplexml=8.3.36-r0 php83-xmlreader=8.3.36-r0 php83-xmlwriter=8.3.36-r0 \
 && apk add --no-cache --virtual .build composer=2.8.5-r0 \
 && chmod -R a+rX /servers && chmod 0755 /servers/*/entrypoint.sh \
 && cp /servers/samba/smb.conf /etc/samba/smb.conf && cp /servers/squid/squid.conf /etc/squid/squid.conf \
 && adduser -S -D -H -G www-data www-data \
 && mkdir -p /srv/dav /srv/sabre /var/lib/lighttpd-dav /var/lib/sabredav /opt/sabredav/public \
 && chown lighttpd:lighttpd /srv/dav /var/lib/lighttpd-dav \
 && cp /servers/sabredav/composer.json /servers/sabredav/composer.lock /servers/sabredav/server.php /opt/sabredav/ \
 && cd /opt/sabredav && composer install --no-dev --no-interaction --no-progress --classmap-authoritative \
 && apk del .build && chown www-data:www-data /srv/sabre /var/lib/sabredav
