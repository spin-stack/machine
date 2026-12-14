// SPDX-License-Identifier: Apache-2.0
//
// The shirudo machine's /init when its initrd's /usr is an EROFS image (#1067, docs/shirudo.md,
// "The initrd"). The kernel unpacks the initrd's root without /usr, this binary and the image,
// where it would decompress a whole cpio before PID 1, and the initrd's systemd reads the image's
// pages as it touches them. The root stays the kernel's rootfs, which shirudo's init asks of an
// initrd ("the root file system is not an initramfs"), and /usr is the one thing the initrd never
// writes. systemd's switch to the root detaches the mount and removes the image with the rootfs's
// files.
#include <errno.h>
#include <stdio.h>
#include <string.h>
#include <sys/mount.h>
#include <unistd.h>

int main(int argc, char *argv[])
{
	(void)argc;
	if (mount("/usr.erofs", "/usr", "erofs", MS_RDONLY, NULL) == 0)
		execv("/usr/lib/systemd/systemd", argv);
	// PID 1's exit panics the kernel, after this line on the console.
	fprintf(stderr, "erofs-init: %s\n", strerror(errno));
	return 1;
}
