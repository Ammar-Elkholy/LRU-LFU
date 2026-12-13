/* log.c - tiny timestamped logger. */
#include "log.h"

#include <stdarg.h>
#include <stdio.h>
#include <time.h>

static FILE *g_out = NULL;          /* NULL means "use stdout" */

int log_open(const char *path)
{
    FILE *f = fopen(path, "a");
    if (!f)
        return -1;
    g_out = f;
    return 0;
}

void log_msg(const char *fmt, ...)
{
    FILE *out = g_out ? g_out : stdout;

    time_t now = time(NULL);
    struct tm tm_now;
    localtime_r(&now, &tm_now);
    char stamp[32];
    strftime(stamp, sizeof stamp, "%Y-%m-%d %H:%M:%S", &tm_now);

    fprintf(out, "[%s] ", stamp);
    va_list args;
    va_start(args, fmt);
    vfprintf(out, fmt, args);
    va_end(args);
    fputc('\n', out);
    fflush(out);                    /* so the line is on disk even if we crash */
}
