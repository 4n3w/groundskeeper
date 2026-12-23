# A host's root with updates pending, at /host, and the agent: run it read-only with only CAP_SYS_CHROOT, as the
# DaemonSet does (test/rehearsal/run.sh). HOST is an image with an older package set: debian:trixie-20260610, fedora:44.
ARG HOST=debian:trixie-20260610
FROM groundskeeper:test AS agent
FROM ${HOST} AS host
RUN if command -v apt-get >/dev/null; then apt-get update -qq; else dnf5 -q makecache; fi
FROM gcr.io/distroless/static-debian13
COPY --from=host / /host/
COPY --from=agent /groundskeeper /groundskeeper
ENTRYPOINT ["/groundskeeper"]
