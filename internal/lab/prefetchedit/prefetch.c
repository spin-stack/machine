/* PID 1's first program on a lab tree: forks a child that asks the kernel to read the boot's files
 * ahead (posix_fadvise WILLNEED: the reads are submitted at once and the call does not wait for
 * them), and execs systemd as PID 1. No libc: raw syscalls, so it reads nothing but itself. */
#define O_RDONLY 0
#define O_CLOEXEC 02000000
#define AT_FDCWD -100
#define WILLNEED 3
#ifndef NICE
#define NICE 0
#endif
static long sc(long n, long a, long b, long c, long d) {
	long r;
	register long r10 __asm__("r10") = d;
	__asm__ volatile("syscall" : "=a"(r) : "a"(n), "D"(a), "S"(b), "d"(c), "r"(r10) : "rcx", "r11", "memory");
	return r;
}
static char list[65536];
static long num(const char *s, const char **end) {
	long v = 0;
	while (*s == ' ') s++;
	while (*s >= '0' && *s <= '9') v = v * 10 + (*s++ - '0');
	*end = s;
	return v;
}
static void prefetch(void) {
	long fd = sc(257, AT_FDCWD, (long)"/etc/spin-lab/prefetch.list", O_RDONLY | O_CLOEXEC, 0);
	if (fd < 0) return;
	long n = 0, r;
	while (n < (long)sizeof(list) - 1 && (r = sc(0, fd, (long)(list + n), sizeof(list) - 1 - n, 0)) > 0) n += r;
	sc(3, fd, 0, 0, 0);
	list[n] = 0;
	for (char *p = list; *p;) {
		char *line = p;
		while (*p && *p != '\n') p++;
		if (*p) *p++ = 0;
		if (line[0] != '/') continue;
		char *sp = line;
		while (*sp && *sp != ' ') sp++;
		long off = 0, len = 0;
		if (*sp) {
			const char *e;
			*sp = 0;
			off = num(sp + 1, &e);
			len = num(e, &e);
		}
		long f = sc(257, AT_FDCWD, (long)line, O_RDONLY | O_CLOEXEC, 0);
		if (f < 0) continue;
		sc(221, f, off, len, WILLNEED); /* fadvise64 */
		sc(3, f, 0, 0, 0);
	}
}
void cmain(long *sp) {
	long argc = sp[0];
	char **argv = (char **)(sp + 1), **envp = argv + argc + 1;
	if (sc(57, 0, 0, 0, 0) == 0) { /* fork */
		if (NICE) sc(141, 0, 0, NICE, 0); /* setpriority(PRIO_PROCESS, self) */
		prefetch();
		sc(60, 0, 0, 0, 0);
	}
	sc(59, (long)"/usr/lib/systemd/systemd", (long)argv, (long)envp, 0);
	sc(60, 127, 0, 0, 0);
}
__asm__(".global _start\n_start:\n xor %rbp,%rbp\n mov %rsp,%rdi\n and $-16,%rsp\n call cmain\n hlt\n");
