/* bindlocal.so: LD_PRELOAD shim for the stock wppBridged (Withings Aura, firmware 1301, uClibc, ARM EABI).
 * wppBridged (via libwithings.so) listens on 0.0.0.0:7685, a hard-coded LAN port that relays to
 * /tmp/wpp_stream.sock. auraOS does not use that path, so this shim rewrites an IPv4 bind() to port 7685
 * into 127.0.0.1:7685. Every other bind() passes through unchanged. Freestanding: raw ARM EABI syscall,
 * no libc symbols except __errno_location, so it does not depend on the libc version. */
extern int *__errno_location(void);

static long sys_bind(long fd, long addr, long len)
{
	register long r0 __asm__("r0") = fd;
	register long r1 __asm__("r1") = addr;
	register long r2 __asm__("r2") = len;
	register long r7 __asm__("r7") = 282; /* __NR_bind, ARM EABI */
	__asm__ volatile("svc 0" : "+r"(r0) : "r"(r1), "r"(r2), "r"(r7) : "memory");
	return r0;
}

int bind(int fd, const void *addr, unsigned int len)
{
	const unsigned char *s = addr;
	unsigned char c[16];
	if (s && len >= 16 && s[0] == 2 && s[1] == 0 && s[2] == 0x1E && s[3] == 0x05) { /* AF_INET, port 7685 */
		int i;
		for (i = 0; i < 16; i++)
			c[i] = s[i];
		c[4] = 127; c[5] = 0; c[6] = 0; c[7] = 1;
		addr = c;
	}
	long r = sys_bind(fd, (long)addr, len);
	if (r < 0 && r > -4096) {
		*__errno_location() = (int)-r;
		return -1;
	}
	return (int)r;
}
