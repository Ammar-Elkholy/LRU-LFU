/* protocol.c - turns one line of text into a Command. */
#include "protocol.h"

#include <ctype.h>
#include <string.h>
#include <strings.h>

static void bad(Command *out, const char *why)
{
    out->type = CMD_BAD;
    out->error = why;
}

/* Skip spaces/tabs. */
static const char *skip_spaces(const char *s)
{
    while (*s == ' ' || *s == '\t')
        s++;
    return s;
}

/* Length of the word starting at s (up to the next space/tab/end). */
static size_t word_len(const char *s)
{
    size_t n = 0;
    while (s[n] && s[n] != ' ' && s[n] != '\t')
        n++;
    return n;
}

/* Does the word at s (length n) equal verb, ignoring case? */
static int word_is(const char *s, size_t n, const char *verb)
{
    return strlen(verb) == n && strncasecmp(s, verb, n) == 0;
}

void protocol_parse(const char *line, Command *out)
{
    memset(out, 0, sizeof *out);
    out->type = CMD_BAD;

    /* Ignore trailing whitespace (including a stray '\r'). */
    size_t len = strlen(line);
    while (len > 0 && isspace((unsigned char)line[len - 1]))
        len--;

    const char *p = skip_spaces(line);
    if (p >= line + len) {
        bad(out, "empty command");
        return;
    }

    /* Work on a trimmed private copy so the rest of the code can use strlen. */
    char buf[MAX_KEY_LEN + MAX_VALUE_LEN + 64];
    size_t avail = (size_t)(line + len - p);
    if (avail >= sizeof buf) {
        bad(out, "line too long");
        return;
    }
    memcpy(buf, p, avail);
    buf[avail] = '\0';

    const char *verb = buf;
    size_t verb_len = word_len(verb);
    const char *rest = skip_spaces(verb + verb_len);   /* everything after the verb */

    /* Commands with no arguments. */
    if (word_is(verb, verb_len, "STATS") || word_is(verb, verb_len, "DUMP") ||
        word_is(verb, verb_len, "SUBSCRIBE") || word_is(verb, verb_len, "QUIT")) {
        if (*rest) {
            bad(out, "this command takes no arguments");
            return;
        }
        if (word_is(verb, verb_len, "STATS"))          out->type = CMD_STATS;
        else if (word_is(verb, verb_len, "DUMP"))      out->type = CMD_DUMP;
        else if (word_is(verb, verb_len, "SUBSCRIBE")) out->type = CMD_SUBSCRIBE;
        else                                           out->type = CMD_QUIT;
        return;
    }

    /* Commands that need a key: GET, SET, DEL. */
    CmdType type;
    if (word_is(verb, verb_len, "GET"))      type = CMD_GET;
    else if (word_is(verb, verb_len, "SET")) type = CMD_SET;
    else if (word_is(verb, verb_len, "DEL")) type = CMD_DEL;
    else {
        bad(out, "unknown command");
        return;
    }

    if (!*rest) {
        bad(out, "missing key");
        return;
    }
    size_t key_len = word_len(rest);
    if (key_len > MAX_KEY_LEN) {
        bad(out, "key too long (max 64)");
        return;
    }
    memcpy(out->key, rest, key_len);
    out->key[key_len] = '\0';

    const char *value = skip_spaces(rest + key_len);
    if (type == CMD_SET) {
        if (!*value) {
            bad(out, "missing value");
            return;
        }
        if (strlen(value) > MAX_VALUE_LEN) {
            bad(out, "value too long (max 1024)");
            return;
        }
        strcpy(out->value, value);
    } else if (*value) {
        bad(out, "too many arguments");
        return;
    }
    out->type = type;
}
