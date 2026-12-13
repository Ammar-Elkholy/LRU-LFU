/* loadgen.c - sends a repeatable stream of GET requests to one or more daemons.
 *
 *   loadgen --socket PATH [--socket PATH2 ...] [--pattern uniform|zipf|scan|shift]
 *           [--keys N] [--requests N] [--delay-ms N] [--seed N]
 *
 * Every request is sent to EVERY socket, so you can point it at an LRU daemon
 * and an LFU daemon and compare them on exactly the same traffic.
 * The patterns themselves are described in workload.h.
 */
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/socket.h>
#include <sys/un.h>
#include <time.h>
#include <unistd.h>

#include "workload.h"

#define MAX_SOCKETS 4

static int connect_to(const char *path)
{
    struct sockaddr_un addr = { .sun_family = AF_UNIX };
    if (strlen(path) >= sizeof addr.sun_path)
        return -1;
    strcpy(addr.sun_path, path);
    int fd = socket(AF_UNIX, SOCK_STREAM, 0);
    if (fd < 0 || connect(fd, (struct sockaddr *)&addr, sizeof addr) != 0) {
        if (fd >= 0) close(fd);
        return -1;
    }
    return fd;
}

/* Read one line (without the newline) into buf. Returns 0 on success. */
static int read_line(int fd, char *buf, size_t size)
{
    size_t got = 0;
    while (got + 1 < size) {
        char ch;
        if (read(fd, &ch, 1) != 1)
            return -1;
        if (ch == '\n')
            break;
        buf[got++] = ch;
    }
    buf[got] = '\0';
    return 0;
}

static int send_and_read(int fd, const char *line, char *reply, size_t size)
{
    return write(fd, line, strlen(line)) < 0 ? -1 : read_line(fd, reply, size);
}

int main(int argc, char **argv)
{
    const char *paths[MAX_SOCKETS];
    int nsockets = 0;
    Pattern pattern = PAT_ZIPF;
    long keys = 100, requests = 1000, delay_ms = 0;
    uint64_t seed = 42;

    for (int i = 1; i < argc; i++) {
        int has_value = i + 1 < argc;
        if (strcmp(argv[i], "--socket") == 0 && has_value && nsockets < MAX_SOCKETS) paths[nsockets++] = argv[++i];
        else if (strcmp(argv[i], "--pattern") == 0 && has_value) {
            if (pattern_from_name(argv[++i], &pattern) != 0) {
                fprintf(stderr, "unknown pattern: %s\n", argv[i]);
                return 1;
            }
        }
        else if (strcmp(argv[i], "--keys") == 0 && has_value)     keys = atol(argv[++i]);
        else if (strcmp(argv[i], "--requests") == 0 && has_value) requests = atol(argv[++i]);
        else if (strcmp(argv[i], "--delay-ms") == 0 && has_value) delay_ms = atol(argv[++i]);
        else if (strcmp(argv[i], "--seed") == 0 && has_value)     seed = strtoull(argv[++i], NULL, 10);
        else {
            fprintf(stderr, "usage: loadgen --socket PATH [--socket PATH2] [--pattern uniform|zipf|scan|shift]\n"
                            "               [--keys N] [--requests N] [--delay-ms N] [--seed N]\n");
            return 1;
        }
    }
    if (nsockets == 0 || keys < 1 || requests < 0) {
        fprintf(stderr, "need at least one --socket, and --keys >= 1\n");
        return 1;
    }

    int fds[MAX_SOCKETS];
    for (int i = 0; i < nsockets; i++) {
        fds[i] = connect_to(paths[i]);
        if (fds[i] < 0) {
            fprintf(stderr, "cannot connect to %s\n", paths[i]);
            return 1;
        }
    }

    /* For "shift", the hot keys move once, halfway through the run. */
    Workload *work = workload_create(pattern, keys, seed, requests / 2);
    if (!work)
        return 1;

    for (long n = 0; n < requests; n++) {
        char line[64], reply[2048];
        snprintf(line, sizeof line, "GET key%ld\n", workload_next(work));
        for (int i = 0; i < nsockets; i++) {
            if (send_and_read(fds[i], line, reply, sizeof reply) != 0) {
                fprintf(stderr, "lost connection to %s\n", paths[i]);
                return 1;
            }
        }
        if (delay_ms > 0) {
            struct timespec ts = { delay_ms / 1000, (delay_ms % 1000) * 1000000L };
            nanosleep(&ts, NULL);
        }
    }

    for (int i = 0; i < nsockets; i++) {
        char reply[2048];
        if (send_and_read(fds[i], "STATS\n", reply, sizeof reply) == 0)
            printf("%s: %s\n", paths[i], reply);
        close(fds[i]);
    }
    workload_destroy(work);
    return 0;
}
