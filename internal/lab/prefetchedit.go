package lab

import (
	_ "embed"
	"encoding/base64"
	"fmt"
)

// Lab-only (#1188): PID 1's first program forks a child that submits the boot's reads at once
// (posix_fadvise WILLNEED over prefetchedit/prefetch.list, the read set of a traced boot) and execs
// systemd. prefetch.c is its source, built with gcc -Os -static -nostdlib.
var (
	//go:embed prefetchedit/prefetch
	prefetchBinary []byte
	//go:embed prefetchedit/prefetch.list
	prefetchList string
)

func prefetchEdit() Edit {
	return Edit{
		Files: map[string]string{"/etc/spin-lab/prefetch.list": prefetchList},
		Setup: fmt.Sprintf(`rm -f "$MNT/usr/sbin/init"
echo %s | base64 -d > "$MNT/usr/sbin/init"
chmod 755 "$MNT/usr/sbin/init"
`, base64.StdEncoding.EncodeToString(prefetchBinary)),
	}
}
