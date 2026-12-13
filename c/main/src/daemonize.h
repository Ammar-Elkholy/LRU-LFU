/* daemonize.h - turn the running process into a background daemon. */
#ifndef DAEMONIZE_H
#define DAEMONIZE_H

/* Detach from the terminal. After this returns 0 we are the background copy;
 * the original process has already exited. Returns -1 on error (still in the
 * foreground, nothing changed). */
int daemonize(void);

#endif
