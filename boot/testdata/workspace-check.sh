#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
# What a workspace expects of the image, checked in a booted guest (docs/image.md, "What a
# workspace keeps" and "What a workspace gives up"). `must` lines fail the check; `lost` lines are
# what docs/image.md says the image gives up, asserted so that the document stays true in either
# direction.
set -u
failed=0
must() { name=$1; shift; if out=$("$@" 2>&1); then echo "WS ok   $name"; else echo "WS FAIL $name: $out"; failed=1; fi; }
lost() { name=$1; shift; if out=$("$@" 2>&1); then echo "WS FAIL $name is no longer lost, docs/image.md says it is: $out"; failed=1; else echo "WS lost $name"; fi; }

state=$(systemctl is-system-running --wait 2>&1)
echo "WS state $state"
must "no unit failed" sh -c 'test -z "$(systemctl list-units --failed --plain --no-legend)" || { systemctl list-units --failed --plain --no-legend; exit 1; }'

must "the journal takes a line" sh -c 'logger -t ws-check hello && sleep 0.5 && journalctl -t ws-check -o cat | grep -qx hello'
lost "a journal kept across a reboot" test -d /var/log/journal
echo "WS journal $(journalctl --header 2>/dev/null | grep -m1 'File path' | tr -s ' ')"

must "the units of ConditionNeedsUpdate skip themselves" sh -c 'for u in ldconfig.service systemd-sysusers.service systemd-hwdb-update.service systemd-journal-catalog-update.service systemd-update-done.service; do r=$(systemctl show -P ConditionResult "$u") t=$(systemctl show -P ConditionTimestampMonotonic "$u"); [ "$r" = no ] && [ "$t" != 0 ] || { echo "$u: condition $r at $t"; exit 1; }; done'
must "the pressure sender runs" systemctl is-active spin-machine-pressure.service
echo "WS pressure sender started $(systemctl show -P ExecMainStartTimestampMonotonic spin-machine-pressure.service) us after the kernel"
must "fstrim.timer is waiting" systemctl is-active fstrim.timer
must "systemd-tmpfiles-clean.timer is waiting" systemctl is-active systemd-tmpfiles-clean.timer
lost "apt-daily.timer" systemctl is-enabled apt-daily.timer

must "dpkg's database is whole" sh -c 'test -z "$(dpkg --audit)"'
must "apt's dependencies hold" apt-get check
lost "apt's package lists before an apt update" sh -c 'ls /var/lib/apt/lists/*_Packages'

must "en_US.UTF-8 is a locale" sh -c 'locale -a | grep -qx en_US.utf8'
must "the default locale sets without a warning" sh -c 'test -z "$(LANG=en_US.UTF-8 locale 2>&1 >/dev/null)"'
must "a zone by name (tzdata)" sh -c 'h=$(TZ=Europe/Madrid date -d @0 +%H) && test "$h" = 01 || { echo "$h"; exit 1; }'
must "/etc/localtime is UTC" sh -c 'test "$(date +%Z)" = UTC'
lost "timedatectl" timedatectl status

must "localhost resolves" getent hosts localhost
must "spin has sudo" su -l spin -c 'sudo -n true'
must "/tmp is a tmpfs" sh -c 'test "$(findmnt -no FSTYPE /tmp)" = tmpfs'
echo "WS lockdown $(cat /sys/kernel/security/lockdown 2>&1)"
lost "tracefs, which lockdown=confidentiality keeps empty" sh -c 'mount -t tracefs nodev /sys/kernel/tracing 2>/dev/null; test -e /sys/kernel/tracing/trace'
lost "debugfs mounted at boot" mountpoint -q /sys/kernel/debug
must "debugfs mounts by hand" sh -c 'mount -t debugfs nodev /sys/kernel/debug && umount /sys/kernel/debug'
lost "/dev/hugepages mounted at boot" mountpoint -q /dev/hugepages

# docker by its socket: the first command starts dockerd and containerd. No network, so the image
# is imported: Task is a static binary, which runs in an image holding nothing else.
must "docker answers on its socket" docker info --format '{{.ServerVersion}}'
must "docker runs a container" sh -c 'd=$(mktemp -d) && cp /usr/local/bin/task "$d/" && tar -C "$d" -c . | docker import - ws-check >/dev/null && docker run --rm --network none ws-check /task --version'
must "docker's socket is Docker's, 0660 and group docker" sh -c 'm=$(stat -c "%a %U:%G" /run/docker.sock) && test "$m" = "660 root:docker" || { echo "$m"; exit 1; }'
must "spin runs a container, through the docker group" su -l spin -c 'docker run --rm --network none ws-check /task --version'
must "a user outside the docker group is refused" sh -c '! HOME=/tmp setpriv --reuid=65534 --regid=65534 --clear-groups docker info >/dev/null 2>&1'

must "fusermount3 is there, for the kernel's FUSE" sh -c 'fusermount3 -V && test -c /dev/fuse'

# The host attaches an empty disk when it reads the line below, as spin attaches one to a running
# workspace.
echo "WS waiting for a disk"
disk=
for _ in $(seq 100); do
    for d in /sys/block/sd*; do grep -qa ws "$d/device/vpd_pg80" 2>/dev/null && disk=${d##*/}; done
    [ -n "$disk" ] && break
    sleep 0.2
done
must "a hotplugged disk formats, mounts and checks" sh -c "test -n '$disk' && mkfs.ext4 -q -F /dev/$disk && mkdir -p /mnt/ws && mount /dev/$disk /mnt/ws && touch /mnt/ws/x && umount /mnt/ws && fsck.ext4 -n /dev/$disk"

# The host grows the machine by 1 GiB when it reads the line below. The kernel onlines the memory
# itself, so a udev rule that writes to a block comes late, and udevd logs a failure for it (#230).
total() { awk '$1 == "MemTotal:" { print $2 }' /proc/meminfo; }
before=$(total)
grew() {
    for _ in $(seq 100); do
        [ "$(total)" -ge $((before + 900 * 1024)) ] && return
        sleep 0.2
    done
    echo "$before kB before, $(total) kB after 20 s"
    return 1
}
unwritten() {
    udevadm settle && journalctl --sync || return
    ! journalctl -b -o cat -u systemd-udevd.service | grep -E '^memory[0-9]+:'
}
echo "WS waiting for memory"
must "memory plugged into a running workspace is online" grew
must "udev writes to no memory block" unwritten

must "python3 makes a venv whose pip runs" su -l spin -c 'd=$(mktemp -d) && python3 -m venv "$d/v" && "$d/v/bin/pip" --version; r=$?; rm -rf "$d"; exit $r'
must "gcc and make build a C program" su -l spin -c 'd=$(mktemp -d) && printf "#include <stdio.h>\nint main(void) { puts(\"hello\"); return 0; }\n" > "$d/hello.c" && make -s -C "$d" hello && test "$("$d/hello")" = hello; r=$?; rm -rf "$d"; exit $r'
must "gh runs" gh --version
must "fd finds a file" su -l spin -c 'd=$(mktemp -d) && touch "$d/found" && test "$(fd found "$d")" = "$d/found"; r=$?; rm -rf "$d"; exit $r'
must "tree draws a directory" su -l spin -c 'tree /usr/local/bin | grep -q " fd -> /usr/bin/fdfind$"'
must "fzf filters" su -l spin -c 'test "$(printf "one\ntwo\n" | fzf --filter tw)" = two'
must "bc calculates" su -l spin -c 'test "$(echo "2^64" | bc)" = 18446744073709551616'
must "zsh is a login shell /etc/shells lists" sh -c 'grep -qx /bin/zsh /etc/shells && su -l -s /bin/zsh spin -c "test -n \"\$ZSH_VERSION\""'
must "tmux holds a detached session" su -l spin -c 'tmux -L ws-check new-session -d "sleep 60" && tmux -L ws-check has-session; r=$?; tmux -L ws-check kill-server; exit $r'
must "uv makes a venv with the system's python" su -l spin -c 'd=$(mktemp -d) && UV_PYTHON_DOWNLOADS=never uv venv -q --python /usr/bin/python3 "$d/v" && "$d/v/bin/python" -c "import sys; assert sys.prefix != sys.base_prefix" && uvx --version; r=$?; rm -rf "$d"; exit $r'
must "rsync copies a tree" su -l spin -c 'd=$(mktemp -d) && mkdir -p "$d/a/b" && echo x > "$d/a/b/f" && rsync -a "$d/a/" "$d/c/" && test "$(cat "$d/c/b/f")" = x; r=$?; rm -rf "$d"; exit $r'
must "vi edits a file" su -l spin -c 'd=$(mktemp -d) && echo hello > "$d/f" && vi -es -c "%s/hello/bye/" -c wq "$d/f" && test "$(cat "$d/f")" = bye; r=$?; rm -rf "$d"; exit $r'
must "lsof lists an open file" su -l spin -c 'f=$(mktemp) && exec 3<"$f" && lsof -a -p $$ -d 3 | grep -q "$f"; r=$?; rm -f "$f"; exit $r'
must "sqlite3 answers a query" su -l spin -c 'test "$(sqlite3 :memory: "select 6*7")" = 42'
must "zip makes an archive unzip reads" su -l spin -c 'd=$(mktemp -d) && echo x > "$d/f" && (cd "$d" && zip -q a.zip f) && unzip -l "$d/a.zip" | grep -q " f$"; r=$?; rm -rf "$d"; exit $r'
must "pdftoppm draws a page's text" su -l spin -c 'd=$(mktemp -d) && cd "$d" && printf "%%PDF-1.4\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n2 0 obj<</Type/Pages/MediaBox[0 0 99 99]/Count 2/Kids[3 0 R 4 0 R]>>endobj\n3 0 obj<</Type/Page/Parent 2 0 R/Contents 5 0 R/Resources<</Font<</F<</Type/Font/Subtype/Type1/BaseFont/Helvetica>>>>>>>>endobj\n4 0 obj<</Type/Page/Parent 2 0 R>>endobj\n5 0 obj<</Length 34>>stream\nBT /F 40 Tf 9 40 Td (page) Tj ET \nendstream endobj\ntrailer<</Root 1 0 R>>\n" > a.pdf && pdftoppm -png a.pdf p && test -s p-1.png && test -s p-2.png && ! cmp -s p-1.png p-2.png; r=$?; rm -rf "$d"; exit $r'
must "gpg signs and verifies, and its agent answers" su -l spin -c 'd=$(mktemp -d) && export HOME="$d" && cd "$d" && gpg --batch --passphrase "" --quick-gen-key ws-check && echo x > f && gpg --batch --sign f && gpg --batch --verify f.gpg && gpg-connect-agent --no-autostart /bye; r=$?; gpgconf --kill all; rm -rf "$d"; exit $r'
must "root's manager holds none of GnuPG's units" sh -c 'u=$(XDG_RUNTIME_DIR=/run/user/0 systemctl --user list-units --state=active --plain --no-legend "dirmngr*" "gpg-agent*" "keyboxd*") && test -z "$u" || { echo "$u"; exit 1; }'

must "nothing of the desktop runs until it is started" sh -c '! pgrep -a "Xkasmvnc|openbox|tint2|jgmenu|chromium"'
must "the desktop shows a page in Chromium, sandboxed, and ffmpeg reads the screen" su -l spin -c 'export DISPLAY=:7
d=$(mktemp -d) && trap "kill \$(jobs -p); rm -rf $d" EXIT
Xkasmvnc :7 -geometry 640x480 -depth 24 -interface 127.0.0.1 -websocketPort 6977 -disableBasicAuth -SecurityTypes None -sslOnly 0 -publicIP 127.0.0.1 -httpd /usr/share/kasmvnc/www >"$d/x" 2>&1 &
for _ in $(seq 100); do xprop -root >/dev/null 2>&1 && break; sleep 0.1; done
ffmpeg -loglevel error -f x11grab -video_size 640x480 -i :7 -frames:v 1 "$d/before.png" </dev/null || { cat "$d/x"; exit 1; }
openbox >"$d/wm" 2>&1 &
chromium --no-first-run --user-data-dir="$d/profile" --app="data:text/html,<title>ws-check</title><body bgcolor=red>" >"$d/c" 2>&1 &
for _ in $(seq 300); do w=$(xprop -root _NET_ACTIVE_WINDOW | grep -o "0x[0-9a-f]*") && xprop -id "$w" WM_NAME 2>/dev/null | grep -q ws-check && break; sleep 0.1; done
xprop -id "$w" WM_NAME | grep ws-check || { tail "$d/c"; exit 1; }
sleep 2 && ffmpeg -loglevel error -f x11grab -video_size 640x480 -i :7 -frames:v 1 "$d/after.png" </dev/null && ! cmp -s "$d/before.png" "$d/after.png" || { echo "the screen did not change"; exit 1; }
for p in $(pgrep -x chromium); do grep -qa -- --type=renderer /proc/$p/cmdline || continue; renderers=1; test "$(readlink /proc/$p/ns/user)" != "$(readlink /proc/$$/ns/user)" || { echo "a renderer shares the namespace of its user"; exit 1; }; done; test -n "$renderers" || { echo "no renderer runs"; exit 1; }'

must "cmake, meson, ninja and pkg-config build a C program" su -l spin -c 'd=$(mktemp -d) && cd "$d" && echo "int main(void) { return 0; }" > a.c && printf "cmake_minimum_required(VERSION 3.25)\nproject(a C)\nadd_executable(a a.c)\n" > CMakeLists.txt && printf "project(\047a\047, \047c\047)\nexecutable(\047a\047, \047a.c\047)\n" > meson.build && cmake -G Ninja -B c . && ninja -C c && c/a && meson setup m && meson compile -C m && m/a && pkg-config --version; r=$?; rm -rf "$d"; exit $r'
must "gdbus reaches the bus" gdbus call --system --dest org.freedesktop.DBus --object-path /org/freedesktop/DBus --method org.freedesktop.DBus.GetId

# Go, Node, pnpm and mise, as a user who can write nothing of theirs, with an empty home. The guest
# has no network.
useradd --create-home --skel /var/empty --shell /bin/bash ws-agent
each='for c in go gofmt node npm npx pn pnpm pnpx pnx; do test "$(command -v $c)" = "/usr/local/share/mise/shims/$c" || { echo "$c is $(command -v $c)"; exit 1; }; done; go version && node --version && npm --version && npx --version && pnpm --version'
must "a login runs go, node, npm, npx and pnpm" su -l ws-agent -c "$each"
must "a zsh login does" su -l -s /bin/zsh ws-agent -c "$each"
must "a unit does" systemd-run --quiet --wait --pipe -p User=ws-agent sh -c "$each"
must "a unit of the user's manager does" su -l spin -c "systemd-run --user --quiet --wait --pipe sh -c '$each'"
must "sudo does" su -l spin -c "sudo sh -c '$each'"
must "root alone writes them" sh -c '! su -l ws-agent -c "touch /usr/local/share/mise/installs/x || touch /etc/mise/x || touch /usr/local/share/mise/shims/x" 2>/dev/null'
in_repo='f() { rm -rf ~/r && mkdir ~/r && cd ~/r; }; f'
must "go builds a program, whose go.mod names an older Go" su -l ws-agent -c "$in_repo"' && printf "module x\n\ngo 1.21.3\n" > go.mod && echo "package main; func main() { println(\"hello\") }" > main.go && test "$(go run . 2>&1)" = hello'
# A second version of each, which says its name.
for t in go node pnpm; do
    d=/usr/local/share/mise/installs/$t/99.0.0
    mkdir -p "$d/bin" && printf '#!/bin/sh\necho 99 "$@"\n' > "$d/bin/$t" && chmod 755 "$d/bin/$t"
done
ln -s bin/pnpm /usr/local/share/mise/installs/pnpm/99.0.0/pnpm
must "a repository's mise.toml wins" su -l ws-agent -c "$in_repo"' && printf "[tools]\nnode = \"99.0.0\"\n" > mise.toml && test "$(node a)" = "99 a" && cd && node --version | grep -v 99'
must "a repository's .node-version, .go-version and package.json win" su -l ws-agent -c "$in_repo"' && echo 99.0.0 | tee .node-version > .go-version && echo "{\"packageManager\":\"pnpm@99.0.0\"}" > package.json && test "$(node a; go a; pnpm a)" = "$(printf "99 a\n99 a\n99 a")"'
must "a person's own mise configuration wins" su -l ws-agent -c 'mkdir -p ~/.config/mise && printf "[tools]\nnode = \"99.0.0\"\n" > ~/.config/mise/config.toml && test "$(node a)" = "99 a"; r=$?; rm -r ~/.config/mise; exit $r'
rm -r /usr/local/share/mise/installs/*/99.0.0
must "mise does not replace itself" sh -c 'mise self-update 2>&1 | grep "moves with it"'
ms() { s=$(date +%s%N); for _ in $(seq 20); do "$@" >/dev/null; done; echo $((($(date +%s%N) - s) / 20000000)); }
go=/usr/local/share/mise/installs/go/latest
echo "WS gofmt takes $(ms gofmt $go/src/errors/errors.go) ms through its shim and $(ms $go/bin/gofmt $go/src/errors/errors.go) ms without"

for tool in lsb_release man xxd; do
    if command -v "$tool" >/dev/null; then echo "WS has $tool"; else echo "WS absent $tool"; fi
done

if [ "$failed" = 0 ]; then echo WORKSPACE_CHECK_OK; else echo WORKSPACE_CHECK_FAILED; fi
