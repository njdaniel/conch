# The Ubuntu 24.04 index also pinned by scripts/desktop-deb-lifecycle.sh.
FROM ubuntu:24.04@sha256:fe81560990fae86dc4743202b2cb4d3df98d0bcf949173cecef15ce1127ef852 AS build
LABEL org.opencontainers.image.source="https://github.com/njdaniel/conch"
ENV CONCH_CACHE=/opt/conch/tools
ENV PATH="/opt/conch/rust/bin:${PATH}"
# Mount the allowlisted inputs for the install. They never enter a layer.
RUN --mount=type=bind,target=/inputs bash /inputs/ci/image/install.sh build

FROM build AS test
ENV PLAYWRIGHT_BROWSERS_PATH=/opt/conch/browsers
RUN --mount=type=bind,target=/inputs bash /inputs/ci/image/install.sh test
