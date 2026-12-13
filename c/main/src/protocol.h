/* protocol.h - the text protocol spoken between clients and the daemon.
 *
 * One command per line:
 *   GET key | SET key value | DEL key | STATS | DUMP | SUBSCRIBE | QUIT
 * Verbs are case-insensitive. Keys have no spaces; the value is the rest of
 * the line (so it may contain spaces).
 */
#ifndef PROTOCOL_H
#define PROTOCOL_H

#define MAX_KEY_LEN   64
#define MAX_VALUE_LEN 1024

typedef enum {
    CMD_GET, CMD_SET, CMD_DEL, CMD_STATS, CMD_DUMP, CMD_SUBSCRIBE, CMD_QUIT,
    CMD_BAD                          /* could not understand the line; see .error */
} CmdType;

typedef struct {
    CmdType     type;
    char        key[MAX_KEY_LEN + 1];
    char        value[MAX_VALUE_LEN + 1];
    const char *error;               /* set only when type == CMD_BAD */
} Command;

/* Parse one line (without the newline). Never crashes, whatever the input. */
void protocol_parse(const char *line, Command *out);

#endif
