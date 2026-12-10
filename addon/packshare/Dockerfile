ARG BUILD_FROM
FROM ${BUILD_FROM}

# Static binaries are cross-compiled by `make addon-bundle` into bin/.
ARG BUILD_ARCH
COPY bin/packshare-server-${BUILD_ARCH} /usr/bin/packshare-server
CMD ["/usr/bin/packshare-server"]
