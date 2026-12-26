#!/usr/bin/env bash
# docs/image.md, "The desktop"
set -euo pipefail

: "${DESKTOP_DEBS:?}"

debs=$(mktemp -d)
for deb in $DESKTOP_DEBS; do
    url=${deb#*=}
    file="$debs/${url##*/}"
    echo "Downloading $url..."
    curl -fsSL --retry 5 --retry-all-errors "$url" -o "$file"
    echo "${deb%%=*}  $file" | sha256sum -c -
done

# KasmVNC's launcher and what only it needs stay out.
kasmvnc=$(echo "$debs"/kasmvncserver_*.deb)
dpkg-deb -R "$kasmvnc" "$debs/kasmvnc"
rm "$kasmvnc"
(
    cd "$debs/kasmvnc"
    rm -r usr/bin/kasmvncserver usr/lib usr/share/perl5 usr/share/man DEBIAN/postinst DEBIAN/prerm DEBIAN/md5sums
    sed -i -E '/^Depends:/ { s/, *(ssl-cert|perl:any|lib[a-z0-9-]+-perl)\b//g }' DEBIAN/control
    if grep -E '^Depends:.*(perl|ssl-cert)' DEBIAN/control; then
        echo "ERROR: KasmVNC's package still asks for its launcher's dependencies" >&2
        exit 1
    fi
    find . -type f ! -path './DEBIAN/*' -printf '%P\0' | sort -z | xargs -0 md5sum > DEBIAN/md5sums
)
dpkg-deb --root-owner-group -b "$debs/kasmvnc" "$kasmvnc"
rm -r "$debs/kasmvnc"

apt-get update
apt-get install -y --no-install-recommends "$debs"/*.deb
rm -r "$debs"
chromium --version

rm /usr/share/fonts/opentype/noto/NotoSerifCJK-*.ttc
rm /usr/lib/chromium/libVkLayer_khronos_validation.so /usr/lib/chromium/libVkICD_mock_icd.so

apt-get clean
