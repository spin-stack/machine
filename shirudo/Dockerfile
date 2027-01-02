# shirudo, the one a release ships: the static binary a guest runs, built from the commit the
# kernel's shirudo hooks come from (versions.yaml, `shirudo`; kernel/patches 0026-0031), so a
# release carries the hooks and the shirudo that needs them, never one without the other.
#
# Built as shirudo builds its own target (`make target`, its Makefile.target-deps and
# Makefile.config): a static PIE with no interpreter, OpenSSL, libcurl and TPM2-TSS built from
# source beside it, and libelf, zlib, zstd, LuaJIT and glibc from Ubuntu's static archives. In
# shirudo's own build environment (testing/container at the pin: Ubuntu 26.04, the packages it
# lists, the clang its install-clang.sh installs) and not Alpine's, where every other
# static binary here is built: musl is not what shirudo builds or tests against.
#
# The BPF objects shirudo embeds are compiled against the BTF of the kernel built beside it
# (the `kernel` build context, _output/kernel): left to itself shirudo's Makefile reads the
# build host's /sys/kernel/btf/vmlinux, and the binary would depend on whichever runner made it.
#
# Every tarball is checked against versions.yaml's sha256 before shirudo's Makefile sees it:
# placed where Makefile.target-deps looks, with TPM2-TSS's signature and its maintainer's key, which
# the Makefile checks against the fingerprint it pins, it downloads nothing. The versions it builds
# are shirudo's, and the build refuses a pin that names other ones.
ARG ALPINE_IMAGE
ARG UBUNTU_IMAGE

FROM ${ALPINE_IMAGE} AS ca

# Ubuntu's archive as it stood on UBUNTU_SNAPSHOT, never the image's live mirrors, so two builds
# of one commit link the same static archives. snapshot.ubuntu.com serves only HTTPS and the image
# has no CA certificates until ca-certificates is installed from this very archive, so that first
# fetch trusts Alpine's bundle; every package is still checked against Ubuntu's keyring.
FROM ${UBUNTU_IMAGE} AS ubuntu
ARG UBUNTU_SNAPSHOT
ENV DEBIAN_FRONTEND=noninteractive
RUN rm /etc/apt/sources.list.d/ubuntu.sources && cat > /etc/apt/sources.list.d/snapshot.sources <<EOF
Types: deb
URIs: https://snapshot.ubuntu.com/ubuntu/${UBUNTU_SNAPSHOT}
Suites: resolute resolute-updates resolute-security
Components: main universe
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg
EOF
RUN --mount=type=bind,from=ca,source=/etc/ssl/certs/ca-certificates.crt,target=/run/alpine-ca.crt \
    apt-get -o Acquire::https::CAInfo=/run/alpine-ca.crt update && \
    apt-get -o Acquire::https::CAInfo=/run/alpine-ca.crt install -y --no-install-recommends ca-certificates

# The clang and LLVM shirudo's install-clang.sh names (its LLVM=) as LLVM releases them, by
# sha256: apt.llvm.org, where shirudo's CI takes them on Ubuntu, keeps only its newest build. Only
# what shirudo runs is unpacked, the tools install-clang.sh links and clang's own headers, and
# --long because LLVM compresses with a 1 GiB window, which zstd refuses by default.
FROM ubuntu AS llvm
ARG LLVM_VERSION
ARG LLVM_SHA256
WORKDIR /llvm
RUN apt-get install -y --no-install-recommends curl zstd && \
    curl -fsSL "https://github.com/llvm/llvm-project/releases/download/llvmorg-${LLVM_VERSION}/LLVM-${LLVM_VERSION}-Linux-X64.tar.zst" -o llvm.tar.zst && \
    echo "${LLVM_SHA256}  llvm.tar.zst" | sha256sum -c - && \
    mkdir /opt/llvm && \
    tar -I 'zstd -d --long=31' -xf llvm.tar.zst -C /opt/llvm --strip-components=1 --wildcards \
        '*/bin/clang' '*/bin/clang-[0-9]*' '*/bin/llvm-strip' '*/bin/llvm-objcopy' '*/bin/llvm-symbolizer' '*/lib/clang/*'

# The LLVM tools the operator half ships, as it lays them out: clang with its own headers, and
# llvm-objcopy, stripped. From the tarball checked above and not from `build`, whose /opt/llvm
# shirudo's Makefile runs beside as root and could replace.
FROM llvm AS llvm-shipped
RUN --network=none set -e; v=${LLVM_VERSION%%.*}; \
    mkdir -p /out/bin "/out/lib/clang/$v"; \
    /opt/llvm/bin/llvm-strip -o /out/bin/clang "/opt/llvm/bin/clang-$v"; \
    /opt/llvm/bin/llvm-strip -o /out/bin/llvm-objcopy /opt/llvm/bin/llvm-objcopy; \
    ln -s llvm-objcopy /out/bin/llvm-strip; \
    cp -R "/opt/llvm/lib/clang/$v/include" "/out/lib/clang/$v/include"; \
    test "$(/out/bin/clang -dumpversion)" = "${LLVM_VERSION}"

# Every ARG a stage declares is in the environment of each RUN after it, so in each RUN's cache key:
# the installs come before the ARGs, or a new pin would install every package again. The packages
# shirudo lists come in by their list's content, not by its commit. snapshot.ubuntu.com answers a
# runner's burst of fetches with 503s (#888), which apt rides out only with retries.
FROM ubuntu AS source
RUN apt-get -o Acquire::Retries=10 install -y --no-install-recommends curl git
ARG SHIRUDO_SOURCE
ARG SHIRUDO_COMMIT
ARG LLVM_VERSION
WORKDIR /src/shirudo
RUN git init -q . && git fetch -q --depth 1 "${SHIRUDO_SOURCE}" "${SHIRUDO_COMMIT}" && git checkout -q FETCH_HEAD && \
    test "$(git rev-parse HEAD)" = "${SHIRUDO_COMMIT}"
RUN grep -qx "LLVM=${LLVM_VERSION%%.*}" .github/scripts/install-clang.sh || \
      { echo "shirudo ${SHIRUDO_COMMIT} does not build with LLVM ${LLVM_VERSION}, which versions.yaml pins:"; grep '^LLVM=' .github/scripts/install-clang.sh; exit 1; }

FROM ubuntu AS build
RUN apt-get -o Acquire::Retries=10 install -y --no-install-recommends curl git
COPY --from=source /src/shirudo/testing/container/packages /tmp/shirudo-packages
RUN apt-get -o Acquire::Retries=10 install -y --no-install-recommends $(cat /tmp/shirudo-packages) && \
    rm -rf /var/lib/apt/lists/*
ARG SHIRUDO_COMMIT
ARG OPENSSL_VERSION
ARG OPENSSL_SHA256
ARG CURL_VERSION
ARG CURL_SHA256
ARG TPM2_TSS_VERSION
ARG TPM2_TSS_SHA256
ARG LLVM_VERSION
COPY --from=source /src/shirudo /src/shirudo
WORKDIR /src/shirudo
COPY --from=llvm /opt/llvm /opt/llvm
RUN for tool in clang llvm-strip llvm-objcopy llvm-symbolizer; do ln -sf "/opt/llvm/bin/$tool" "/usr/bin/$tool"; done && \
    test "$(clang -dumpversion)" = "${LLVM_VERSION}"
RUN for v in OPENSSL:"${OPENSSL_VERSION}" CURL:"${CURL_VERSION}" TSS:"${TPM2_TSS_VERSION}"; do \
      grep -qx "${v%%:*}_VERSION ?= ${v#*:}" Makefile.target-deps || \
        { echo "shirudo ${SHIRUDO_COMMIT} does not build ${v%%:*} ${v#*:}, which versions.yaml pins:"; grep '_VERSION ?=' Makefile.target-deps; exit 1; }; \
    done
RUN mkdir -p build/target-deps/src && cd build/target-deps/src && \
    curl -fsSL "https://github.com/openssl/openssl/releases/download/openssl-${OPENSSL_VERSION}/openssl-${OPENSSL_VERSION}.tar.gz" -o "openssl-${OPENSSL_VERSION}.tar.gz" && \
    curl -fsSL "https://curl.se/download/curl-${CURL_VERSION}.tar.xz" -o "curl-${CURL_VERSION}.tar.xz" && \
    curl -fsSL "https://github.com/tpm2-software/tpm2-tss/releases/download/${TPM2_TSS_VERSION}/tpm2-tss-${TPM2_TSS_VERSION}.tar.gz" -o "tpm2-tss-${TPM2_TSS_VERSION}.tar.gz" && \
    curl -fsSL "https://github.com/tpm2-software/tpm2-tss/releases/download/${TPM2_TSS_VERSION}/tpm2-tss-${TPM2_TSS_VERSION}.tar.gz.asc" -o "tpm2-tss-${TPM2_TSS_VERSION}.tar.gz.asc" && \
    curl -fsSL https://github.com/moritzbuhl.gpg -o tpm2-tss-release-key.asc && \
    printf '%s  %s\n' "${OPENSSL_SHA256}" "openssl-${OPENSSL_VERSION}.tar.gz" "${CURL_SHA256}" "curl-${CURL_VERSION}.tar.xz" \
      "${TPM2_TSS_SHA256}" "tpm2-tss-${TPM2_TSS_VERSION}.tar.gz" | sha256sum -c -
# Without a network: every input is in place above, and a download shirudo's Makefile adds after a
# bump fails here, by name, instead of entering the release unpinned. SOURCE_DATE_EPOCH is the
# commit's: OpenSSL writes its build's wall clock into the binary ("built on:") otherwise, and two
# builds of one commit differed by it (#771).
#
# OpenSSL, libcurl and TPM2-TSS first, in a step without the kernel: `make target` builds them
# when they are missing, and a new vmlinux, which every kernel patch or config change is, would
# build them again for a link that needs only shirudo's own objects compiled anew.
RUN --network=none SOURCE_DATE_EPOCH="$(git log -1 --format=%ct)" make -j"$(nproc)" target-deps
# `make runtime` links the same objects again as shirudo-runtime, the runtime image's entry, which
# shirudo-gen-runtime takes as --binary with shirudo-target as --bootstrap-binary: only exec of
# that entry gets shirudo's full role (its Documentation/internals/architecture.rst, "Authenticated
# runtime entry").
RUN --network=none --mount=type=bind,from=kernel,source=vmlinux,target=/kernel/vmlinux \
    SOURCE_DATE_EPOCH="$(git log -1 --format=%ct)" make -j"$(nproc)" BPF_VMLINUX_BTF=/kernel/vmlinux target && \
    SOURCE_DATE_EPOCH="$(git log -1 --format=%ct)" make -j"$(nproc)" BPF_VMLINUX_BTF=/kernel/vmlinux runtime
# What a guest is handed: static, no interpreter, nothing it would look for in the guest's
# /lib. shirudo's own link already checks this (check-static-target.sh); these are the binaries
# asked again, as the release receives them. Stripped by the llvm-strip shirudo-gen-runtime strips
# a static entry with, so the runtime image an operator makes carries guest/shirudo-runtime byte
# for byte.
RUN mkdir -p /out/guest && for b in shirudo-target:shirudo shirudo-runtime:shirudo-runtime; do \
      src=${b%%:*}; dst=/out/guest/${b#*:}; \
      readelf -lW "$src" | grep -q ' INTERP ' && { echo "$src asks for a loader"; exit 1; }; \
      readelf -dW "$src" | grep -Eq '\((NEEDED|RPATH|RUNPATH)\)' && { echo "$src names a shared library"; exit 1; }; \
      llvm-strip -o "$dst" "$src" && chmod 0755 "$dst" || exit 1; \
    done
# The Ubuntu packages whose static archives the binary links, each with its version, as packages.txt
# lists the image's: the SBOM's, and the copyright files of each beside the licences of what was
# built from source. Asked of dpkg for the archives the link took: the system archives
# Makefile.target-deps staged (the copies identical to Ubuntu's), glibc's and gcc's runtime.
RUN set -e; \
    { for a in build/target-deps/lib/*.a; do \
        f=/usr/lib/x86_64-linux-gnu/$(basename "$a"); if [ -f "$f" ] && cmp -s "$a" "$f"; then echo "$f"; fi; \
      done; \
      for f in libc.a libm.a libgcc_eh.a; do realpath "$(gcc -print-file-name="$f")"; done; realpath "$(gcc -print-libgcc-file-name)"; \
    } > /tmp/archives; \
    pkgs=$(xargs dpkg -S < /tmp/archives | cut -d: -f1 | sort -u); \
    for want in libc6-dev libelf-dev; do echo "$pkgs" | grep -qx "$want" || { echo "the link took nothing of $want"; exit 1; }; done; \
    mkdir -p /out/sbom && dpkg-query -W -f '${Package} ${Version} ${Architecture}\n' ${pkgs} > /out/sbom/shirudo.dpkg; \
    l=/out/shirudo-licenses.txt; \
    printf 'The licences of the code linked into guest/shirudo.\n' > "$l"; \
    for f in "shirudo ${SHIRUDO_COMMIT}:LICENSE" "libbpf, vendored by shirudo, under the BSD-2-Clause of the text above:vendor/libbpf/README.md" \
             "OpenSSL ${OPENSSL_VERSION}:build/target-deps/src/openssl-${OPENSSL_VERSION}/LICENSE.txt" \
             "curl ${CURL_VERSION}:build/target-deps/src/curl-${CURL_VERSION}/COPYING" \
             "TPM2-TSS ${TPM2_TSS_VERSION}:build/target-deps/src/tpm2-tss-${TPM2_TSS_VERSION}/LICENSE"; do \
      printf '\n==> %s\n\n' "${f%%:*}" >> "$l"; cat "${f#*:}" >> "$l"; \
    done; \
    for p in ${pkgs}; do \
      printf '\n==> %s, Ubuntu\n\n' "$(dpkg-query -W -f '${Package} ${Version}' "$p")" >> "$l"; \
      cat "/usr/share/doc/$p/copyright" >> "$l"; \
    done

# The Ubuntu packages the operator half installs in a guest of the release that its image does
# not carry (docs/shirudo.md, "The operator half"): dracut for the initrd, without tpm2-tools,
# whose dracut module brings libcurl, GnuTLS and Kerberos into the initrd for nothing it runs (#851);
# cryptsetup's veritysetup for the images, binutils' readelf and LLVM's llvm-strip for
# shirudo-gen-runtime, as the control plane's image has them (spin-stack/ami#259), zstd and cpio,
# python3 for kernel-obs's rodata generator. From the same snapshot as the build, as a flat apt
# repository: resolved against a bare Ubuntu, so a package the guest's image already has is in it
# too, and apt in the guest keeps the image's own (shirudo/operator-install). The names asked for
# are `wanted`, which the install reads; the packages' versions, the SBOM's.
FROM ubuntu AS operator-debs
ENV LC_ALL=C
WORKDIR /debs
RUN echo dracut-core zstd cpio cryptsetup-bin binutils llvm python3 > wanted && \
    apt-get install -y --download-only --no-install-recommends $(cat wanted) && \
    mv /var/cache/apt/archives/*.deb . && \
    for d in *.deb; do \
      dpkg-deb -f "$d"; \
      printf 'Filename: ./%s\nSize: %s\nSHA256: %s\n\n' "$d" "$(stat -c %s "$d")" "$(sha256sum "$d" | cut -d' ' -f1)"; \
    done > Packages && \
    mkdir -p /out/sbom && \
    for d in *.deb; do dpkg-deb --show --showformat '${Package} ${Version} ${Architecture}\n' "$d"; done > /out/sbom/shirudo-operator.dpkg

# The operator half, which a release ships as a tarball of its own beside the main one
# (docs/shirudo.md): shirudo-build, static as guest/shirudo is and from the same objects' commit and
# dependencies, the scripts, dracut module, units, headers and upatch sources around it
# (shirudo/operator.mk). `extract` adds llvm-shipped, the clang guest/shirudo's BPF objects are
# compiled with, which shirudo-build execs at the path compiled in. It runs in a guest of the
# release, as root (shirudo/operator-install); every file a machine boots is untouched by it. Its
# shirudo-build and gen-image are copied to shirudo/libexec too, the signing subset the main tarball
# ships: what an installation's control plane signs the objects and makes the images with, without
# clang (#886).
# The units a workspace's root runs go to shirudo/units, rendered as shirudo-operator.sh renders
# them, for spin's control plane to publish (#905).
FROM build AS operator
ARG LLVM_VERSION
ARG LLVM_LICENSE_VERSION
ARG LLVM_LICENSE_SHA256
COPY shirudo/operator.mk shirudo/operator-install /spin/
RUN --network=none --mount=type=bind,from=kernel,source=vmlinux,target=/kernel/vmlinux \
    SOURCE_DATE_EPOCH="$(git log -1 --format=%ct)" make -f Makefile.shirudo -f /spin/operator.mk -j"$(nproc)" \
      PROFILE=target CONFIG_MK=config-target.mk BPF_VMLINUX_BTF=/kernel/vmlinux \
      libexecdir=/usr/local/libexec sharedir=/usr/local/share \
      SHIRUDO_CLANG_PATH=/usr/local/libexec/shirudo/llvm/bin/clang OPERATOR=/out/shirudo-operator operator
RUN set -e; o=/out/shirudo-operator; \
    install -m 0755 /spin/operator-install "$o/install"; \
    mkdir -p /out/shirudo/libexec; \
    cp -R "$o/libexec/shirudo/shirudo-build" "$o/libexec/shirudo/gen-image" /out/shirudo/libexec/; \
    mkdir -p /out/shirudo/units; \
    for u in shirudo.service shirudo-handover.service; do \
      cp "$o/share/shirudo/systemd/$u.in" "/out/shirudo/units/$u"; \
    done; \
    ! grep -n '@[a-z_]*@' /out/shirudo/units/*
COPY --from=operator-debs /debs /out/shirudo-operator/debs
COPY --from=operator-debs /out/sbom /out/sbom
# The licences of what the operator half carries beyond the debs, whose own are inside them: what
# shirudo-build links, which is what guest/shirudo links, and LLVM's, which its release tarball
# does not carry, from the tag's source (versions.yaml, llvm-license).
RUN set -e; \
    test "${LLVM_LICENSE_VERSION}" = "${LLVM_VERSION}" || { echo "llvm-license ${LLVM_LICENSE_VERSION} is not llvm ${LLVM_VERSION}'s"; exit 1; }; \
    curl -fsSL "https://raw.githubusercontent.com/llvm/llvm-project/llvmorg-${LLVM_LICENSE_VERSION}/llvm/LICENSE.TXT" -o /tmp/llvm-license && \
    echo "${LLVM_LICENSE_SHA256}  /tmp/llvm-license" | sha256sum -c - && \
    { cat /out/shirudo-licenses.txt; printf '\n==> LLVM %s: clang, llvm-objcopy and clang'"'"'s headers\n\n' "${LLVM_VERSION}"; cat /tmp/llvm-license; } \
      > /out/shirudo-operator/licenses.txt

# The headers and upatch sources the objects below are compiled from. Verification hands it
# _output's instead (--build-context headers=, internal/build.VerifyShirudo), and then builds no
# shirudo.
FROM scratch AS headers
COPY --from=operator /out/shirudo-operator/share/shirudo /

# The objects an installation signs (docs/shirudo.md, "The objects"), each named as the upatch it is
# signed under: spin's seal, its egress seal and its guard, from the source package seal exports,
# which spin reads its agent range, DSCP and guard from (spin-stack/spin#1913); af-alg-block, which
# refuses every AF_ALG socket, and af-alg-block-observe, the same source with -DOBSERVE, which
# refuses none and counts them; and shirudo's kernel-obs.
#
# Compiled here and never on the host, which in release.yml holds the role that signs the kernel's
# modules: with the clang that ships and no network, against the vmlinux.h of the release's kernel
# and with the flags shirudo-build compiles an upatch with (tools/shirudo-build/compile.c at the
# pin, read 2026-11-30). -ffile-prefix-map leaves this stage's directories out of the object. Their
# names still count: clang writes BTF's forward declarations in the order of their heap addresses,
# which the length of its arguments moves (docs/shirudo.md). These give the bytes v20261218.06 has.
# The same command moves them too, now and then: 8 of 700 builds of kernel-obs had another order
# (2026-12-25). So each object is built until three builds are the same bytes, and that is kept.
FROM llvm AS compile
WORKDIR /machine
COPY --from=llvm-shipped /out/ _output/shirudo-operator/libexec/shirudo/llvm/
COPY --from=headers / _output/shirudo-operator/share/shirudo/
COPY seal/bpf/ ./
RUN --network=none set -e; op=/machine/_output/shirudo-operator; s=$op/share/shirudo; \
    cp "$s"/upatches/kernel-obs/*.h "$s"/upatches/kernel-obs/*.bpf.c .; \
    for o in "spin-seal seal.bpf.c" "af-alg-block af-alg-block.bpf.c" "af-alg-block-observe af-alg-block.bpf.c -DOBSERVE" "kernel-obs kernel-obs.bpf.c"; do \
      set -- $o; name=$1 source=$2; shift 2; \
      : > sums; same=0; \
      while [ "$same" -lt 3 ]; do \
        [ "$(wc -l < sums)" -lt 9 ] || { echo "no three builds of $name are the same" >&2; exit 1; }; \
        "$op/libexec/shirudo/llvm/bin/clang" -target bpf -mcpu=v4 -fno-jump-tables -O2 -g \
          -Wall -Wextra -Wshadow -Wtype-limits -Wno-missing-declarations -Wno-unused-parameter \
          "-I$s" "-I$s/bpf/include" -ffile-prefix-map=/machine=. "-ffile-prefix-map=$op=/usr/local" \
          "$@" -c "$source" -o "$name.o"; \
        sha256sum "$name.o" >> sums; same=$(grep -cxF "$(tail -n 1 sums)" sums); \
      done; \
    done; \
    mkdir -p /out/decoders; \
    for d in $(grep -ao 'decoders/[a-z_]*\.lua' kernel-obs.o | sort -u); do cp "$s/upatches/kernel-obs/$d" /out/decoders/; done; \
    mv ./*.o /out/

FROM scratch AS objects
COPY --from=compile /out/ /

FROM scratch AS extract
COPY --from=operator /out/ /
COPY --from=llvm-shipped /out/ /shirudo-operator/libexec/shirudo/llvm/
COPY --from=objects / /shirudo/objects/
