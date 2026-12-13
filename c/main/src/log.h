/* log.h - tiny timestamped logger. Writes to stdout until log_open() is called. */
#ifndef LOG_H
#define LOG_H

/* Send future log lines to this file (appended). Returns 0 on success, -1 on error. */
int  log_open(const char *path);

/* printf-style; adds "[YYYY-MM-DD HH:MM:SS] " in front and a newline at the end. */
void log_msg(const char *fmt, ...) __attribute__((format(printf, 1, 2)));

#endif
