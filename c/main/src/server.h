/* server.h - the network part of the daemon.
 *
 * A single process and a single thread. It uses poll() to wait on the listening
 * socket and on every connected client at the same time, so many clients can be
 * served without threads and without locks.
 */
#ifndef SERVER_H
#define SERVER_H

#include "cache.h"

typedef struct Server Server;

/* Listen on a Unix domain socket at socket_path, serving `cache`.
 * Returns NULL (and prints why to stderr) on error, e.g. another daemon
 * is already using that socket. The server does not own the cache. */
Server *server_create(const char *socket_path, Cache *cache);

/* Serve clients until server_stop() is called. Returns 0. */
int     server_run(Server *s);

/* Ask server_run to return. Safe to call from a signal handler. */
void    server_stop(Server *s);

/* Ask the server to write a stats line to the log on its next loop. Signal-safe. */
void    server_request_stats_log(Server *s);

/* Close everything and delete the socket file. */
void    server_destroy(Server *s);

#endif
