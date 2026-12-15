# docs/image.md, "The rebuilt packages"
ARG UBUNTU_IMAGE
FROM ${UBUNTU_IMAGE} AS build

ARG SYSTEMD_SOURCE_VERSION
ARG SYSTEMD_SOURCE_SHA256
ENV DEBIAN_FRONTEND=noninteractive \
    DEB_BUILD_PROFILES="stage1 nocheck noinsttest nodoc" \
    DEB_BUILD_OPTIONS="nocheck nodoc noautodbgsym"

SHELL ["/bin/bash", "-o", "pipefail", "-c"]

RUN printf '%s\n' 'Types: deb-src' 'URIs: http://archive.ubuntu.com/ubuntu' 'Suites: tenacious' 'Components: main' \
        'Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg' > /etc/apt/sources.list.d/tenacious-src.sources && \
    apt-get update && \
    apt-get install -y --no-install-recommends dpkg-dev devscripts acl

WORKDIR /build
RUN apt-get source --download-only "systemd=${SYSTEMD_SOURCE_VERSION}" && \
    echo "${SYSTEMD_SOURCE_SHA256}  systemd_${SYSTEMD_SOURCE_VERSION}.dsc" | sha256sum -c - && \
    dpkg-source -x "systemd_${SYSTEMD_SOURCE_VERSION}.dsc" src && test -f src/debian/rules && \
    apt-get build-dep -y --build-profiles="${DEB_BUILD_PROFILES// /,}" "systemd=${SYSTEMD_SOURCE_VERSION}" && \
    apt-get install -y --no-install-recommends libpcre2-dev libtss2-dev libssl-dev python3-pyelftools

COPY image/systemd/meson-took.py image/systemd/tpm2.mk /build/
COPY image/systemd/*.patch /build/patches/
WORKDIR /build/src
RUN shopt -s nullglob && for p in /build/patches/*.patch; do patch -p1 --fuzz=0 < "$p"; done && \
    grep -q 'unit_file_expand_dropin_names' src/shared/dropin.c
ARG SYSTEMD_EXPERIMENT=""
COPY image/systemd/experiments/ /build/experiments/
RUN if [ -n "${SYSTEMD_EXPERIMENT}" ]; then \
        patch -p1 --fuzz=0 < "/build/experiments/${SYSTEMD_EXPERIMENT}.patch"; \
    fi
RUN extra="-Dpcre2=enabled -Dzlib=disabled -Dlink-executor-shared=false -Dlink-udev-shared=false -Dlink-systemctl-shared=false -Dlink-journalctl-shared=false" && \
    grep -q -- '-Dselinux=enabled' debian/rules && \
    sed -i 's/-Dselinux=enabled/-Dselinux=disabled/' debian/rules && \
    grep -q '^Build-Profiles: <!stage1>$' <(sed -n '/^Package: systemd-tpm$/,/^$/p' debian/control) && \
    sed -i '/^Package: systemd-tpm$/,/^$/{/^Build-Profiles: <!stage1>$/d}' debian/control && \
    sed -i -E '/(sysinit|sockets)\.target\.wants\//d' debian/systemd-tpm.install && \
    echo 'include /build/tpm2.mk' >> debian/rules && \
    DEBFULLNAME="spin-machine" DEBEMAIL="noreply@spin-stack.invalid" \
        dch --newversion "${SYSTEMD_SOURCE_VERSION}+spin1" --distribution resolute \
            "Rebuilt by spin-machine: the stage1 profile, SELinux off, ${extra}, TPM2 from a second build, patches: $(shopt -s nullglob; cd /build && echo patches/*.patch)." && \
    prev="$(dpkg-parsechangelog --offset 1 --count 1 -SDate)" && \
    sed -i "1,/^ -- /s/^\( -- .*>  \).*/\1${prev}/" debian/changelog && \
    test "$(dpkg-parsechangelog -SDate)" = "${prev}" && \
    CONFFLAGS_UPSTREAM="${extra}" dpkg-buildpackage -b -uc -us -j"$(nproc)" && \
    meson introspect --buildoptions obj-* | python3 /build/meson-took.py ${extra} -Dtpm2=disabled -Dopenssl=disabled && \
    meson introspect --buildoptions tpm2-build | python3 /build/meson-took.py ${extra} -Dtpm2=enabled -Dopenssl=enabled -Dbootloader=enabled -Dshared-lib-tag=tpm2 -Dstandalone-binaries=systemd-pcrextend

COPY image/systemd/tests-passed.py /build/tests-passed.py
RUN tests="test-engine test-load-fragment" && \
    meson configure obj-* -Dtests=true && \
    ninja -C obj-* $tests && \
    meson test -C obj-* --no-rebuild --print-errorlogs $tests && \
    python3 /build/tests-passed.py obj-*/meson-logs/testlog.json $tests

RUN mkdir -p /debs && cp /build/*.deb /debs/ && \
    for p in systemd systemd-tpm systemd-sysv udev libsystemd0 libsystemd-shared libudev1 libpam-systemd; do \
        ls /debs/${p}_*+spin1_*.deb > /dev/null || { echo "ERROR: no ${p} built"; exit 1; }; \
    done && \
    dpkg-deb -x /debs/libsystemd-shared_*.deb /tmp/shared && \
    so=$(find /tmp/shared -name 'libsystemd-shared-[0-9]*.so') && test -n "$so" && \
    ! ldd "$so" | grep -E 'libselinux|libapparmor|libaudit|libcrypto' && \
    dpkg-deb -x /debs/systemd_*.deb /tmp/systemd && \
    ! ldd /tmp/systemd/usr/lib/systemd/systemd-executor | grep libsystemd && \
    mkdir -p /tmp/no-journal && \
    grep_out=$(/tmp/systemd/usr/bin/journalctl -D /tmp/no-journal --grep x 2>&1) ; \
    case "$grep_out" in *"No entries"*) ;; *) echo "ERROR: journalctl --grep: $grep_out"; exit 1 ;; esac && \
    dpkg-deb -x /debs/systemd-tpm_*.deb /tmp/systemd && \
    for f in usr/lib/systemd/systemd-pcrextend usr/lib/systemd/system/systemd-pcrphase-initrd.service \
             usr/lib/systemd/system/initrd.target.wants/systemd-pcrphase-initrd.service \
             usr/lib/systemd/system-generators/systemd-tpm2-generator usr/lib/systemd/system/tpm2.target; do \
        test -e "/tmp/systemd/$f" || { echo "ERROR: the systemd and systemd-tpm packages have no $f"; exit 1; }; \
    done && \
    ! find /tmp/systemd -path '*/sysinit.target.wants/*' -o -path '*/sockets.target.wants/*' | grep -E 'pcr|tpm2' && \
    ! ldd /tmp/systemd/usr/lib/systemd/systemd-pcrextend | grep libsystemd && \
    tpm2_out=$(LD_LIBRARY_PATH="$(dirname "$so")" /tmp/systemd/usr/bin/systemd-analyze has-tpm2 2>&1 || true) && \
    case "$tpm2_out" in *"+libraries"*) ;; *) echo "ERROR: systemd-analyze has-tpm2: $tpm2_out"; exit 1 ;; esac && \
    echo "OK: $(ls /debs | wc -l) packages, libsystemd-shared without the LSMs it was built without, the executor static, journalctl --grep, TPM2 with its libraries, systemd-pcrextend standalone"

FROM scratch AS debs
COPY --from=build /debs/ /
