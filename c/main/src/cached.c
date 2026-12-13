/* cached.c - main() of the caching daemon.
 *
 *   cached [--policy lru|lfu] [--capacity N] [--socket PATH] [--daemon --log FILE]
 *
 * Startup order matters: we build the cache and the server FIRST, so any error
 * (bad capacity, socket in use) is printed to the terminal. Only then do we
 * detach into the background.
 */
#include <signal.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include "cache.h"
#include "daemonize.h"
#include "log.h"
#include "server.h"

static Server *g_server;             /* signal handlers need to reach the server */

static void on_stop_signal(int sig)  { (void)sig; server_stop(g_server); }
static void on_stats_signal(int sig) { (void)sig; server_request_stats_log(g_server); }

static void usage(void)
{
    fprintf(stderr,
        "usage: cached [--policy lru|lfu] [--capacity N] [--socket PATH]\n"
        "              [--daemon --log FILE]\n");
}

int main(int argc, char **argv)
{
    const char *policy = "lru";
    const char *socket_path = "/tmp/cached.sock";
    const char *log_path = NULL;
    long capacity = 5;
    int run_as_daemon = 0;

    for (int i = 1; i < argc; i++) {
        int has_value = i + 1 < argc;
        if (strcmp(argv[i], "--policy") == 0 && has_value)        policy = argv[++i];
        else if (strcmp(argv[i], "--capacity") == 0 && has_value) capacity = atol(argv[++i]);
        else if (strcmp(argv[i], "--socket") == 0 && has_value)   socket_path = argv[++i];
        else if (strcmp(argv[i], "--log") == 0 && has_value)      log_path = argv[++i];
        else if (strcmp(argv[i], "--daemon") == 0)                run_as_daemon = 1;
        else { usage(); return 1; }
    }

    if (capacity < 1) {
        fprintf(stderr, "capacity must be at least 1\n");
        return 1;
    }
    if (run_as_daemon && !log_path) {
        fprintf(stderr, "--daemon needs --log FILE (a daemon has no terminal to print to)\n");
        return 1;
    }

    Cache *cache = cache_create((size_t)capacity, policy);
    if (!cache) {
        fprintf(stderr, "cannot create cache (policy must be lru or lfu)\n");
        return 1;
    }
    g_server = server_create(socket_path, cache);
    if (!g_server) {
        cache_destroy(cache);
        return 1;
    }
    if (log_path && log_open(log_path) != 0) {
        perror("cannot open log file");
        server_destroy(g_server);
        cache_destroy(cache);
        return 1;
    }

    struct sigaction sa = { 0 };
    sa.sa_handler = on_stop_signal;
    sigaction(SIGINT, &sa, NULL);
    sigaction(SIGTERM, &sa, NULL);
    sa.sa_handler = on_stats_signal;
    sigaction(SIGUSR1, &sa, NULL);
    signal(SIGHUP, SIG_IGN);

    if (run_as_daemon && daemonize() != 0) {
        perror("cannot daemonize");
        server_destroy(g_server);
        cache_destroy(cache);
        return 1;
    }

    log_msg("cached started: policy=%s capacity=%ld socket=%s", policy, capacity, socket_path);
    server_run(g_server);
    log_msg("cached stopping");

    server_destroy(g_server);
    cache_destroy(cache);
    return 0;
}
