package lab

import (
	_ "embed"
	"encoding/base64"
	"fmt"
)

// Lab-only (#1188): PID 1's first program forks a child that submits the boot's reads at once
// (posix_fadvise WILLNEED over a list, the read set of a traced boot) and execs systemd.
// prefetch.c is its source, built with gcc -Os -static -nostdlib; prefetch-nice with -DNICE=19, its
// child at nice 19. prefetch-files.list is the list without the block device's metadata ranges.
var (
	//go:embed prefetchedit/prefetch
	prefetchBinary []byte
	//go:embed prefetchedit/prefetch-nice
	prefetchNiceBinary []byte
	//go:embed prefetchedit/prefetch.list
	prefetchList string
	//go:embed prefetchedit/prefetch-files.list
	prefetchFilesList string
)

func prefetchEdit(binary []byte, list string) Edit {
	return Edit{
		Files: map[string]string{"/etc/spin-lab/prefetch.list": list},
		Setup: fmt.Sprintf(`rm -f "$MNT/usr/sbin/init"
echo %s | base64 -d > "$MNT/usr/sbin/init"
chmod 755 "$MNT/usr/sbin/init"
`, base64.StdEncoding.EncodeToString(binary)),
	}
}
