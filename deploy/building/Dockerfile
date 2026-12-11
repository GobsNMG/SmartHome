# A building's alarm hub (docs/BUILDING.md): the SmartHome program alone, in
# an image with nothing else in it. No shell, no package manager, no libc:
# there is nothing to log in to and nothing to patch but the program.
#
# The program comes in built (./build.sh, a static Linux/amd64 binary), so
# the image builds without the internet: "scratch" is Docker's empty image.
FROM scratch

# The program: owned by root, so the hub cannot change itself.
COPY smarthome-amd64 /smarthome
# /data, owned by the hub's user: the one place it may write (its key, the
# apartments' public keys, the screen's sessions, the alarm log).
COPY --chown=10001:10001 rootfs/ /

# Not root, not even inside the container.
USER 10001:10001
# 8090: the building's screen (Docker publishes it on 127.0.0.1 only).
# 8091: the apartments, over the encrypted channel only.
EXPOSE 8090 8091
ENTRYPOINT ["/smarthome", "-mode=building", "-data=/data"]
