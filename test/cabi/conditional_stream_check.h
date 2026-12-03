// The conditional streaming uploads, checked through the two archives that
// mount WebDAV. Header-only and static, like stream_check.h, which it follows.

#ifndef NETWORKFS_CONDITIONAL_STREAM_CHECK_H
#define NETWORKFS_CONDITIONAL_STREAM_CHECK_H

#include "stream_check.h"

typedef struct {
    int (*open_write_if)(int, char *, char *, int64_t *, char **);
    int (*commit_if)(int64_t, char **, char **);
} conditional_abi;

#define NETWORKFS_CONDITIONAL_ABI(p) {p##_open_write_if, p##_commit_if}

// Uploads text through a conditional transfer at revision, returning the
// commit's status, or the open's when it did not open. *created is the
// revision the commit returned, which the caller frees.
static int conditional_save(const stream_abi *abi, const conditional_abi *cond, int mount,
                            const char *path, const char *text, const char *revision, char **created) {
    char *err = NULL;
    int64_t handle = 0;
    int rc = cond->open_write_if(mount, (char *)path, (char *)revision, &handle, &err);
    stream_forget(abi, &err);
    if (rc != 0) return rc;
    if (abi->write(handle, (char *)text, strlen(text), &err) != 0) {
        stream_forget(abi, &err);
        abi->abort_transfer(handle, NULL);
        return 1;
    }
    rc = cond->commit_if(handle, created, &err);
    // A conflict is what some checks ask for, and the suite's output is
    // budgeted: only another failure's message is printed.
    if (rc == 2 && err) {
        abi->free_string(err);
        err = NULL;
    }
    stream_forget(abi, &err);
    return rc;
}

// Whether path holds exactly text, read back through a streaming download.
static int stream_holds(const stream_abi *abi, int mount, const char *path, const char *text) {
    char buf[256];
    int64_t handle = 0;
    if (abi->open_read(mount, (char *)path, &handle, NULL) != 0) return 0;
    size_t at = 0, n = 0;
    int rc = 0;
    while (at < sizeof buf && (rc = abi->read(handle, buf + at, sizeof buf - at, &n, NULL)) == 0) at += n;
    abi->close_transfer(handle, NULL);
    return rc == 2 && at == strlen(text) && memcmp(buf, text, at) == 0;
}

// One check that needs no mount.
static void conditional_check_unmounted(const conditional_abi *cond, stream_check_fn check) {
    int64_t handle = 7;
    check(cond->open_write_if(99, (char *)"/nope", NULL, &handle, NULL) == 1 && handle == 0,
          "open_write_if while unmounted fails");
}

// Seven checks with two mounts, a and b, as two clients of one WebDAV server.
// path must not exist beforehand.
static void conditional_check_mounted(const stream_abi *abi, const conditional_abi *cond, int a, int b,
                                      const char *path, stream_check_fn check) {
    char *created = NULL, *next = NULL, *refused = (char *)"sentinel";
    check(conditional_save(abi, cond, a, path, "created", NULL, &created) == 0 && created && created[0],
          "a streamed create returns the revision it created");
    check(conditional_save(abi, cond, a, path, "saved", created, &next) == 0 && next && next[0] &&
              stream_holds(abi, b, path, "saved"),
          "a streamed save at that revision is written and returns the next one");

    int64_t handle = 0;
    int overwritten = abi->open_write(b, (char *)path, &handle, NULL) == 0 &&
                      abi->write(handle, (char *)"client B", 8, NULL) == 0 && abi->commit(handle, NULL) == 0;
    check(overwritten && conditional_save(abi, cond, a, path, "stale", next, &refused) == 2 && refused == NULL,
          "a streamed save at a stale revision returns 2 and no revision");
    check(stream_holds(abi, a, path, "client B"), "the refused streamed save left the file alone");
    check(conditional_save(abi, cond, a, path, "clobber", "", NULL) == 2 &&
              stream_holds(abi, a, path, "client B"),
          "a streamed create over a file returns 2 and leaves it");

    handle = 0;
    int refusal = abi->open_write(a, (char *)path, &handle, NULL) == 0 ? cond->commit_if(handle, NULL, NULL) : 0;
    check(refusal == 1 && abi->abort_transfer(handle, NULL) == 0,
          "commit_if refuses an unconditional upload and leaves it open");

    handle = 0;
    int opened = cond->open_write_if(a, (char *)path, (char *)"", &handle, NULL) == 0 &&
                 abi->write(handle, (char *)"dropped", 7, NULL) == 0;
    check(opened && abi->abort_transfer(handle, NULL) == 0 && stream_holds(abi, a, path, "client B"),
          "an aborted conditional upload leaves the file alone");

    if (created) abi->free_string(created);
    if (next) abi->free_string(next);
}

#endif
