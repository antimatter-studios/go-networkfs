// A consumer's-eye test of libonedrive.a.
//
// This links the archive that actually ships and calls its C entry points the
// way a consumer does. It reaches three functions no Go test can:
// onedrive_openfile, onedrive_writefile and setOutBytes take a ByteSlice or a
// size_t, and a Go test file may not `import "C"`, so it cannot name either
// type.
//
// It also checks what a Go test structurally cannot see: that the generated
// header matches the implementation, that every symbol was exported, and that
// the archive links at all.

#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include "libonedrive.h"
#include "capability_check.h"
#include "secrets_check.h"
#include "stream_check.h"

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
// there. Without CABI_CONFIG the mounted round trip does not run and 20
// checks is the honest total; with it, all 45 must.
//
// EQUALITY, NOT "AT LEAST". A check added without moving the number is an
// unreviewed change to what this file claims to prove, and it is exactly as
// interesting as one removed. Raise it in the same commit that adds the check.
#define EXPECTED_CHECKS_OFFLINE 32
#define EXPECTED_CHECKS_MOUNTED 73

static void check(int cond, const char *what) {
    checks++;
    if (!cond) {
        failures++;
        fprintf(stderr, "FAIL: %s\n", what);
    }
}

static void test_version(void) {
    char *v = onedrive_version();
    check(v != NULL, "version returns a string");
    if (v) {
        check(strlen(v) > 0, "version is not empty");
        onedrive_free(v);
    }
}

static void test_free_tolerates_null(void) {
    onedrive_free(NULL);
    check(1, "free(NULL) does not crash");
}

static void test_mount_rejects_bad_input(void) {
    check(onedrive_mount(1, "{not json") == -1, "malformed JSON returns -1");
    check(onedrive_mount(1, "{}") != 0, "an empty config is refused");
}

// Reachable only from C: ByteSlice cannot be named in a Go test file.
static void test_openfile_unmounted(void) {
    ByteSlice out;
    out.data = NULL;
    out.len = 0;

    check(onedrive_openfile(99, "/nope", &out) != 0, "openfile while unmounted fails");
    check(out.data == NULL, "a failed openfile leaves no buffer to free");
    check(out.len == 0, "a failed openfile reports zero length");
    if (out.data) onedrive_free(out.data);
}

// Also reachable only from C.
static void test_writefile_unmounted(void) {
    const char *payload = "some bytes";
    ByteSlice data;
    data.data = (char *)payload;
    data.len = strlen(payload);
    check(onedrive_writefile(99, "/nope", data) != 0, "writefile while unmounted fails");

    ByteSlice empty;
    empty.data = NULL;
    empty.len = 0;
    check(onedrive_writefile(99, "/nope", empty) != 0,
          "writefile with an empty slice fails cleanly rather than dereferencing it");
}

static const capability_abi capabilities_abi = {
    .get_stats = onedrive_get_stats,
    .release = onedrive_free,
    .get_thumbnail = onedrive_get_thumbnail,
    .thumbnail = "thumbnail small /cabi-onedrive-roundtrip.txt",
};

static void test_operations_unmounted(void) {
    char *out = NULL;

    check(onedrive_stat(99, "/p", &out) != 0, "stat while unmounted fails");
    if (out) { onedrive_free(out); out = NULL; }

    check(onedrive_listdir(99, "/p", &out) != 0, "listdir while unmounted fails");
    if (out) { onedrive_free(out); out = NULL; }

    check(onedrive_mkdir(99, "/p") != 0, "mkdir while unmounted fails");
    check(onedrive_remove(99, "/p") != 0, "remove while unmounted fails");
    check(onedrive_rename(99, "/a", "/b") != 0, "rename while unmounted fails");

    capability_check_unmounted(&capabilities_abi, 99, check);

    // Unmount is idempotent by design: tearing down what was never set up is
    // not an error.
    check(onedrive_unmount(99) == 0, "unmount of a never-mounted driver succeeds");
}

// NULL for a string out-pointer means the caller does not want the string. The
// documented code still comes back, and the process survives (#248).
static void test_null_out_pointers(void) {
    check(onedrive_stat(99, "/p", NULL) == 1, "a failed stat takes a NULL out-pointer");
    check(onedrive_listdir(99, "/p", NULL) == 1, "a failed listdir takes a NULL out-pointer");

    int64_t handle = 0;
    check(onedrive_open_read(99, "/p", &handle, NULL) == 1, "a failed open_read takes a NULL error pointer");
}

static const stream_abi streams_abi = NETWORKFS_STREAM_ABI(onedrive);

static void test_get_refresh_token_unmounted(void) {
    char *token = NULL;
    char *err = NULL;
    check(onedrive_get_refresh_token(99, &token, &err) == 1,
          "get_refresh_token while unmounted fails");
    check(token == NULL, "a failed get_refresh_token hands back no token");
    if (token) onedrive_free(token);
    if (err) onedrive_free(err);
}

// Mounted round trip.
//
// Everything above only reaches the failure paths. The success paths are where
// the interesting marshalling lives: setOutBytes hands a buffer and a length
// back across the boundary and is reached only when a read succeeds.
//
// This runs when CABI_CONFIG holds a config JSON document for this driver,
// which `chore test:cabi` supplies for the drivers that have a server.
static void test_mounted_round_trip(void) {
    const char *cfg = getenv("CABI_CONFIG");
    if (!cfg || cfg[0] == '\0') {
        // A SKIP IS RIGHT ON A LAPTOP AND WRONG IN CI. With no servers up
        // there is nothing to mount and saying so is honest. In the job that
        // exists BECAUSE the servers are up, an empty config means
        // scripts/cabi.sh did not supply one — and the whole success path of
        // this driver then goes untested while the job reports green.
        if (getenv("CI") != NULL || getenv("GITHUB_ACTIONS") != NULL) {
            fprintf(stderr,
                    "FAIL: CABI_CONFIG is empty under CI — scripts/cabi.sh's config_for()\n"
                    "      owes onedrive one, and its whole mounted surface did not run.\n");
            failures++;
        }
        printf("onedrive: no CABI_CONFIG; skipping the mounted tests\n");
        return;
    }

    const int id = 1;
    if (onedrive_mount(id, (char *)cfg) != 0) {
        check(0, "mount against the test server");
        return;
    }
    check(1, "mount against the test server");

    char *token = NULL;
    char *token_err = NULL;
    check(onedrive_get_refresh_token(id, &token, &token_err) == 0,
          "get_refresh_token succeeds");
    check(token != NULL && strcmp(token, "r") == 0,
          "get_refresh_token returns the mounted refresh token");
    if (token) onedrive_free(token);
    if (token_err) onedrive_free(token_err);

    const char *path = "/cabi-onedrive-roundtrip.txt";
    const char *payload = "written through the C ABI";

    ByteSlice data;
    data.data = (char *)payload;
    data.len = strlen(payload);
    check(onedrive_writefile(id, (char *)path, data) == 0, "writefile succeeds");

    ByteSlice out;
    out.data = NULL;
    out.len = 0;
    check(onedrive_openfile(id, (char *)path, &out) == 0, "openfile succeeds");
    check(out.data != NULL, "openfile hands back a buffer");
    check(out.len == strlen(payload), "openfile reports the right length");
    if (out.data && out.len == strlen(payload)) {
        check(memcmp(out.data, payload, out.len) == 0, "the bytes survive the round trip");
    }
    if (out.data) onedrive_free(out.data);

    char *info = NULL;
    check(onedrive_stat(id, (char *)path, &info) == 0, "stat succeeds");
    if (info) {
        check(strstr(info, "cabi-onedrive-roundtrip.txt") != NULL, "stat names the file");
        onedrive_free(info);
    }

    char *listing = NULL;
    check(onedrive_listdir(id, "/", &listing) == 0, "listdir succeeds");
    if (listing) onedrive_free(listing);

    capability_check_mounted(&capabilities_abi, id, (char *)path, check);
    // The same pointers on a call that succeeds (#248).
    check(onedrive_stat(id, (char *)path, NULL) == 0, "stat succeeds with a NULL out-pointer");
    check(onedrive_listdir(id, "/", NULL) == 0, "listdir succeeds with a NULL out-pointer");

    check(onedrive_remove(id, (char *)path) == 0, "remove succeeds");
    const char *streamed = "/cabi-onedrive-streamed.bin";
    stream_open live = stream_check_mounted(&streams_abi, id, streamed, 0, check);

    check(onedrive_unmount(id) == 0, "unmount succeeds");
    stream_check_ended(&streams_abi, live, check);
}

// The contract is that the caller frees what it is given. Repeating it is what
// turns a leak or a double free into an ASan report rather than something a
// consumer meets in production.
static void test_free_contract_under_repetition(void) {
    for (int i = 0; i < 2000; i++) {
        char *v = onedrive_version();
        if (!v) { check(0, "version returned NULL under repetition"); return; }
        onedrive_free(v);
    }
    check(1, "2000 allocate/free cycles across the boundary");
}

// Built with -cover, the archive exposes a flush hook. A c-archive has no Go
// main, so the runtime never writes its counters on the way out.
#ifdef NETWORKFS_COVERAGE
extern int onedrive_flush_coverage(char *dir);
#endif

#define MOUNT_SECRETS(config, keys, values, count, err) \
    onedrive_mount_secrets(1, config, keys, values, count, err)

static void test_mount_secrets(void) { SECRETS_CHECK(MOUNT_SECRETS, onedrive_free); }

int main(void) {
    test_version();
    test_free_tolerates_null();
    test_mount_rejects_bad_input();
    test_mount_secrets();
    test_openfile_unmounted();
    test_writefile_unmounted();
    test_operations_unmounted();
    test_get_refresh_token_unmounted();
    test_null_out_pointers();
    test_free_contract_under_repetition();
    stream_check_unmounted(&streams_abi, check);
    test_mounted_round_trip();

    printf("onedrive: %d checks, %d failures\n", checks, failures);

    {
        const char *config = getenv("CABI_CONFIG");
        const int mounted = (config != NULL && config[0] != '\0');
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
        if (dir && onedrive_flush_coverage((char *)dir) != 0) {
            fprintf(stderr, "FAIL: could not write coverage counters\n");
            failures++;
        }
    }
#endif

    return failures == 0 ? 0 : 1;
}
