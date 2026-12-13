/* daemonize.c - the classic "become a daemon" recipe.
 *
 *   1. fork()   - the parent exits, so the shell gets its prompt back.
 *   2. setsid() - start a new session: we no longer belong to the terminal,
 *                 so closing it (or Ctrl-C) cannot reach us.
 *   3. point stdin/stdout/stderr at /dev/null (log lines go to the log file).
 *
 * We do NOT chdir("/") like textbook daemons, so relative paths such as
 * --socket ./cached.sock keep meaning what the user typed.
 */
#include "daemonize.h"

#include <fcntl.h>
#include <stdlib.h>
#include <unistd.h>

int daemonize(void)
{
    pid_t pid = fork();
    if (pid < 0)
        return -1;
    if (pid > 0)
        _exit(0);                    /* parent: leave without running cleanup code */

    if (setsid() < 0)
        return -1;

    int devnull = open("/dev/null", O_RDWR);
    if (devnull < 0)
        return -1;
    dup2(devnull, STDIN_FILENO);
    dup2(devnull, STDOUT_FILENO);
    dup2(devnull, STDERR_FILENO);
    if (devnull > STDERR_FILENO)
        close(devnull);
    return 0;
}
