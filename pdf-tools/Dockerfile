# pdf-tools: core's internal PDF service (README.md). Build context: this
# directory. Three stages: base (the service), test (base + the tests, what
# CI runs) and the last one, the image that runs.
#
# It runs as a non-root user (10001) that can write only to /tmp; everything
# else in the image is root's. Run it with a read-only root filesystem and a
# tmpfs /tmp (README.md lists the settings).
FROM --platform=linux/amd64 python:3.12.16-slim-trixie@sha256:5b5fe805d367f8f5a359ded6ab2652b7f9a206453ee6ee789c0045ba6ec15016 AS base
ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    PIP_NO_CACHE_DIR=1 \
    PIP_DISABLE_PIP_VERSION_CHECK=1
# Debian's security fixes that came after the base image, from
# snapshot.debian.org's archive of one moment: the same packages on every
# build. Move the date to take newer fixes; a newer base image's digest makes
# the step unnecessary.
# An archived Release file expires about a week after its date, so only that
# check is off; its signature is still verified.
ARG DEBIAN_SNAPSHOT=20261218T000000Z
RUN apt-get update -o Acquire::Check-Valid-Until=false --snapshot "$DEBIAN_SNAPSHOT" \
 && DEBIAN_FRONTEND=noninteractive apt-get upgrade -y --snapshot "$DEBIAN_SNAPSHOT" \
 && rm -rf /var/lib/apt/lists/*
WORKDIR /app
COPY requirements.txt ./
RUN pip install --no-deps --require-hashes -r requirements.txt
COPY pdf_tools ./pdf_tools
RUN python -m compileall -q pdf_tools \
 && useradd --uid 10001 --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin pdftools
# The service runs Python alone. Out go the packages it does not use and whose
# known vulnerabilities Debian 13 has no fix for: apt, mount, su, perl, ncurses'
# tools and SQLite (so Python's sqlite3 and curses modules do not load here).
# Without --force-depends, dpkg stops the build if a package that stays needs
# one of them. The tests run in this same set of packages.
RUN dpkg --purge --force-remove-essential --force-remove-protected \
      apt libapt-pkg7.0 libudev1 \
      util-linux bsdutils login mount libblkid1 liblastlog2-2 libmount1 libsmartcols1 libuuid1 \
      ncurses-base ncurses-bin libncursesw6 perl-base libsqlite3-0

FROM base AS test
COPY requirements-test.txt ./
RUN pip install --no-deps --require-hashes -r requirements-test.txt
COPY tests ./tests
USER 10001:10001
ENV TMPDIR=/tmp
CMD ["python", "-m", "pytest", "-q", "-p", "no:cacheprovider", "tests"]

FROM base
LABEL org.opencontainers.image.source="https://github.com/skylab-kulubu/core-backend" \
      org.opencontainers.image.description="core-backend PDF tools (inspect, strip-text, place, render, font sanitize); internal network only"
RUN pip uninstall -y pip
USER 10001:10001
ENV PORT=8080 TMPDIR=/tmp
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 CMD ["python", "-m", "pdf_tools", "health"]
ENTRYPOINT ["python", "-m", "pdf_tools"]
CMD ["serve"]
