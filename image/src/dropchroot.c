/* dropchroot ROOT UID GID PROGRAM [ARGS...]
 * Enter ROOT as root, then give up root for good (no supplementary groups, gid, uid) and exec PROGRAM.
 * Used by /data/legacy/legacy.sh so that the stock Withings daemons do not run as root:
 * root inside a chroot is not contained; an unprivileged uid is. */
#include <grp.h>
#include <stdio.h>
#include <stdlib.h>
#include <unistd.h>

int main(int argc, char **argv) {
	if (argc < 5) { fprintf(stderr, "usage: dropchroot ROOT UID GID PROGRAM [ARGS...]\n"); return 2; }
	uid_t uid = (uid_t)strtoul(argv[2], NULL, 10);
	gid_t gid = (gid_t)strtoul(argv[3], NULL, 10);
	if (uid == 0 || gid == 0) { fprintf(stderr, "dropchroot: refusing uid/gid 0\n"); return 2; }
	if (chroot(argv[1]) != 0 || chdir("/") != 0) { perror("dropchroot: chroot"); return 1; }
	if (setgroups(0, NULL) != 0 || setgid(gid) != 0 || setuid(uid) != 0) { perror("dropchroot: drop"); return 1; }
	if (setuid(0) == 0 || getuid() != uid || geteuid() != uid) { fprintf(stderr, "dropchroot: still privileged\n"); return 1; }
	execv(argv[4], argv + 4);
	perror("dropchroot: exec");
	return 127;
}
