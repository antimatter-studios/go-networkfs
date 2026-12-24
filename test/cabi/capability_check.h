// The checks of the optional capabilities more than one per-driver archive
// exports: transport counters, atomic replacement and thumbnails (#211).
//
// Include it after the archive's own header, which declares ByteSlice. Each
// harness hands over its own exports by name, so an archive without one does
// not link.
//
// capability_check_unmounted and capability_check_mounted make one check each
// whatever the archive exports, so the harnesses that are one file with a
// prefix substituted keep one floor. Each part that fails says which it was.

#ifndef NETWORKFS_CAPABILITY_CHECK_H
#define NETWORKFS_CAPABILITY_CHECK_H

#include <stdio.h>
#include <stdlib.h>
#include <string.h>

typedef void (*capability_check_fn)(int cond, const char *what);
typedef void (*capability_free_fn)(char *ptr);
typedef int (*rename_over_fn)(int id, char *from, char *to, char **err);
typedef int (*writefile_fn)(int id, char *path, ByteSlice data);
typedef int (*openfile_fn)(int id, char *path, ByteSlice *out);

// An archive's exports. Every archive has the first two; a capability its
// driver does not implement is NULL.
typedef struct {
    int (*get_stats)(int id, char **json);
    capability_free_fn release;
    int (*checksum)(int id, char *path, char *algorithm, char **hash, char **err);
    int (*get_thumbnail)(int id, char *path, int size, ByteSlice *out, char **err);
    // What the mock API answers for a 64 pixel thumbnail of the harness's file.
    // It names the size bucket the driver asked for.
    const char *thumbnail;
} capability_abi;

#define STATS_ZERO "{\"bytes_read\":0,\"bytes_written\":0,\"ops_read\":0,\"ops_written\":0}"

static inline int capability_part(int cond, const char *what) {
    if (!cond) fprintf(stderr, "FAIL: %s\n", what);
    return cond;
}

static inline unsigned long long stats_counter(const char *json, const char *key) {
    char pattern[64];
    snprintf(pattern, sizeof pattern, "\"%s\":", key);
    const char *at = strstr(json, pattern);
    return at ? strtoull(at + strlen(pattern), NULL, 10) : 0;
}

// get_thumbnail fails with code, a message and no buffer.
static inline int thumbnail_fails(const capability_abi *abi, int id, char *path, int code) {
    static char sentinel;
    ByteSlice out;
    out.data = &sentinel;
    out.len = 7;
    char *err = NULL;
    int rc = abi->get_thumbnail(id, path, 64, &out, &err);
    int ok = rc == code && err != NULL && out.data == NULL && out.len == 0;
    if (err) abi->release(err);
    if (out.data && out.data != &sentinel) abi->release(out.data);
    return ok;
}

// 1 check. An ID that is not mounted has counted nothing, which is no error;
// every other export refuses it and says why.
static inline void capability_check_unmounted(const capability_abi *abi, int id, capability_check_fn check) {
    char *json = NULL;
    int rc = abi->get_stats(id, &json);
    int ok = capability_part(rc == 0 && json != NULL && strcmp(json, STATS_ZERO) == 0,
                             "get_stats of an unmounted ID returns 0 and zero counters");
    if (json) abi->release(json);

    if (abi->checksum) {
        char *hash = NULL;
        char *err = NULL;
        rc = abi->checksum(id, "/p", "MD5", &hash, &err);
        ok &= capability_part(rc != 0 && hash == NULL && err != NULL,
                              "checksum while unmounted fails with a message and no hash");
        if (hash) abi->release(hash);
        if (err) abi->release(err);
    }
    if (abi->get_thumbnail) {
        ok &= capability_part(thumbnail_fails(abi, id, "/p", 1),
                              "get_thumbnail while unmounted returns 1, a message and no buffer");
    }
    check(ok, "the optional exports of an unmounted ID");
}

// 1 check, on a mount that has already moved data both ways. path is a file
// there.
static inline void capability_check_mounted(const capability_abi *abi, int id, char *path, capability_check_fn check) {
    char *json = NULL;
    int rc = abi->get_stats(id, &json);
    int ok = capability_part(rc == 0 && json != NULL && stats_counter(json, "bytes_read") > 0 &&
                                 stats_counter(json, "bytes_written") > 0 && stats_counter(json, "ops_read") > 0 &&
                                 stats_counter(json, "ops_written") > 0,
                             "get_stats counts what the mount transferred");
    if (json) abi->release(json);

    if (abi->get_thumbnail) {
        ByteSlice out;
        out.data = NULL;
        out.len = 0;
        char *err = NULL;
        rc = abi->get_thumbnail(id, path, 64, &out, &err);
        ok &= capability_part(rc == 0 && err == NULL && out.data != NULL && out.len == strlen(abi->thumbnail) &&
                                  memcmp(out.data, abi->thumbnail, out.len) == 0,
                              "get_thumbnail returns the provider's thumbnail at the size asked for");
        if (err) abi->release(err);
        if (out.data) abi->release(out.data);
        ok &= capability_part(thumbnail_fails(abi, id, "/cabi-no-such-file.jpg", 3),
                              "get_thumbnail of a missing file returns 3, a message and no buffer");
    }
    check(ok, "the optional exports of a mount");
}

// 1 check.
static inline void rename_over_check_unmounted(rename_over_fn rename_over, capability_free_fn release, int id,
                                               capability_check_fn check) {
    char *err = NULL;
    check(rename_over(id, "/a", "/b", &err) == 1 && err != NULL,
          "rename_over while unmounted returns 1 and a message");
    if (err) release(err);
}

// 6 checks. It leaves the file at to, for the caller to remove.
static inline void rename_over_check_mounted(rename_over_fn rename_over, writefile_fn writefile, openfile_fn openfile,
                                             capability_free_fn release, int id, char *from, char *to,
                                             capability_check_fn check) {
    ByteSlice data, out;
    data.data = "the replacement";
    data.len = 15;
    check(writefile(id, from, data) == 0, "writefile of the rename_over source succeeds");
    data.data = "old";
    data.len = 3;
    check(writefile(id, to, data) == 0, "writefile of the rename_over target succeeds");

    char *err = NULL;
    check(rename_over(id, from, to, &err) == 0 && err == NULL, "rename_over replaces an existing target");
    if (err) release(err);

    out.data = NULL;
    out.len = 0;
    check(openfile(id, to, &out) == 0 && out.len == 15 && out.data != NULL &&
              memcmp(out.data, "the replacement", 15) == 0,
          "the target holds the source's contents after rename_over");
    if (out.data) release(out.data);
    out.data = NULL;
    out.len = 0;
    check(openfile(id, from, &out) != 0, "the source is gone after rename_over");
    if (out.data) release(out.data);

    err = NULL;
    check(rename_over(id, from, to, &err) == 1 && err != NULL,
          "rename_over of a missing source returns 1 and a message");
    if (err) release(err);
}

#endif
