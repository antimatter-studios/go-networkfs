# The seven small servers in one image, each started with its own entrypoint by
# scripts/servers.sh. Why each server is here: its README.md beside its files.
#
# ONE IMAGE, FEW STEPS. podman forces the disk to save about 30 times for every build
# step, whatever its size (193 times for a six-step build, 77 for the same in one
# layer). Nine images in 81 steps took the whole job on a busy disk: run 46946592343
# spent 101 s on this 4 MB base alone, and was cut off before a test.
# Alpine 3.23 carries Samba 4.22, whose server-side reparse-point support is
# what the live SMB symlink confinement integration test needs. Alpine 3.20's
# Samba 4.19 cannot set or report SMB2 reparse-point symlinks.
FROM alpine:3.23.8
COPY .github/docker /servers
RUN apk add --no-cache samba-server samba-common-tools openssh-server openssh-sftp-server \
        lighttpd=1.4.85-r0 lighttpd-mod_auth=1.4.85-r0 lighttpd-mod_webdav=1.4.85-r0 squid=7.6-r0 \
        php83=8.3.36-r0 php83-ctype=8.3.36-r0 php83-dom=8.3.36-r0 php83-iconv=8.3.36-r0 \
        php83-mbstring=8.3.36-r0 php83-simplexml=8.3.36-r0 php83-xmlreader=8.3.36-r0 php83-xmlwriter=8.3.36-r0 \
 && apk add --no-cache --virtual .build composer=2.9.8-r0 \
        php84-ctype=8.4.27-r0 php84-dom=8.4.27-r0 php84-simplexml=8.4.27-r0 \
        php84-xmlreader=8.4.27-r0 php84-xmlwriter=8.4.27-r0 \
 && chmod -R a+rX /servers && chmod 0755 /servers/*/entrypoint.sh \
 && cp /servers/samba/smb.conf /etc/samba/smb.conf && cp /servers/squid/squid.conf /etc/squid/squid.conf \
 && adduser -S -D -H -G www-data www-data \
 && mkdir -p /srv/dav /srv/sabre /var/lib/lighttpd-dav /var/lib/sabredav /opt/sabredav/public \
 && chown lighttpd:lighttpd /srv/dav /var/lib/lighttpd-dav \
 && cp /servers/sabredav/composer.json /servers/sabredav/composer.lock /servers/sabredav/server.php /opt/sabredav/ \
 && cd /opt/sabredav && composer install --no-dev --no-interaction --no-progress --classmap-authoritative \
 && apk del .build && chown www-data:www-data /srv/sabre /var/lib/sabredav
