/* cachectl.c - command-line client for the daemon.
 *
 *   cachectl [--socket PATH] get KEY | set KEY VALUE | del KEY | stats | dump
 *
 * It joins its arguments into one line, sends it, prints the one-line reply.
 * Exit status: 0 on success, 1 if the daemon answered ERR or is unreachable.
 */
#include <stdio.h>
#include <string.h>
#include <sys/socket.h>
#include <sys/un.h>
#include <unistd.h>

int main(int argc, char **argv)
{
    const char *socket_path = "/tmp/cached.sock";
    int first = 1;

    if (argc >= 3 && strcmp(argv[1], "--socket") == 0) {
        socket_path = argv[2];
        first = 3;
    }
    if (first >= argc) {
        fprintf(stderr, "usage: cachectl [--socket PATH] get KEY | set KEY VALUE | del KEY | stats | dump\n");
        return 1;
    }

    /* Build "WORD WORD WORD\n" from the remaining arguments. */
    char line[2048];
    size_t len = 0;
    for (int i = first; i < argc; i++) {
        size_t need = strlen(argv[i]) + 2;           /* word + space/newline */
        if (len + need >= sizeof line) {
            fprintf(stderr, "command too long\n");
            return 1;
        }
        len += (size_t)snprintf(line + len, sizeof line - len, "%s%s", i > first ? " " : "", argv[i]);
    }
    line[len++] = '\n';

    struct sockaddr_un addr = { .sun_family = AF_UNIX };
    if (strlen(socket_path) >= sizeof addr.sun_path) {
        fprintf(stderr, "socket path too long\n");
        return 1;
    }
    strcpy(addr.sun_path, socket_path);

    int fd = socket(AF_UNIX, SOCK_STREAM, 0);
    if (fd < 0 || connect(fd, (struct sockaddr *)&addr, sizeof addr) != 0) {
        fprintf(stderr, "cannot connect to %s (is cached running?)\n", socket_path);
        return 1;
    }
    if (write(fd, line, len) != (ssize_t)len) {
        perror("write");
        return 1;
    }

    /* Read until the reply's newline. */
    char reply[8192];
    size_t got = 0;
    while (got < sizeof reply - 1) {
        ssize_t n = read(fd, reply + got, sizeof reply - 1 - got);
        if (n <= 0)
            break;
        got += (size_t)n;
        if (memchr(reply, '\n', got))
            break;
    }
    reply[got] = '\0';
    close(fd);

    fputs(reply, stdout);
    if (got == 0 || reply[got - 1] != '\n')
        putchar('\n');
    return strncmp(reply, "ERR", 3) == 0 ? 1 : 0;
}
