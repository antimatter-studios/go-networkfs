// The checks of an archive's _mount_secrets export that need its generated
// header: that a consumer's own arrays fit the declared types, and that what
// is refused is refused with a message the consumer can free. No server.

#ifndef SECRETS_CHECK_H
#define SECRETS_CHECK_H

#include <string.h>

// MOUNT is the export's name with its mount id, and its driver type if it
// takes one, already in place: a macro over (config, keys, values, count, err).
#define SECRETS_CHECK(MOUNT, FREE)                                           \
    do {                                                                     \
        char key[] = "pass";                                                 \
        char value[] = "placeholder-value";                                  \
        char *keys[] = {key};                                                \
        char *values[] = {value};                                            \
        char *err = NULL;                                                    \
        check(MOUNT("{\"pass\":\"x\"}", keys, values, 1, &err) == -1,        \
              "a secret that is also in the config is refused with -1");     \
        check(err != NULL && strstr(err, value) == NULL,                     \
              "the refusal has a message, without the secret");              \
        if (err) { FREE(err); err = NULL; }                                  \
        check(MOUNT("{}", keys, NULL, 1, &err) == -1,                        \
              "secrets without values are refused with -1");                 \
        if (err) { FREE(err); err = NULL; }                                  \
        check(strcmp(value, "placeholder-value") == 0,                       \
              "the caller's buffer is the caller's to wipe");                \
    } while (0)

#endif
