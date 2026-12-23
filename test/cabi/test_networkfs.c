// A consumer's-eye test of libnetworkfs.a.
//
// Every test elsewhere in this repository calls the Go code from Go. Nothing
// exercised the artifact that actually ships: the archive, its generated
// header, and the C entry points a consumer links against. This does, by being
// an ordinary C program that includes the header and links the archive.
//
// It reaches three functions no Go test can. networkfs_openfile,
// networkfs_writefile and setOutBytes take a ByteSlice or a size_t, and a Go
// test file may not `import "C"`, so it cannot name either type. In C they are
// ordinary arguments.
//
// It also checks things a Go test structurally cannot see: that the header
// matches the implementation, that every symbol was exported, and that the
// archive links at all.

#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#ifndef __linux__
#include <sys/resource.h>
#endif

#include "libnetworkfs.h"
#include "secrets_check.h"
#include "http_fixture.h"
#include "leak_check.h"
#include "revision.h"
#include "conditional_stream_check.h"

static int failures = 0;
static int checks = 0;

// THE FLOORS, AND WHY A HARNESS THAT RAN NOTHING HAS TO FAIL.
//
// main returned `failures == 0 ? 0 : 1`, so `checks` was printed and never
// asserted on: a harness that executed forty checks and a harness that
// executed none exited identically, and so did one that stopped a third of
// the way through. Only a count can tell those apart. Issue #6.
//
// TWO NUMBERS, because a skip is right on a laptop with no servers up and
// wrong in the job whose whole reason for existing is that the servers are
// there. Without CABI_CONFIG the mounted round trip does not run and 49
// checks is the honest total; with it, all 81 must.
//
// EQUALITY, NOT "AT LEAST". A check added without moving the number is an
// unreviewed change to what this file claims to prove, and it is exactly as
// interesting as one removed. Raise it in the same commit that adds the check.
#define EXPECTED_CHECKS_OFFLINE 95
#define EXPECTED_CHECKS_MOUNTED 221

static void check(int cond, const char *what) {
    checks++;
    if (!cond) {
        failures++;
        fprintf(stderr, "FAIL: %s\n", what);
    }
}

// ---------------------------------------------------------------------------

static void test_version(void) {
    char *v = networkfs_version();
    check(v != NULL, "version returns a string");
    if (v) {
        check(strlen(v) > 0, "version is not empty");
        networkfs_free(v);
    }
}

static void test_free_tolerates_null(void) {
    networkfs_free(NULL);
    check(1, "free(NULL) does not crash");
}

// The archive links every driver, so the registry must report them all. This
// is the failure the unified archive exists to prevent and one no per-driver
// test can see.
static void test_drivers_are_all_linked(void) {
    char *out = NULL;
    int rc = networkfs_drivers(&out);

    check(rc == 0, "drivers returns 0");
    check(out != NULL, "drivers writes a result");
    if (!out) return;

    // The payload is a JSON array of ints; count the commas rather than
    // parsing, since a JSON parser is not the thing under test.
    int commas = 0;
    for (const char *p = out; *p; p++) {
        if (*p == ',') commas++;
    }
    check(commas + 1 >= 8, "all eight drivers are linked in");
    networkfs_free(out);
}

// The three mount failures are told apart by return code, and a consumer
// branches on them.
static void test_mount_failure_codes(void) {
    char *err = NULL;

    check(networkfs_mount(1, 3, "{not json", &err) == -1, "malformed JSON returns -1");
    check(err != NULL, "malformed JSON writes an error message");
    if (err) { networkfs_free(err); err = NULL; }

    check(networkfs_mount(1, 999, "{}", &err) == 1, "unknown driver type returns 1");
    check(err != NULL, "unknown driver type writes an error message");
    if (err) {
        check(strstr(err, "999") != NULL, "the message names the driver type");
        networkfs_free(err);
        err = NULL;
    }

    check(networkfs_mount(1, 3, "{\"host\":\"\"}", &err) == 2, "a refused config returns 2");
    check(err != NULL, "a refused config writes an error message");
    if (err) { networkfs_free(err); err = NULL; }
}

// Reachable only from C: ByteSlice cannot be named in a Go test file.
static void test_openfile_on_unknown_mount(void) {
    ByteSlice out;
    out.data = NULL;
    out.len = 0;

    int rc = networkfs_openfile(4242, "/nope", &out);

    check(rc != 0, "openfile on an unknown mount fails");
    check(out.data == NULL, "a failed openfile leaves no buffer to free");
    check(out.len == 0, "a failed openfile reports zero length");
    if (out.data) networkfs_free(out.data);
}

// Also reachable only from C.
static void test_writefile_on_unknown_mount(void) {
    const char *payload = "some bytes";
    ByteSlice data;
    data.data = (char *)payload;
    data.len = strlen(payload);

    check(networkfs_writefile(4242, "/nope", data) != 0,
          "writefile on an unknown mount fails");

    // A zero-length slice must be handled rather than dereferenced.
    ByteSlice empty;
    empty.data = NULL;
    empty.len = 0;
    check(networkfs_writefile(4242, "/nope", empty) != 0,
          "writefile with an empty slice fails cleanly");
}

static void test_operations_on_unknown_mount(void) {
    char *out = NULL;

    check(networkfs_stat(4242, "/p", &out) != 0, "stat on an unknown mount fails");
    if (out) {
        check(strstr(out, "mount") != NULL, "stat says the mount is missing");
        networkfs_free(out);
        out = NULL;
    }

    check(networkfs_listdir(4242, "/p", &out) != 0, "listdir on an unknown mount fails");
    if (out) { networkfs_free(out); out = NULL; }

    check(networkfs_mkdir(4242, "/p") != 0, "mkdir on an unknown mount fails");
    check(networkfs_remove(4242, "/p") != 0, "remove on an unknown mount fails");
    check(networkfs_rename(4242, "/a", "/b") != 0, "rename on an unknown mount fails");

    ByteSlice data;
    data.data = "x";
    data.len = 1;
    check(networkfs_writefile_if(4242, "/p", data, "\"r\"") == 1, "writefile_if on an unknown mount returns 1");
    check(networkfs_remove_if(4242, "/p", "\"r\"") == 1, "remove_if on an unknown mount returns 1");
    check(networkfs_rename_if(4242, "/a", "/b", "\"r\"", NULL) == 1, "rename_if on an unknown mount returns 1");
    char *new_revision = (char *)"sentinel";
    check(networkfs_writefile_if_revision(4242, "/p", data, "\"r\"", &new_revision) == 1 && new_revision == NULL,
          "writefile_if_revision on an unknown mount returns 1 and no revision");
    check(networkfs_writefile_if_revision(4242, "/p", data, "\"r\"", NULL) == 1,
          "writefile_if_revision takes a NULL revision out-pointer");

    char *target = NULL;
    char *err = NULL;
    check(networkfs_readlink(4242, "/p", &target, &err) != 0, "readlink on an unknown mount fails");
    check(target == NULL, "a failed readlink returns no target");
    if (err) { networkfs_free(err); err = NULL; }
    check(networkfs_symlink(4242, "/a", "/b", &err) != 0, "symlink on an unknown mount fails");
    if (err) { networkfs_free(err); err = NULL; }

    char *stats = NULL;
    check(networkfs_statfs(4242, "/p", &stats) != 0, "statfs on an unknown mount fails");
    check(stats != NULL && strstr(stats, "mount") != NULL, "statfs names the missing mount");
    if (stats) { networkfs_free(stats); stats = NULL; }

    char *hash = (char *)"sentinel";
    char *checksum_err = NULL;
    check(networkfs_checksum(4242, "/p", "MD5", &hash, &checksum_err) != 0,
          "checksum on an unknown mount fails");
    check(hash == NULL, "a failed checksum returns no hash");
    check(checksum_err != NULL && strstr(checksum_err, "mount") != NULL,
          "checksum names the missing mount");
    if (checksum_err) { networkfs_free(checksum_err); checksum_err = NULL; }

    char *rename_over_err = NULL;
    check(networkfs_rename_over(4242, "/a", "/b", &rename_over_err) != 0,
          "rename_over on an unknown mount fails");
    check(rename_over_err != NULL && strstr(rename_over_err, "mount") != NULL,
          "rename_over names the missing mount");
    if (rename_over_err) { networkfs_free(rename_over_err); rename_over_err = NULL; }

    check(networkfs_unmount(4242) != 0, "unmount of an unknown mount fails");
}

// NULL for a string out-pointer means the caller does not want the string. The
// documented code still comes back, and the process survives (#248).
static void test_null_out_pointers(void) {
    check(networkfs_mount(4242, 3, "{not json", NULL) == -1, "mount of malformed JSON takes a NULL error pointer");
    check(networkfs_mount(4242, 999, "{}", NULL) == 1, "mount of an unknown driver type takes a NULL error pointer");
    check(networkfs_mount(4242, 3, "{\"host\":\"\"}", NULL) == 2, "mount of a refused config takes a NULL error pointer");
    check(networkfs_stat(4242, "/p", NULL) == 1, "a failed stat takes a NULL out-pointer");
    check(networkfs_listdir(4242, "/p", NULL) == 1, "a failed listdir takes a NULL out-pointer");

    char *target = NULL;
    check(networkfs_readlink(4242, "/p", &target, NULL) == 1, "a failed readlink takes a NULL error pointer");
    check(networkfs_symlink(4242, "target", "/p", NULL) == 1, "a failed symlink takes a NULL error pointer");
    check(networkfs_statfs(4242, "/", NULL) == 1, "a failed statfs takes a NULL out-pointer");

    char *hash = NULL;
    check(networkfs_checksum(4242, "/p", "MD5", &hash, NULL) == 1, "a failed checksum takes a NULL error pointer");
    check(networkfs_rename_over(4242, "/a", "/b", NULL) == 1, "a failed rename_over takes a NULL error pointer");

    ByteSlice thumbnail = {NULL, 0};
    check(networkfs_get_thumbnail(4242, "/p", 64, &thumbnail, NULL) == 1, "a failed get_thumbnail takes a NULL error pointer");

    check(networkfs_drivers(NULL) == 0, "drivers takes a NULL out-pointer");
    check(networkfs_get_stats(4242, NULL) == 0, "get_stats takes a NULL out-pointer");
}

// Mounts the in-process HTTP fixture as a WebDAV mount (driver type 5).
static int mount_fixture(int mount_id, const char *config) {
    char *err = NULL;
    int rc = networkfs_mount(mount_id, 5 /* WebDAV */, (char *)config, &err);
    if (err) networkfs_free(err);
    return rc;
}

// A download is all of the file or a failure, never a successful prefix (#64).
//
// The fixture promises ten bytes and sends three before closing the
// connection. The export must report the failure, and a failed openfile hands
// back no buffer: out.data is NULL and out.len is zero whatever they held
// before, so the caller has nothing to free. A whole file and an empty file
// still read back.
static void test_download_fidelity(void) {
    static char sentinel;
    ByteSlice out;

    out.data = &sentinel;
    out.len = 99;
    check(networkfs_openfile(9998, "/nope", &out) != 0, "openfile on an unknown mount fails");
    check(out.data == NULL && out.len == 0, "a failed openfile clears the caller's buffer and length");

    static http_fixture fx;
    if (fixture_start(&fx) != 0) {
        check(0, "the HTTP fixture starts");
        return;
    }
    fixture_put(&fx, "/truncated", "0123456789", 10, 1, 3);
    fixture_put(&fx, "/whole", "hello", 5, 0, 0);
    fixture_put(&fx, "/empty", "", 0, 0, 0);

    const int id = 7;
    char cfg[256];
    fixture_config(&fx, cfg, sizeof cfg);
    if (mount_fixture(id, cfg) != 0) {
        check(0, "mount the HTTP fixture");
        return;
    }
    check(1, "mount the HTTP fixture");

    out.data = &sentinel;
    out.len = 99;
    check(networkfs_openfile(id, "/truncated", &out) != 0, "a download cut short of its Content-Length fails");
    check(out.data == NULL && out.len == 0, "a truncated download hands back no buffer");
    if (out.data && out.data != &sentinel) networkfs_free(out.data);

    out.data = NULL;
    out.len = 0;
    check(networkfs_openfile(id, "/whole", &out) == 0, "a whole download succeeds");
    check(out.len == 5 && out.data != NULL && memcmp(out.data, "hello", 5) == 0,
          "a whole download returns every byte");
    if (out.data) networkfs_free(out.data);

    out.data = &sentinel;
    out.len = 99;
    check(networkfs_openfile(id, "/empty", &out) == 0, "an empty download succeeds");
    check(out.data == NULL && out.len == 0, "an empty download hands back no buffer and zero length");
    if (out.data && out.data != &sentinel) networkfs_free(out.data);

    networkfs_unmount(id);
}

// A write's length is checked before any memory is read or any request is
// sent (#65).
//
// ByteSlice.len is a size_t. The export narrowed it to a C int before reading,
// so 1 << 32 became zero and an empty upload replaced the file. The buffer
// here is one byte long and is never read: an oversized length, or a NULL
// pointer with a nonzero length, must fail with no PUT or MOVE reaching the
// server and the target unchanged. A valid empty write still empties a file.
static void test_write_length_bounds(void) {
    static http_fixture fx;
    if (fixture_start(&fx) != 0) {
        check(0, "the HTTP fixture starts");
        return;
    }
    fixture_put(&fx, "/target", "original", 8, 0, 0);

    const int id = 8;
    char cfg[256];
    fixture_config(&fx, cfg, sizeof cfg);
    if (mount_fixture(id, cfg) != 0) {
        check(0, "mount the HTTP fixture");
        return;
    }
    check(1, "mount the HTTP fixture");

    char body[64];
    static char one_byte = 'x';
    ByteSlice data;

    data.data = &one_byte;
    data.len = (size_t)1 << 32;
    check(networkfs_writefile(id, "/target", data) != 0, "a 4 GiB length over a one-byte buffer fails");
    check(fixture_get(&fx, "/target", body, sizeof body) == 8 && memcmp(body, "original", 8) == 0 &&
              fixture_count(&fx, &fx.puts) == 0 && fixture_count(&fx, &fx.moves) == 0,
          "an oversized write sends nothing and leaves the target unchanged");

    data.data = NULL;
    data.len = 5;
    check(networkfs_writefile(id, "/target", data) != 0, "a NULL buffer with a nonzero length fails");
    check(fixture_get(&fx, "/target", body, sizeof body) == 8 && memcmp(body, "original", 8) == 0 &&
              fixture_count(&fx, &fx.puts) == 0 && fixture_count(&fx, &fx.moves) == 0,
          "a NULL buffer sends nothing and leaves the target unchanged");

    data.data = "replaced";
    data.len = 8;
    check(networkfs_writefile(id, "/target", data) == 0, "an ordinary write succeeds");
    check(fixture_get(&fx, "/target", body, sizeof body) == 8 && memcmp(body, "replaced", 8) == 0,
          "an ordinary write replaces the target");

    data.data = NULL;
    data.len = 0;
    check(networkfs_writefile(id, "/target", data) == 0, "an empty write succeeds");
    check(fixture_get(&fx, "/target", body, sizeof body) == 0, "an empty write empties the target");

    networkfs_unmount(id);
}

// ---------------------------------------------------------------------------
// Mounted tests.
//
// Everything above runs without a server and therefore only ever reaches the
// failure paths. The success paths are where the interesting marshalling lives
// — setOutBytes hands a buffer and a length back across the boundary, and it
// is only reached when a read actually succeeds.
//
// These run when SMB_HOST is set, which `chore test:cabi` does after starting
// the Samba container.

static int have_server(void) { return getenv("SMB_HOST") != NULL; }

static int mount_smb(int mount_id) {
    const char *host = getenv("SMB_HOST");
    const char *port = getenv("SMB_PORT");
    const char *share = getenv("SMB_SHARE");
    const char *user = getenv("SMB_USER");
    const char *pass = getenv("SMB_PASS");

    char config[1024];
    snprintf(config, sizeof config,
             "{\"host\":\"%s\",\"port\":\"%s\",\"share\":\"%s\","
             "\"user\":\"%s\",\"pass\":\"%s\"}",
             host ? host : "", port ? port : "445", share ? share : "",
             user ? user : "", pass ? pass : "");

    char *err = NULL;
    int rc = networkfs_mount(mount_id, 3 /* SMB */, config, &err);
    if (rc != 0) {
        fprintf(stderr, "mount failed (%d): %s\n", rc, err ? err : "no message");
    }
    if (err) networkfs_free(err);
    return rc;
}

// A write followed by a read back, entirely through the C ABI. This is the
// path a consumer takes and the only one that reaches setOutBytes.
static void test_write_then_read_back(void) {
    const int id = 1;
    if (mount_smb(id) != 0) {
        check(0, "mount against the test server");
        return;
    }
    check(1, "mount against the test server");

    const char *path = "/cabi-roundtrip.txt";
    const char *payload = "written through the C ABI";

    ByteSlice data;
    data.data = (char *)payload;
    data.len = strlen(payload);
    check(networkfs_writefile(id, (char *)path, data) == 0, "writefile succeeds");

    ByteSlice out;
    out.data = NULL;
    out.len = 0;
    int rc = networkfs_openfile(id, (char *)path, &out);

    check(rc == 0, "openfile succeeds");
    check(out.data != NULL, "openfile hands back a buffer");
    check(out.len == strlen(payload), "openfile reports the right length");
    if (out.data && out.len == strlen(payload)) {
        check(memcmp(out.data, payload, out.len) == 0, "the bytes survive the round trip");
    }
    if (out.data) networkfs_free(out.data);

    char *info = NULL;
    check(networkfs_stat(id, (char *)path, &info) == 0, "stat succeeds");
    if (info) {
        check(strstr(info, "cabi-roundtrip.txt") != NULL, "stat names the file");
        networkfs_free(info);
    }

    char *listing = NULL;
    check(networkfs_listdir(id, "/", &listing) == 0, "listdir succeeds");
    if (listing) {
        check(strstr(listing, "cabi-roundtrip.txt") != NULL, "the file appears in the listing");
        networkfs_free(listing);
    }

    // The same pointers on a call that succeeds (#248).
    check(networkfs_stat(id, (char *)path, NULL) == 0, "stat succeeds with a NULL out-pointer");
    check(networkfs_listdir(id, "/", NULL) == 0, "listdir succeeds with a NULL out-pointer");

    check(networkfs_remove(id, (char *)path) == 0, "remove succeeds");
    check(networkfs_unmount(id) == 0, "unmount succeeds");
}

// An empty file is the edge of the ByteSlice contract: no bytes, and nothing
// for the caller to free.
static void test_empty_file_round_trip(void) {
    const int id = 2;
    if (mount_smb(id) != 0) return;

    const char *path = "/cabi-empty.txt";
    ByteSlice data;
    data.data = NULL;
    data.len = 0;
    check(networkfs_writefile(id, (char *)path, data) == 0, "writefile of an empty file succeeds");

    ByteSlice out;
    out.data = NULL;
    out.len = 1;
    check(networkfs_openfile(id, (char *)path, &out) == 0, "openfile of an empty file succeeds");
    check(out.len == 0, "an empty file reports zero length");
    if (out.data) networkfs_free(out.data);

    networkfs_remove(id, (char *)path);
    networkfs_unmount(id);
}

static void test_mkdir_and_rename(void) {
    const int id = 3;
    if (mount_smb(id) != 0) return;

    check(networkfs_mkdir(id, "/cabi-dir") == 0, "mkdir succeeds");
    check(networkfs_rename(id, "/cabi-dir", "/cabi-dir-moved") == 0, "rename succeeds");
    check(networkfs_remove(id, "/cabi-dir-moved") == 0, "remove of the renamed directory succeeds");
    networkfs_unmount(id);
}


// A driver whose server cannot enforce a revision has every conditional
// export refused with 3, and none of them falls back to the unconditional
// operation (#70). SMB is such a driver.
// A driver without a checksum capability refuses without reading the file.
// SMB is such a driver.
static void test_checksum_unsupported(void) {
    const int id = 14;
    if (mount_smb(id) != 0) {
        check(0, "mount SMB for the checksum export");
        return;
    }
    check(1, "mount SMB for the checksum export");

    char *hash = (char *)"sentinel";
    char *err = NULL;
    check(networkfs_checksum(id, "/", "MD5", &hash, &err) == 2,
          "checksum on SMB returns 2");
    check(hash == NULL, "unsupported checksum returns no hash");
    check(err != NULL && strstr(err, "not supported") != NULL,
          "unsupported checksum names the capability");
    if (err) networkfs_free(err);
    networkfs_unmount(id);
}

static void test_conditional_unsupported(void) {
    const int id = 4;
    if (mount_smb(id) != 0) {
        check(0, "mount SMB for the conditional exports");
        return;
    }
    const char *path = "/cabi-conditional.txt";
    const char *moved = "/cabi-conditional-moved.txt";
    char *info = NULL;
    ByteSlice data;
    data.data = "conditional";
    data.len = 11;

    check(networkfs_writefile_if(id, (char *)path, data, NULL) == 3, "writefile_if on SMB returns 3");
    check(networkfs_stat(id, (char *)path, &info) != 0, "the refused writefile_if wrote nothing");
    if (info) { networkfs_free(info); info = NULL; }

    networkfs_writefile(id, (char *)path, data);
    check(networkfs_remove_if(id, (char *)path, "\"r\"") == 3, "remove_if on SMB returns 3");
    check(networkfs_rename_if(id, (char *)path, (char *)moved, "\"r\"", NULL) == 3, "rename_if on SMB returns 3");
    check(networkfs_stat(id, (char *)path, &info) == 0, "the refused remove_if and rename_if left the file");
    if (info) { networkfs_free(info); info = NULL; }

    networkfs_remove(id, (char *)path);
    networkfs_unmount(id);
}

// A driver whose server cannot guarantee atomic replacement refuses the
// rename_over export and never emulates it with remove-then-rename. SMB is
// such a driver.
static void test_rename_over_unsupported(void) {
    const int id = 15;
    if (mount_smb(id) != 0) {
        check(0, "mount SMB for the rename_over export");
        return;
    }
    check(1, "mount SMB for the rename_over export");

    char *err = NULL;
    check(networkfs_rename_over(id, "/a", "/b", &err) == 2,
          "rename_over on SMB returns 2");
    check(err != NULL && strstr(err, "not supported") != NULL,
          "unsupported rename_over names the capability");
    if (err) networkfs_free(err);
    networkfs_unmount(id);
}

// A driver whose server cannot support symlinks reports it from the C ABI and
// creates nothing. SMB is such a driver.
static void test_symlink_unsupported(void) {
    const int id = 12;
    if (mount_smb(id) != 0) {
        check(0, "mount SMB for the symlink exports");
        return;
    }
    check(1, "mount SMB for the symlink exports");

    char *target = (char *)"sentinel";
    char *err = NULL;
    check(networkfs_readlink(id, "/cabi-symlink", &target, &err) == 2,
          "readlink on SMB returns 2");
    check(target == NULL, "unsupported readlink returns no target");
    check(err != NULL && strstr(err, "not supported") != NULL,
          "unsupported readlink names the capability");
    if (err) { networkfs_free(err); err = NULL; }

    check(networkfs_symlink(id, "cabi-symlink-target", "/cabi-symlink", &err) == 2,
          "symlink on SMB returns 2");
    check(err != NULL && strstr(err, "not supported") != NULL,
          "unsupported symlink names the capability");
    if (err) { networkfs_free(err); err = NULL; }

    char *info = NULL;
    check(networkfs_stat(id, "/cabi-symlink", &info) != 0,
          "the refused symlink created nothing");
    if (info) networkfs_free(info);
    networkfs_unmount(id);
}

// A driver whose server cannot report free space refuses the query and
// names the missing capability. SMB is such a driver.
static void test_statfs_unsupported(void) {
    const int id = 13;
    if (mount_smb(id) != 0) {
        check(0, "mount SMB for the statfs export");
        return;
    }
    check(1, "mount SMB for the statfs export");

    char *stats = NULL;
    check(networkfs_statfs(id, "/", &stats) == 2, "statfs on SMB returns 2");
    check(stats != NULL && strstr(stats, "not supported") != NULL,
          "unsupported statfs names the capability");
    if (stats) networkfs_free(stats);
    networkfs_unmount(id);
}

// A WebDAV mount's revision travels out through networkfs_stat and back in
// through networkfs_writefile_if, and a stale one returns 2 (#70). Two mount
// IDs are two clients of the same server.
static void test_conditional_webdav(void) {
    const char *url = getenv("WEBDAV_URL");
    const char *user = getenv("WEBDAV_USER");
    const char *pass = getenv("WEBDAV_PASS");
    if (!url || !user || !pass) {
        check(0, "WEBDAV_URL, WEBDAV_USER and WEBDAV_PASS are set (scripts/cabi.sh cabi_unified)");
        return;
    }
    char config[1024];
    snprintf(config, sizeof config, "{\"url\":\"%s\",\"user\":\"%s\",\"pass\":\"%s\"}", url, user, pass);
    const int a = 5, b = 6;
    if (mount_fixture(a, config) != 0 || mount_fixture(b, config) != 0) {
        check(0, "mount two WebDAV clients");
        return;
    }
    const char *path = "/cabi-networkfs-conditional.txt";
    ByteSlice data;
    data.data = "first";
    data.len = 5;
    check(networkfs_writefile(a, (char *)path, data) == 0, "client A writes through networkfs_writefile");

    char rev[256];
    char *info = NULL;
    rev[0] = '\0';
    if (networkfs_stat(a, (char *)path, &info) == 0 && info) {
        revision_from_json(info, rev, sizeof rev);
    }
    if (info) { networkfs_free(info); info = NULL; }
    check(rev[0] != '\0', "networkfs_stat reports a revision");

    data.data = "other";
    check(networkfs_writefile(b, (char *)path, data) == 0, "client B overwrites it");
    data.data = "stale";
    check(networkfs_writefile_if(a, (char *)path, data, rev) == 2, "a stale networkfs_writefile_if returns 2");

    ByteSlice out;
    out.data = NULL;
    out.len = 0;
    check(networkfs_openfile(a, (char *)path, &out) == 0 && out.len == 5 && memcmp(out.data, "other", 5) == 0,
          "the refused write left client B's contents");
    if (out.data) networkfs_free(out.data);

    rev[0] = '\0';
    if (networkfs_stat(a, (char *)path, &info) == 0 && info) {
        revision_from_json(info, rev, sizeof rev);
    }
    if (info) { networkfs_free(info); info = NULL; }
    check(networkfs_remove_if(a, (char *)path, rev) == 0, "networkfs_remove_if at the current revision returns 0");

    // networkfs_writefile_if_revision hands back the revision it created
    // (#84); a write at it after client B's save returns 2 and no revision.
    const char *carried = "/cabi-networkfs-carried.txt";
    char *created = NULL, *refused = (char *)"sentinel";
    data.data = "fresh";
    check(networkfs_writefile_if_revision(a, (char *)carried, data, NULL, &created) == 0 && created && created[0],
          "networkfs_writefile_if_revision returns the revision it created");
    data.data = "other";
    check(networkfs_writefile(b, (char *)carried, data) == 0, "client B overwrites the carried document");
    data.data = "stale";
    check(networkfs_writefile_if_revision(a, (char *)carried, data, created, &refused) == 2 && refused == NULL,
          "a write at the returned revision after client B's save returns 2 and no revision");
    if (created) networkfs_free(created);
    networkfs_remove(a, (char *)carried);

    networkfs_unmount(a);
    networkfs_unmount(b);
}

// networkfs_rename_over replaces an existing target in one step on a driver
// whose server guarantees atomic replacement (#186).
static void test_rename_over_webdav(void) {
    const char *url = getenv("WEBDAV_URL");
    const char *user = getenv("WEBDAV_USER");
    const char *pass = getenv("WEBDAV_PASS");
    if (!url || !user || !pass) {
        check(0, "WEBDAV_URL, WEBDAV_USER and WEBDAV_PASS are set (scripts/cabi.sh cabi_unified)");
        return;
    }
    char config[1024];
    snprintf(config, sizeof config, "{\"url\":\"%s\",\"user\":\"%s\",\"pass\":\"%s\"}", url, user, pass);
    const int id = 9;
    if (mount_fixture(id, config) != 0) {
        check(0, "mount a WebDAV client for rename_over");
        return;
    }
    const char *from = "/cabi-rename-over-from.txt";
    const char *to = "/cabi-rename-over-to.txt";
    ByteSlice data;
    data.data = "new";
    data.len = 3;
    check(networkfs_writefile(id, (char *)from, data) == 0, "writefile of the rename_over source succeeds");
    data.data = "old";
    data.len = 3;
    check(networkfs_writefile(id, (char *)to, data) == 0, "writefile of the rename_over target succeeds");

    char *err = NULL;
    check(networkfs_rename_over(id, (char *)from, (char *)to, &err) == 0 && err == NULL,
          "networkfs_rename_over replaces an existing target");
    ByteSlice out;
    out.data = NULL;
    out.len = 0;
    check(networkfs_openfile(id, (char *)to, &out) == 0 && out.data != NULL && out.len == 3 && memcmp(out.data, "new", 3) == 0,
          "the target holds the source contents after rename_over");
    if (out.data) networkfs_free(out.data);
    char *info = NULL;
    check(networkfs_stat(id, (char *)from, &info) != 0 && info == NULL,
          "the source is gone after rename_over");
    if (info) networkfs_free(info);
    check(networkfs_unmount(id) == 0, "unmount after rename_over");
}

// ---------------------------------------------------------------------------

static const stream_abi streams_abi = NETWORKFS_STREAM_ABI(networkfs);
static const conditional_abi conditional_streams_abi = NETWORKFS_CONDITIONAL_ABI(networkfs);

#define STREAM_WARM_UP ((size_t)8 << 20)
#define STREAM_LARGE ((size_t)256 << 20)
// How far the process's peak memory may rise between the two payloads.
#define STREAM_GROWTH_KIB (64L * 1024)

// The most resident memory this process has held, in KiB, since the last
// reset_peak_memory; -1 if it cannot be read.
static long peak_memory_kib(void) {
#ifdef __linux__
    FILE *status = fopen("/proc/self/status", "r");
    if (!status) return -1;
    char line[256];
    long kib = -1;
    while (fgets(line, sizeof line, status)) {
        if (sscanf(line, "VmHWM: %ld kB", &kib) == 1) break;
    }
    fclose(status);
    return kib;
#else
    struct rusage usage;
    if (getrusage(RUSAGE_SELF, &usage) != 0) return -1;
    return usage.ru_maxrss / 1024; // bytes on Darwin
#endif
}

// Linux can start the peak again from what is held now, so what earlier tests
// reached cannot hide what the transfers below reach.
static int reset_peak_memory(void) {
#ifdef __linux__
    FILE *refs = fopen("/proc/self/clear_refs", "w");
    if (!refs) return -1;
    int wrote = fputs("5", refs) >= 0;
    return fclose(refs) == 0 && wrote ? 0 : -1;
#else
    return 0;
#endif
}

// A conditional save of STREAM_LARGE generated bytes through one buffer holds
// no more than a conditional save of STREAM_WARM_UP, give or take
// STREAM_GROWTH_KIB.
static int conditional_upload(int id, const char *path, size_t total) {
    static char buf[STREAM_BUFFER];
    int64_t handle = 0;
    // The file is absent or ours: replace whatever is there at its revision.
    char revision[256] = "";
    char *info = NULL;
    if (networkfs_stat(id, (char *)path, &info) == 0 && info) revision_from_json(info, revision, sizeof revision);
    if (info) networkfs_free(info);
    if (networkfs_open_write_if(id, (char *)path, revision, &handle, NULL) != 0) return -1;
    for (size_t at = 0; at < total;) {
        size_t n = total - at < sizeof buf ? total - at : sizeof buf;
        for (size_t i = 0; i < n; i++) buf[i] = (char)stream_byte(at + i);
        if (networkfs_write(handle, buf, n, NULL) != 0) {
            networkfs_abort(handle, NULL);
            return -1;
        }
        at += n;
    }
    char *err = NULL;
    int rc = networkfs_commit_if(handle, NULL, &err);
    if (err) {
        fprintf(stderr, "  conditional stream: %s\n", err);
        networkfs_free(err);
    }
    return rc;
}

static void check_conditional_stream_memory(int id, const char *path) {
    networkfs_remove(id, (char *)path);
    int small = conditional_upload(id, path, STREAM_WARM_UP) == 0;
    int reset = reset_peak_memory() == 0;
    long before = peak_memory_kib();
    int large = conditional_upload(id, path, STREAM_LARGE) == 0 &&
                stream_download(&streams_abi, id, path, STREAM_LARGE) == 0;
    long after = peak_memory_kib();
    int bounded = reset && before > 0 && after - before <= STREAM_GROWTH_KIB;
    if (!small || !large || !bounded) {
        fprintf(stderr, "  conditional stream: small %d, large %d, peak %ld KiB then %ld KiB\n",
                small, large, before, after);
    }
    printf("conditional stream: 256 MiB saved, peak memory %ld KiB after 8 MiB, %ld KiB after 256 MiB\n",
           before, after);
    check(small && large && bounded, "a 256 MiB conditional save holds bounded memory");
    networkfs_remove(id, (char *)path);
}

// SMB cannot enforce a condition; two WebDAV mounts are two clients that can.
static void test_conditional_streams(void) {
    const int smb = 9;
    if (mount_smb(smb) != 0) {
        check(0, "mount SMB for a conditional upload");
    } else {
        int64_t handle = 7;
        check(networkfs_open_write_if(smb, "/cabi-networkfs-unsupported.txt", NULL, &handle, NULL) == 3 &&
                  handle == 0,
              "open_write_if on a driver without conditions returns 3");
        networkfs_unmount(smb);
    }

    const char *url = getenv("WEBDAV_URL");
    const char *user = getenv("WEBDAV_USER");
    const char *pass = getenv("WEBDAV_PASS");
    char config[1024];
    snprintf(config, sizeof config, "{\"url\":\"%s\",\"user\":\"%s\",\"pass\":\"%s\"}",
             url ? url : "", user ? user : "", pass ? pass : "");
    const int a = 10, b = 11;
    if (mount_fixture(a, config) != 0 || mount_fixture(b, config) != 0) {
        check(0, "mount two WebDAV clients for conditional uploads");
        return;
    }
    const char *path = "/cabi-networkfs-conditional-streamed.txt";
    networkfs_remove(a, (char *)path);
    conditional_check_mounted(&streams_abi, &conditional_streams_abi, a, b, path, check);
    check_conditional_stream_memory(a, "/cabi-networkfs-conditional-large.bin");
    networkfs_remove(a, (char *)path);
    networkfs_unmount(a);
    networkfs_unmount(b);
}

// The transfer contract on one mount, and the bound it exists for: a payload
// thirty-two times larger raises the process's peak memory by no more than a
// fixed amount, in both directions.
static void check_streams(int id, const char *path, int abort_status) {
    int small = stream_upload(&streams_abi, id, path, STREAM_WARM_UP) == 0 &&
                stream_download(&streams_abi, id, path, STREAM_WARM_UP) == 0;
    int reset = reset_peak_memory() == 0;
    long before = peak_memory_kib();
    int large = stream_upload(&streams_abi, id, path, STREAM_LARGE) == 0 &&
                stream_download(&streams_abi, id, path, STREAM_LARGE) == 0;
    long after = peak_memory_kib();
    int bounded = reset && before > 0 && after - before <= STREAM_GROWTH_KIB;
    if (!small || !large || !bounded) {
        fprintf(stderr, "  stream: small %d, large %d, peak %ld KiB then %ld KiB\n",
                small, large, before, after);
    }
    printf("stream %s: 256 MiB each way, peak memory %ld KiB after 8 MiB, %ld KiB after 256 MiB\n",
           path, before, after);
    check(small && large && bounded, "a 256 MiB transfer holds bounded memory");

    stream_open live = stream_check_mounted(&streams_abi, id, path, abort_status, check);
    networkfs_remove(id, (char *)path);
    check(networkfs_unmount(id) == 0, "unmount with a transfer open succeeds");
    stream_check_ended(&streams_abi, live, check);
}

static void test_streams(void) {
    const int smb = 7;
    if (mount_smb(smb) != 0) {
        check(0, "mount SMB for streaming");
    } else {
        check(1, "mount SMB for streaming");
        check_streams(smb, "/cabi-networkfs-streamed-smb.bin", 2);
    }

    const char *url = getenv("WEBDAV_URL");
    const char *user = getenv("WEBDAV_USER");
    const char *pass = getenv("WEBDAV_PASS");
    char config[1024];
    snprintf(config, sizeof config, "{\"url\":\"%s\",\"user\":\"%s\",\"pass\":\"%s\"}",
             url ? url : "", user ? user : "", pass ? pass : "");
    const int dav = 8;
    char *err = NULL;
    if (networkfs_mount(dav, 5 /* WebDAV */, config, &err) != 0) {
        check(0, "mount WebDAV for streaming");
    } else {
        check(1, "mount WebDAV for streaming");
        check_streams(dav, "/cabi-networkfs-streamed-dav.bin", 0);
    }
    if (err) networkfs_free(err);
}

// ---------------------------------------------------------------------------

// The ABI's contract is that the caller frees what it is given. Doing that a
// few thousand times is what turns a leak or a double free into a crash or an
// ASan report rather than something a consumer meets in production.
static void test_free_contract_under_repetition(void) {
    for (int i = 0; i < 2000; i++) {
        char *v = networkfs_version();
        if (!v) { check(0, "version returned NULL under repetition"); return; }
        networkfs_free(v);

        char *err = NULL;
        networkfs_mount(1, 999, "{}", &err);
        if (err) networkfs_free(err);
    }
    check(1, "2000 allocate/free cycles across the boundary");
}

// networkfs_same_revision is the comparison a consumer is told to use instead
// of strcmp (#94): a WebDAV server reports a state changed in the last second
// as W/"x" and the same state later as "x". It needs no mount.
static void test_same_revision(void) {
    check(networkfs_same_revision("\"7-a\"", "\"7-a\"") == 1, "same_revision: equal tags are the same");
    check(networkfs_same_revision("W/\"7-a\"", "\"7-a\"") == 1, "same_revision: a weak and a strong tag with one value are the same");
    check(networkfs_same_revision("\"7-a\"", "W/\"7-a\"") == 1, "same_revision: the comparison is symmetric");
    check(networkfs_same_revision("W/\"7-a\"", "\"7-b\"") == 0, "same_revision: different values differ");
    check(networkfs_same_revision("", "") == 0, "same_revision: an empty revision is never the same");
    check(networkfs_same_revision(NULL, NULL) == 0, "same_revision: NULL is an empty revision");
    check(networkfs_same_revision(NULL, "\"7-a\"") == 0, "same_revision: NULL is not the same as a tag");
}

// A failed listdir hands over its message and keeps no copy; a failed stat
// gives none (#250).
// The fixture refuses PROPFIND, so every call on this mount fails.
static void test_failed_calls_do_not_leak(void) {
    static http_fixture fx;
    if (fixture_start(&fx) != 0) {
        check(0, "the HTTP fixture starts");
        return;
    }
    const int id = 20;
    char cfg[256];
    fixture_config(&fx, cfg, sizeof cfg);
    if (mount_fixture(id, cfg) != 0) {
        check(0, "mount the HTTP fixture");
        return;
    }
    check(leak_free_of("stat", networkfs_stat, networkfs_free, 0, id, "/missing"),
          "a failed stat returns no message and keeps none");
    check(leak_free_of("listdir", networkfs_listdir, networkfs_free, 1, id, "/missing"),
          "a failed listdir keeps no copy of its message");
    networkfs_unmount(id);
}

// The thumbnail is the result itself, so a NULL out is a failed call rather
// than an unwanted string, and a failed call leaves nothing to free (#251).
// Dropbox serves thumbnails; the fixture stands in for its API. The NULL call
// is made once the same mount has served the thumbnail.
static void test_thumbnail_out(void) {
    static char sentinel;
    static http_fixture fx;
    if (fixture_start(&fx) != 0) {
        check(0, "the HTTP fixture starts");
        return;
    }
    const int id = 21;
    char cfg[256];
    snprintf(cfg, sizeof cfg, "{\"access_token\":\"t\",\"api_base_url\":\"http://127.0.0.1:%d\"}", fx.port);
    char *err = NULL;
    int rc = networkfs_mount(id, 4 /* Dropbox */, cfg, &err);
    if (err) { networkfs_free(err); err = NULL; }
    if (rc != 0) {
        check(0, "mount Dropbox against the HTTP fixture");
        return;
    }

    ByteSlice out;
    out.data = &sentinel;
    out.len = 99;
    check(networkfs_get_thumbnail(4242, "/p.jpg", 64, &out, NULL) == 1 && out.data == NULL && out.len == 0,
          "get_thumbnail on an unknown mount clears the caller's buffer and length");
    out.data = &sentinel;
    out.len = 99;
    check(networkfs_get_thumbnail(id, "/p.jpg", 64, &out, &err) == 3 && out.data == NULL && out.len == 0,
          "a refused get_thumbnail clears the caller's buffer and length");
    if (err) { networkfs_free(err); err = NULL; }

    fixture_put(&fx, "/content/2/files/get_thumbnail_v2", "jpeg", 4, 0, 0);
    out.data = NULL;
    out.len = 0;
    check(networkfs_get_thumbnail(id, "/p.jpg", 64, &out, &err) == 0 && out.len == 4 && out.data != NULL &&
              memcmp(out.data, "jpeg", 4) == 0,
          "get_thumbnail returns the thumbnail");
    if (err) { fprintf(stderr, "  get_thumbnail: %s\n", err); networkfs_free(err); err = NULL; }
    if (out.data) networkfs_free(out.data);

    check(networkfs_get_thumbnail(id, "/p.jpg", 64, NULL, &err) == 1 && err != NULL,
          "get_thumbnail with a NULL out returns 1 and a message");
    if (err) networkfs_free(err);
    networkfs_unmount(id);
}

// Built with -cover, the archive exposes a flush hook. A c-archive has no Go
// main, so the runtime never writes its counters on the way out and the
// profile would otherwise be empty.
#ifdef NETWORKFS_COVERAGE
extern int networkfs_flush_coverage(char *dir);
#endif

#define MOUNT_SECRETS(config, keys, values, count, err) \
    networkfs_mount_secrets(1, 3, config, keys, values, count, err)

static void test_mount_secrets(void) { SECRETS_CHECK(MOUNT_SECRETS, networkfs_free); }

int main(void) {
    test_version();
    test_free_tolerates_null();
    test_drivers_are_all_linked();
    test_mount_failure_codes();
    test_mount_secrets();
    test_openfile_on_unknown_mount();
    test_writefile_on_unknown_mount();
    test_operations_on_unknown_mount();
    test_null_out_pointers();
    test_same_revision();
    test_free_contract_under_repetition();
    test_download_fidelity();
    test_write_length_bounds();
    test_failed_calls_do_not_leak();
    test_thumbnail_out();
    stream_check_unmounted(&streams_abi, check);
    conditional_check_unmounted(&conditional_streams_abi, check);

    if (have_server()) {
        test_write_then_read_back();
        test_empty_file_round_trip();
        test_mkdir_and_rename();
        test_symlink_unsupported();
        test_statfs_unsupported();
        test_checksum_unsupported();
        test_conditional_unsupported();
        test_conditional_webdav();
        test_rename_over_unsupported();
        test_rename_over_webdav();
        test_streams();
        test_conditional_streams();
    } else {
        // A SKIP IS RIGHT ON A LAPTOP AND WRONG IN CI — see the per-driver
        // harnesses. In the job that exists because Samba is up, no SMB_HOST
        // means scripts/cabi.sh did not export one, and every success path of
        // the unified archive went untested while the job reported green.
        if (getenv("CI") != NULL || getenv("GITHUB_ACTIONS") != NULL) {
            fprintf(stderr,
                    "FAIL: SMB_HOST is unset under CI — scripts/cabi.sh's cabi_unified()\n"
                    "      owes this harness one, and every mounted test was skipped.\n");
            failures++;
        }
        printf("no SMB_HOST set; skipping the mounted tests\n");
    }

    printf("%d checks, %d failures\n", checks, failures);

    {
        const int mounted = have_server();
        const int expected = mounted ? EXPECTED_CHECKS_MOUNTED : EXPECTED_CHECKS_OFFLINE;
        if (checks != expected) {
            fprintf(stderr,
                    "FAIL: %d checks ran, %d expected %s — this harness did not finish.\n",
                    checks, expected,
                    mounted ? "with a mount config" : "without a mount config");
            failures++;
        }
    }

#ifdef NETWORKFS_COVERAGE
    {
        const char *dir = getenv("GOCOVERDIR");
        if (dir && networkfs_flush_coverage((char *)dir) != 0) {
            fprintf(stderr, "FAIL: could not write coverage counters\n");
            failures++;
        }
    }
#endif

    return failures == 0 ? 0 : 1;
}
