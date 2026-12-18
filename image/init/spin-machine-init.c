/* SPDX-License-Identifier: Apache-2.0
 * PID 1's first program: forks a child that asks the kernel for the files the first login reads,
 * all at once, and execs systemd. docs/image.md, "PID 1's first program". */

#define O_RDONLY 0
#define O_NOCTTY 0400
#define O_NONBLOCK 04000
#define O_CLOEXEC 02000000
#define AT_FDCWD -100
#define POSIX_FADV_WILLNEED 3
#define S_IFMT 0170000
#define S_IFREG 0100000

enum { SYS_read = 0, SYS_write = 1, SYS_close = 3, SYS_fstat = 5, SYS_fork = 57, SYS_execve = 59,
       SYS_exit = 60, SYS_setpriority = 141, SYS_fadvise64 = 221, SYS_openat = 257 };

/* x86-64's struct stat: st_mode is the 32 bits at byte 24. */
static unsigned long st[18];

static long sc(long n, long a, long b, long c, long d) {
	long r;
	register long r10 __asm__("r10") = d;
	__asm__ volatile("syscall" : "=a"(r) : "a"(n), "D"(a), "S"(b), "d"(c), "r"(r10) : "rcx", "r11", "memory");
	return r;
}

static char list[65536];

static void read_ahead(void) {
	long fd = sc(SYS_openat, AT_FDCWD, (long)"/usr/lib/spin-machine/boot-reads", O_RDONLY | O_CLOEXEC, 0);
	if (fd < 0)
		return;
	long n = 0, r;
	while (n < (long)sizeof(list) - 1 && (r = sc(SYS_read, fd, (long)(list + n), sizeof(list) - 1 - n, 0)) > 0)
		n += r;
	sc(SYS_close, fd, 0, 0, 0);
	list[n] = 0;
	for (char *p = list; *p;) {
		char *path = p;
		while (*p && *p != '\n')
			p++;
		if (*p)
			*p++ = 0;
		/* Not O_NOFOLLOW: a library is named by its SONAME link. A FIFO or a device a workspace
		 * put at a listed path opens without blocking and is skipped. */
		long f = sc(SYS_openat, AT_FDCWD, (long)path, O_RDONLY | O_CLOEXEC | O_NONBLOCK | O_NOCTTY, 0);
		if (f < 0)
			continue;
		if (sc(SYS_fstat, f, (long)st, 0, 0) == 0 && (((unsigned *)st)[6] & S_IFMT) == S_IFREG)
			sc(SYS_fadvise64, f, 0, 0, POSIX_FADV_WILLNEED);
		sc(SYS_close, f, 0, 0, 0);
	}
}

void start(long *sp) {
	long argc = sp[0];
	char **argv = (char **)(sp + 1), **envp = argv + argc + 1;
	if (sc(SYS_fork, 0, 0, 0, 0) == 0) {
		sc(SYS_setpriority, 0, 0, 19, 0);
		read_ahead();
		sc(SYS_exit, 0, 0, 0, 0);
	}
	sc(SYS_execve, (long)"/usr/lib/systemd/systemd", (long)argv, (long)envp, 0);
	static const char failed[] = "spin-machine-init: cannot exec /usr/lib/systemd/systemd\n";
	sc(SYS_write, 2, (long)failed, sizeof(failed) - 1, 0);
	sc(SYS_exit, 127, 0, 0, 0);
}

__asm__(".global _start\n_start:\n xor %rbp, %rbp\n mov %rsp, %rdi\n and $-16, %rsp\n call start\n hlt\n");
