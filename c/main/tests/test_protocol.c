/* test_protocol.c - unit tests for the command parser. */
#include "protocol.h"

#include <assert.h>
#include <stdio.h>
#include <string.h>

static Command parse(const char *line)
{
    Command c;
    protocol_parse(line, &c);
    return c;
}

int main(void)
{
    Command c;

    c = parse("GET user1");
    assert(c.type == CMD_GET && strcmp(c.key, "user1") == 0);

    c = parse("get user1");                       /* case-insensitive */
    assert(c.type == CMD_GET);

    c = parse("SET k hello world");               /* value keeps its spaces */
    assert(c.type == CMD_SET && strcmp(c.key, "k") == 0);
    assert(strcmp(c.value, "hello world") == 0);

    c = parse("DEL k\r");                         /* trailing \r is ignored */
    assert(c.type == CMD_DEL && strcmp(c.key, "k") == 0);

    assert(parse("STATS").type == CMD_STATS);
    assert(parse("DUMP").type == CMD_DUMP);
    assert(parse("SUBSCRIBE").type == CMD_SUBSCRIBE);
    assert(parse("QUIT").type == CMD_QUIT);

    /* every kind of bad input is CMD_BAD with a message, never a crash */
    assert(parse("").type == CMD_BAD);
    assert(parse("   ").type == CMD_BAD);
    assert(parse("FLY away").type == CMD_BAD);
    assert(parse("GET").type == CMD_BAD);
    assert(parse("SET onlykey").type == CMD_BAD);
    assert(parse("GET a b").type == CMD_BAD);
    assert(parse("STATS now").type == CMD_BAD);
    c = parse("xx");
    assert(c.type == CMD_BAD && c.error != NULL);

    char big[2000];
    memset(big, 'k', sizeof big);
    memcpy(big, "GET ", 4);
    big[65 + 4] = '\0';                           /* key of 65 chars */
    assert(parse(big).type == CMD_BAD);

    char line[1400] = "SET k ";
    memset(line + 6, 'v', 1025);
    line[6 + 1025] = '\0';                        /* value of 1025 chars */
    assert(parse(line).type == CMD_BAD);

    memset(big, 'a', sizeof big - 1);             /* absurdly long line */
    big[sizeof big - 1] = '\0';
    assert(parse(big).type == CMD_BAD);

    printf("test_protocol: OK\n");
    return 0;
}
