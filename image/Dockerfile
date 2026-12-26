# docs/image.md, "The toolchain"
ARG UBUNTU_IMAGE

# shirudo's reconcile units, from shirudo's tree at the commit versions.yaml pins, with ExecStart
# naming the runtime image's binary (docs/image.md, "shirudo's reconcile"). Only the commit's
# tree is fetched; each file read is checked against it.
FROM ${UBUNTU_IMAGE} AS shirudo
RUN apt-get update && apt-get install --no-install-recommends -y ca-certificates git && \
    rm -rf /var/lib/apt/lists/*
ARG SHIRUDO_SOURCE
ARG SHIRUDO_COMMIT
WORKDIR /src
RUN git init -q . && git remote add origin "${SHIRUDO_SOURCE}" && \
    git fetch -q --depth 1 --filter=blob:none origin "${SHIRUDO_COMMIT}" && \
    test "$(git rev-parse FETCH_HEAD)" = "${SHIRUDO_COMMIT}" && \
    git checkout -q FETCH_HEAD -- systemd/shirudo-xdp-reconcile.service.in systemd/shirudo-xdp-reconcile.timer \
        systemd/90-shirudo-xdp-reconcile.rules && \
    etc=/out/usr/local/lib/spin-base/rootfs/etc && \
    install -D -m 0644 systemd/shirudo-xdp-reconcile.timer "$etc/systemd/system/shirudo-xdp-reconcile.timer" && \
    install -D -m 0644 systemd/90-shirudo-xdp-reconcile.rules "$etc/udev/rules.d/90-shirudo-xdp-reconcile.rules" && \
    sed 's|@bindir@|/run/shirudo/runtime/usr/bin|g' systemd/shirudo-xdp-reconcile.service.in \
        >"$etc/systemd/system/shirudo-xdp-reconcile.service" && \
    ! grep -rn '@[a-z_]*@' /out

# PID 1's first program, with no C library so that it reads nothing but itself before systemd, and
# the files it reads ahead (docs/image.md, "PID 1's first program").
FROM ${UBUNTU_IMAGE} AS init
RUN apt-get update && apt-get install --no-install-recommends -y gcc && rm -rf /var/lib/apt/lists/*
COPY image/init/spin-machine-init.c image/init/boot-reads /src/
RUN rootfs=/out/usr/local/lib/spin-base/rootfs && \
    install -d "$rootfs/usr/libexec" "$rootfs/usr/lib/spin-machine" && \
    gcc -Os -static -nostdlib -fno-stack-protector -fno-builtin -fno-asynchronous-unwind-tables \
        -Wl,--build-id=none -s -o "$rootfs/usr/libexec/spin-machine-init" /src/spin-machine-init.c && \
    install -m 0644 /src/boot-reads "$rootfs/usr/lib/spin-machine/boot-reads"

FROM ${UBUNTU_IMAGE}

ENV DEBIAN_FRONTEND=noninteractive

RUN rm -f /etc/apt/apt.conf.d/docker-clean && \
    echo 'Binary::apt::APT::Keep-Downloaded-Packages "true";' > /etc/apt/apt.conf.d/keep-cache

RUN --mount=type=cache,sharing=locked,id=image-aptlib,target=/var/lib/apt \
    --mount=type=cache,sharing=locked,id=image-aptcache,target=/var/cache/apt \
    apt-get update && apt-get install --no-install-recommends -y \
        ubuntu-keyring \
        curl \
        apt \
        apt-utils \
        dpkg \
        ca-certificates \
        qemu-utils \
        python3 \
        xz-utils \
        zstd && \
    apt-get clean && rm -rf /var/lib/apt/lists/*

ARG MKOSI_VERSION
ARG MKOSI_SHA256
RUN --mount=type=cache,sharing=locked,id=image-mkosi-src,target=/var/cache/mkosi-src \
    tarball="/var/cache/mkosi-src/mkosi-${MKOSI_VERSION}.tar.gz" && \
    if [ ! -f "$tarball" ]; then \
        curl -fsSL --retry 5 --retry-all-errors -o "$tarball" "https://github.com/systemd/mkosi/archive/refs/tags/v${MKOSI_VERSION}.tar.gz"; \
    fi && \
    echo "${MKOSI_SHA256}  $tarball" | sha256sum -c - && \
    mkdir -p /opt/mkosi && \
    tar -xf "$tarball" -C /opt/mkosi --strip-components=1 && \
    ln -s /opt/mkosi/bin/mkosi /usr/local/bin/mkosi && \
    test "$(mkosi --version)" = "mkosi ${MKOSI_VERSION}"

ARG TASK_VERSION
ARG TASK_SHA256_LINUX_AMD64
ARG GIT_LFS_VERSION
ARG GIT_LFS_SHA256
ARG GH_VERSION
ARG GH_SHA256
ARG UV_VERSION
ARG UV_SHA256
ARG MISE_VERSION
ARG MISE_SHA256
ARG GO_VERSION
ARG GO_SHA256
ARG NODE_VERSION
ARG NODE_SHA256
ARG PNPM_VERSION
ARG PNPM_SHA256
ARG BUILDKIT_VERSION
ARG BUILDKIT_SHA256
ARG DOCKER_CE_VERSION
ARG DOCKER_CE_SHA256
ARG DOCKER_CE_CLI_VERSION
ARG DOCKER_CE_CLI_SHA256
ARG DOCKER_CE_ROOTLESS_EXTRAS_VERSION
ARG DOCKER_CE_ROOTLESS_EXTRAS_SHA256
ARG CONTAINERD_IO_VERSION
ARG CONTAINERD_IO_SHA256
ARG DOCKER_BUILDX_PLUGIN_VERSION
ARG DOCKER_BUILDX_PLUGIN_SHA256
ARG DOCKER_COMPOSE_PLUGIN_VERSION
ARG DOCKER_COMPOSE_PLUGIN_SHA256
ARG DESKTOP_DEBS
ENV TASK_VERSION=${TASK_VERSION} TASK_SHA256=${TASK_SHA256_LINUX_AMD64} \
    GIT_LFS_VERSION=${GIT_LFS_VERSION} GIT_LFS_SHA256=${GIT_LFS_SHA256} \
    GH_VERSION=${GH_VERSION} GH_SHA256=${GH_SHA256} \
    UV_VERSION=${UV_VERSION} UV_SHA256=${UV_SHA256} \
    MISE_VERSION=${MISE_VERSION} MISE_SHA256=${MISE_SHA256} \
    GO_VERSION=${GO_VERSION} GO_SHA256=${GO_SHA256} \
    NODE_VERSION=${NODE_VERSION} NODE_SHA256=${NODE_SHA256} \
    PNPM_VERSION=${PNPM_VERSION} PNPM_SHA256=${PNPM_SHA256} \
    BUILDKIT_VERSION=${BUILDKIT_VERSION} BUILDKIT_SHA256=${BUILDKIT_SHA256} \
    DOCKER_CE_VERSION=${DOCKER_CE_VERSION} DOCKER_CE_SHA256=${DOCKER_CE_SHA256} \
    DOCKER_CE_CLI_VERSION=${DOCKER_CE_CLI_VERSION} DOCKER_CE_CLI_SHA256=${DOCKER_CE_CLI_SHA256} \
    DOCKER_CE_ROOTLESS_EXTRAS_VERSION=${DOCKER_CE_ROOTLESS_EXTRAS_VERSION} DOCKER_CE_ROOTLESS_EXTRAS_SHA256=${DOCKER_CE_ROOTLESS_EXTRAS_SHA256} \
    CONTAINERD_IO_VERSION=${CONTAINERD_IO_VERSION} CONTAINERD_IO_SHA256=${CONTAINERD_IO_SHA256} \
    DOCKER_BUILDX_PLUGIN_VERSION=${DOCKER_BUILDX_PLUGIN_VERSION} DOCKER_BUILDX_PLUGIN_SHA256=${DOCKER_BUILDX_PLUGIN_SHA256} \
    DOCKER_COMPOSE_PLUGIN_VERSION=${DOCKER_COMPOSE_PLUGIN_VERSION} DOCKER_COMPOSE_PLUGIN_SHA256=${DOCKER_COMPOSE_PLUGIN_SHA256} \
    DESKTOP_DEBS=${DESKTOP_DEBS}

COPY image/mkosi.conf image/mkosi.postinst.chroot /work/
COPY image/mkosi.extra /work/mkosi.extra
COPY --from=shirudo /out /work/mkosi.extra
COPY --from=init /out /work/mkosi.extra
COPY image/deviations.py image/deviations.txt image/spin-owner.conf /usr/local/share/spin-image/
COPY image/build.sh /usr/local/bin/build-base-image
RUN chmod +x /usr/local/bin/build-base-image /work/mkosi.postinst.chroot \
             /work/mkosi.extra/usr/local/lib/spin-base/*.sh

WORKDIR /work
ENTRYPOINT ["/usr/local/bin/build-base-image"]
