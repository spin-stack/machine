#!/usr/bin/env bash
set -euo pipefail

echo "Installing development tools..."

# docs/image.md, "The toolchain"
: "${TASK_VERSION:?}" "${TASK_SHA256:?}"
: "${GIT_LFS_VERSION:?}" "${GIT_LFS_SHA256:?}"
: "${GH_VERSION:?}" "${GH_SHA256:?}"
: "${UV_VERSION:?}" "${UV_SHA256:?}"
: "${MISE_VERSION:?}" "${MISE_SHA256:?}"
: "${GO_VERSION:?}" "${GO_SHA256:?}"
: "${NODE_VERSION:?}" "${NODE_SHA256:?}"
: "${PNPM_VERSION:?}" "${PNPM_SHA256:?}"
: "${BUILDKIT_VERSION:?}" "${BUILDKIT_SHA256:?}"
: "${DOCKER_CE_VERSION:?}" "${DOCKER_CE_SHA256:?}"
: "${DOCKER_CE_CLI_VERSION:?}" "${DOCKER_CE_CLI_SHA256:?}"
: "${DOCKER_CE_ROOTLESS_EXTRAS_VERSION:?}" "${DOCKER_CE_ROOTLESS_EXTRAS_SHA256:?}"
: "${CONTAINERD_IO_VERSION:?}" "${CONTAINERD_IO_SHA256:?}"
: "${DOCKER_BUILDX_PLUGIN_VERSION:?}" "${DOCKER_BUILDX_PLUGIN_SHA256:?}"
: "${DOCKER_COMPOSE_PLUGIN_VERSION:?}" "${DOCKER_COMPOSE_PLUGIN_SHA256:?}"

download() {
    local url="$1" output="$2" sha256="$3"
    echo "Downloading ${url}..."
    curl -fsSL --retry 5 --retry-all-errors "${url}" -o "${output}"
    echo "${sha256}  ${output}" | sha256sum -c -
}

echo "Installing Task v${TASK_VERSION}..."
download \
    "https://github.com/go-task/task/releases/download/v${TASK_VERSION}/task_linux_amd64.tar.gz" \
    "/tmp/task.tar.gz" \
    "${TASK_SHA256}"

tar -xzf /tmp/task.tar.gz -C /tmp
install -m 755 /tmp/task /usr/local/bin/task
task --version

echo "Installing Git LFS v${GIT_LFS_VERSION}..."
download \
    "https://github.com/git-lfs/git-lfs/releases/download/v${GIT_LFS_VERSION}/git-lfs-linux-amd64-v${GIT_LFS_VERSION}.tar.gz" \
    "/tmp/git-lfs.tar.gz" \
    "${GIT_LFS_SHA256}"

tar -xzf /tmp/git-lfs.tar.gz -C /tmp
install -m 755 "/tmp/git-lfs-${GIT_LFS_VERSION}/git-lfs" /usr/local/bin/git-lfs
git-lfs version

echo "Installing GitHub CLI v${GH_VERSION}..."
download \
    "https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh_${GH_VERSION}_linux_amd64.tar.gz" \
    "/tmp/gh.tar.gz" \
    "${GH_SHA256}"

tar -xzf /tmp/gh.tar.gz -C /tmp
install -m 755 "/tmp/gh_${GH_VERSION}_linux_amd64/bin/gh" /usr/local/bin/gh
gh --version

# docs/image.md, "The package list"
echo "Installing uv ${UV_VERSION}..."
download \
    "https://github.com/astral-sh/uv/releases/download/${UV_VERSION}/uv-x86_64-unknown-linux-gnu.tar.gz" \
    "/tmp/uv.tar.gz" \
    "${UV_SHA256}"

tar -xzf /tmp/uv.tar.gz -C /tmp
install -m 755 /tmp/uv-x86_64-unknown-linux-gnu/uv /tmp/uv-x86_64-unknown-linux-gnu/uvx /usr/local/bin/
uv --version
uvx --version

# docs/image.md, "Go, Node and mise"
echo "Installing mise ${MISE_VERSION}, and with it Go ${GO_VERSION}, Node ${NODE_VERSION} and pnpm ${PNPM_VERSION}..."
download \
    "https://github.com/jdx/mise/releases/download/v${MISE_VERSION}/mise-v${MISE_VERSION}-linux-x64.tar.xz" \
    "/tmp/mise.tar.xz" \
    "${MISE_SHA256}"

tar -xJf /tmp/mise.tar.xz -C /tmp
strip -o /usr/local/bin/mise /tmp/mise/bin/mise
chmod 755 /usr/local/bin/mise

install -d -m 755 /etc/mise
cat > /etc/mise/config.toml <<EOF
[tools]
go = "${GO_VERSION}"
node = "${NODE_VERSION}"
pnpm = "${PNPM_VERSION}"

[settings]
idiomatic_version_file_enable_tools = ["go", "node", "pnpm"]
idiomatic_version_file_disable_files = ["go:go.mod", "go:go.work"]
go.set_gobin = false
disable_update_warning = true
EOF

cat > /etc/mise/mise.lock <<EOF
lockfile_version = 5

[[tools.go]]
version = "${GO_VERSION}"
backend = "core:go"
[tools.go."platforms.linux-x64"]
checksum = "sha256:${GO_SHA256}"
url = "https://dl.google.com/go/go${GO_VERSION}.linux-amd64.tar.gz"

[[tools.node]]
version = "${NODE_VERSION}"
backend = "core:node"
[tools.node."platforms.linux-x64"]
checksum = "sha256:${NODE_SHA256}"
url = "https://nodejs.org/dist/v${NODE_VERSION}/node-v${NODE_VERSION}-linux-x64.tar.gz"

[[tools.pnpm]]
version = "${PNPM_VERSION}"
backend = "aqua:pnpm/pnpm"
[tools.pnpm."platforms.linux-x64"]
checksum = "sha256:${PNPM_SHA256}"
url = "https://github.com/pnpm/pnpm/releases/download/v${PNPM_VERSION}/pnpm-linux-x64.tar.gz"
EOF

mise_data=/usr/local/share/mise
mkdir -p /tmp/mise-home
(cd /tmp/mise-home && HOME=/tmp/mise-home MISE_DATA_DIR=$mise_data mise install --locked --yes)
rm -r /etc/mise/mise.lock $mise_data/downloads

go=$mise_data/installs/go/$GO_VERSION node=$mise_data/installs/node/$NODE_VERSION
rm -r "$go/test" "$go/api"
find "$go" -name testdata -type d -prune -exec rm -r {} +
find "$node/include/node/openssl/archs" -mindepth 1 -maxdepth 1 ! -name linux-x86_64 -exec rm -r {} +
strip "$node/bin/node"

echo "Installing BuildKit v${BUILDKIT_VERSION}..."
download \
    "https://github.com/moby/buildkit/releases/download/v${BUILDKIT_VERSION}/buildkit-v${BUILDKIT_VERSION}.linux-amd64.tar.gz" \
    "/tmp/buildkit.tar.gz" \
    "${BUILDKIT_SHA256}"

tar -xzf /tmp/buildkit.tar.gz -C /usr/local
rm -rf /usr/local/bin/buildkit-qemu-* 2>/dev/null || true
buildctl --version

# docs/image.md, "Packages"
echo "Installing Docker ${DOCKER_CE_VERSION}..."
pool=https://download.docker.com/linux/ubuntu/dists/resolute/pool/stable/amd64
mkdir -p /tmp/docker
docker_deb() {
    local package="$1" version="$2" sha256="$3"
    download "${pool}/${package}_${version}~ubuntu.26.04~resolute_amd64.deb" \
        "/tmp/docker/${package}.deb" "${sha256}"
}
docker_deb docker-ce "${DOCKER_CE_VERSION}-1" "${DOCKER_CE_SHA256}"
docker_deb docker-ce-cli "${DOCKER_CE_CLI_VERSION}-1" "${DOCKER_CE_CLI_SHA256}"
docker_deb docker-ce-rootless-extras "${DOCKER_CE_ROOTLESS_EXTRAS_VERSION}-1" "${DOCKER_CE_ROOTLESS_EXTRAS_SHA256}"
docker_deb containerd.io "${CONTAINERD_IO_VERSION}" "${CONTAINERD_IO_SHA256}"
docker_deb docker-buildx-plugin "${DOCKER_BUILDX_PLUGIN_VERSION}-1" "${DOCKER_BUILDX_PLUGIN_SHA256}"
docker_deb docker-compose-plugin "${DOCKER_COMPOSE_PLUGIN_VERSION}-1" "${DOCKER_COMPOSE_PLUGIN_SHA256}"

apt-get update
apt-get install -y /tmp/docker/*.deb
docker --version
rm -rf /tmp/docker

# docs/image.md, "The package list"
ln -s /usr/bin/fdfind /usr/local/bin/fd
fd --version

echo "Cleaning up temporary files..."
rm -rf /var/tmp/* /usr/local/share/doc /usr/local/share/man

apt-get clean

echo "✅ Development tools installation complete"
