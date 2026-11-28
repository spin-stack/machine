#!/bin/sh
# Prints what the QEMU this build ships is made of, one source or header of the upstream tree a
# line: every file that went into an object linked into qemu-system-x86_64 or qemu-img, in the
# build directory it runs in, with $1 the source tree. internal/scan
# reads it to say which QEMU CVEs are in code this build does not contain (spin-machine-dev
# qemu-cves), as it reads kernel/sources for the kernel.
#
# What was linked, not what was compiled. QEMU compiles its common code once for every target and
# links each binary from only the objects its configuration selects, so compile_commands.json names
# hcd-xhci.c, vga.c and the 9p server, none of which is in either binary (measured on 11.2.0-rc1,
# 2026-11-28: 2134 sources compiled, 540 objects linked). The link edges are read with ninja's
# query tool: the builder's ninja is samurai, which has no inputs tool. A static library on a link
# edge counts with every object in it, though the linker takes only those something references: a
# file counted that is not in the binary makes a CVE read as one that applies, never the reverse.
#
# A path outside the tree is the compiler's or the system's header, and one in the build
# directory is generated; neither is a file an upstream fix names.
set -eu
tree=$1
name=${tree##*/}

# The inputs ninja's query prints for a target: the indented lines under "input:", without the
# implicit (|) and order-only (||) ones, which are the generated headers built before it.
inputs() {
    ninja -t query "$1" | awk '/^  input:/ { on = 1; next } /^  outputs:/ { on = 0 } on && $1 !~ /^\|/ { print $1 }'
}

objects=$(
    for bin in qemu-system-x86_64 qemu-img; do
        for i in $(inputs "$bin"); do
            case "$i" in
            *.o) echo "$i" ;;
            *.a) inputs "$i" | grep '\.o$' ;;
            esac
        done
    done | sort -u
)
n=$(echo "$objects" | wc -l)
[ "$n" -gt 100 ] || { echo "ERROR: the link edges of qemu-system-x86_64 and qemu-img name ${n} objects" >&2; exit 1; }

# Each object's headers, from the compiler: its own compile command again, only preprocessing,
# with the dependency file kept where the build's is consumed. samurai, Alpine's ninja, reads every
# dependency file into its log and deletes it, and has no tool to print the log (ninja's -t deps),
# so the commands are what is left that knows. The preprocessor is a fraction of a compile, and
# LTO's code generation, the slow part, never runs.
jobs=$(mktemp -d)
# shellcheck disable=SC2086 # one object a word
ninja -t commands $objects | grep -E -- ' -c [^ ]+$' > "$jobs/commands"
i=0
while IFS= read -r line; do
    i=$((i + 1))
    printf '%s\n' "$line" | sed -e "s| -o [^ ]*| -o /dev/null|" -e "s| -MF [^ ]*| -MF $jobs/$i.d|" -e 's| -c | -E |' > "$jobs/$i.sh"
done < "$jobs/commands"
[ "$i" -eq "$n" ] || { echo "ERROR: samurai printed ${i} compile commands for the ${n} linked objects" >&2; exit 1; }
find "$jobs" -name '*.sh' -print0 | xargs -0 -n 1 -P "$(nproc)" sh
d=$(find "$jobs" -name '*.d' | wc -l)
[ "$d" -eq "$n" ] || { echo "ERROR: the compiler wrote ${d} dependency lists for the ${n} linked objects" >&2; exit 1; }

cat "$jobs"/*.d | tr ' \\' '\n\n' | sed -n "s|^.*${name}/||p" | sort -u
rm -rf "$jobs"
